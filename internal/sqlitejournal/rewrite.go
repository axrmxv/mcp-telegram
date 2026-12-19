package sqlitejournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func (s *Store) RewriteState(ctx context.Context, editor, messageID int64) (string, error) {
	var state string
	err := s.db.QueryRowContext(ctx, "SELECT state FROM review_rewrites WHERE editor=? AND message_id=?", editor, messageID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return state, err
}

func validInstructionEdit(ctx context.Context, tx *sql.Tx, editor int64, e approval.Edit) (bool, error) {
	if editor <= 0 || e.Field != "instruction" || e.PromptID < 0 {
		return false, nil
	}
	var valid bool
	if e.PromptID == 0 {
		// A one-off instruction is valid only for the sole open review.
		// Recheck inside the transaction so it cannot consume a new selection.
		err := tx.QueryRowContext(ctx, `SELECT
		 EXISTS(SELECT 1 FROM reviews WHERE editor=? AND id=? AND token=? AND state='pending')
		 AND NOT EXISTS(SELECT 1 FROM reviews WHERE editor=? AND id<>? AND state IN ('preparing','pending','delivery_unknown'))
		 AND NOT EXISTS(SELECT 1 FROM review_edits WHERE editor=?)`,
			editor, e.PublicationID, e.Token, editor, e.PublicationID, editor).Scan(&valid)
		return valid, err
	}
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
	 SELECT 1 FROM review_edits AS edits JOIN reviews ON reviews.id=edits.review_id
	 WHERE edits.editor=? AND edits.review_id=? AND edits.token=? AND edits.field='instruction' AND edits.prompt_id=?
	 AND reviews.editor=edits.editor AND reviews.token=edits.token AND reviews.state='pending'
	)`, editor, e.PublicationID, e.Token, e.PromptID).Scan(&valid)
	return valid, err
}

// BeginRewrite durably consumes a Telegram instruction before calling a model.
// A replay stays consumed even if its review or edit session has since changed.
func (s *Store) BeginRewrite(ctx context.Context, editor int64, e approval.Edit, messageID int64) (bool, error) {
	if messageID <= 0 {
		return false, publication.Code("invalid_message_id")
	}
	created := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM review_rewrites WHERE editor=? AND message_id=?)", editor, messageID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		valid, err := validInstructionEdit(ctx, tx, editor, e)
		if err != nil {
			return err
		}
		if !valid {
			return publication.Code("review_changed")
		}
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM review_rewrites WHERE editor=? AND created>?", editor, now()-3600).Scan(&count); err != nil {
			return err
		}
		if count >= 20 {
			return publication.Code("rewrite_rate_limited")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO review_rewrites(editor,message_id,review_id,token,state,created) VALUES(?,?,?,?,'running',?)`, editor, messageID, e.PublicationID, e.Token, now()); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created && err == nil, err
}

func (s *Store) FailRewrite(ctx context.Context, editor, messageID int64, code string) error {
	// Store only an error identifier, never a provider response or draft content.
	if !safeRewriteCode(code) {
		code = "rewrite_failed"
	}
	_, err := s.db.ExecContext(ctx, "UPDATE review_rewrites SET state='failed',error=? WHERE editor=? AND message_id=? AND state='running'", code, editor, messageID)
	return err
}

func safeRewriteCode(code string) bool {
	if len(code) == 0 || len(code) > 80 {
		return false
	}
	for _, c := range code {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func (s *Store) ApplyRewrite(ctx context.Context, editor int64, e approval.Edit, messageID int64, in publication.ArticleRequest, token string) (approval.Draft, error) {
	var d approval.Draft
	if messageID <= 0 || in.PublicationID != e.PublicationID || len(token) != 32 || token == e.Token {
		return d, publication.Code("review_changed")
	}
	if _, err := publication.PreviewArticle(in.ArticleInput); err != nil {
		return d, err
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return d, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		var running bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_rewrites WHERE editor=? AND message_id=? AND review_id=? AND token=? AND state='running')`, editor, messageID, e.PublicationID, e.Token).Scan(&running); err != nil {
			return err
		}
		valid, err := validInstructionEdit(ctx, tx, editor, e)
		if err != nil {
			return err
		}
		if !running || !valid {
			return publication.Code("review_changed")
		}
		if err := reviseReviewArticle(ctx, tx, in); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE reviews SET payload=?,token=?,state='preparing',revision=revision+1,control_message_id=0 WHERE id=? AND editor=? AND token=? AND state='pending'`, string(payload), token, e.PublicationID, editor, e.Token)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return publication.Code("review_changed")
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM review_edits WHERE editor=?", editor); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE review_rewrites SET state='applied',error='' WHERE editor=? AND message_id=? AND state='running'", editor, messageID); err != nil {
			return err
		}
		if err = event(ctx, tx, e.PublicationID, nil, "review_rewritten"); err != nil {
			return err
		}
		d, err = scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE id=?", e.PublicationID))
		return err
	})
	return d, err
}
