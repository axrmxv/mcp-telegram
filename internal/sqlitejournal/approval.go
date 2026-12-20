package sqlitejournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"strconv"
)

var _ approval.Journal = (*Store)(nil)

// A review ID cannot bypass the editor gate through another publication path.
func requireReview(ctx context.Context, tx *sql.Tx, id, hash, token string) error {
	var raw, state, savedToken, imageFileID string
	var mismatch bool
	err := tx.QueryRowContext(ctx, `SELECT payload,state,token,image_file_id,
  EXISTS(SELECT 1 FROM articles a WHERE a.id=reviews.id
     AND (a.channel<>reviews.channel OR a.message_thread_id<>reviews.message_thread_id))
  FROM reviews WHERE id=?`, id).Scan(&raw, &state, &savedToken, &imageFileID, &mismatch)
	if errors.Is(err, sql.ErrNoRows) && token == "" {
		return nil
	}
	if err != nil {
		return err
	}
	if mismatch {
		return publication.Code("publication_conflict")
	}
	if token == "" && state != "approved" {
		return publication.Code("telegram_approval_required")
	}
	if token != "" && (token != savedToken || state != "preparing") {
		return publication.Code("review_changed")
	}
	var in publication.ArticleRequest
	if err = json.Unmarshal([]byte(raw), &in); err != nil {
		return err
	}
	if token == "" && (in.HasImage() || len(in.Media) > 0) && imageFileID == "" {
		return publication.Code("review_image_not_saved")
	}
	if in.Hash() != hash {
		return publication.Code("publication_conflict")
	}
	return nil
}

const reviewQuery = `SELECT channel,message_thread_id,original_payload,payload,editor,token,state,revision,control_message_id,finished,image_file_id FROM reviews`

type rowScanner interface{ Scan(...any) error }

func scanReview(row rowScanner) (approval.Draft, error) {
	var d approval.Draft
	var raw string
	err := row.Scan(&d.ChatID, &d.MessageThreadID, &d.Original, &raw, &d.Editor, &d.Token, &d.State, &d.Revision, &d.MessageID, &d.Finished, &d.ImageFileID)
	if errors.Is(err, sql.ErrNoRows) {
		return d, publication.Code("publication_not_found")
	}
	if err != nil {
		return d, err
	}
	err = json.Unmarshal([]byte(raw), &d.Request)
	return d, err
}
func (s *Store) Review(ctx context.Context, id string) (approval.Draft, error) {
	return scanReview(s.db.QueryRowContext(ctx, reviewQuery+" WHERE id=?", id))
}
func (s *Store) ReviewByToken(ctx context.Context, token string) (approval.Draft, error) {
	return scanReview(s.db.QueryRowContext(ctx, reviewQuery+" WHERE token=?", token))
}

func (s *Store) CreateReview(ctx context.Context, in publication.ArticleRequest, editor int64, token string) (approval.Draft, bool, error) {
	var d approval.Draft
	created := false
	if editor <= 0 || !publication.ValidID(in.PublicationID) || len(token) != 32 {
		return d, false, publication.Code("invalid_review")
	}
	if _, err := publication.PreviewArticle(in.ArticleInput); err != nil {
		return d, false, err
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return d, false, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		existing, e := scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE id=?", in.PublicationID))
		if e == nil {
			// Keep the full original JSON for audit. Retries compare every field
			// in the post contract, including the original photo source.
			var original publication.ArticleRequest
			if err := json.Unmarshal([]byte(existing.Original), &original); err != nil {
				return err
			}
			if original.PublicationID != in.PublicationID || original.Hash() != in.Hash() || existing.Editor != editor {
				return publication.Code("publication_conflict")
			}
			d = existing
			return s.check(d.ChatID, d.MessageThreadID)
		}
		if !errors.Is(e, publication.Code("publication_not_found")) {
			return e
		}
		var digestExists bool
		if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM publications WHERE id=?)", in.PublicationID).Scan(&digestExists); e != nil {
			return e
		}
		if digestExists {
			return publication.Code("publication_conflict")
		}
		var hash, state, chat string
		var thread int64
		e = tx.QueryRowContext(ctx, "SELECT sha,state,channel,message_thread_id FROM articles WHERE id=?", in.PublicationID).Scan(&hash, &state, &chat, &thread)
		if e == nil {
			if hash != in.Hash() {
				return publication.Code("publication_conflict")
			}
			if state != "published" {
				return publication.Code("unfinished_publication_requires_operator")
			}
			d = approval.Draft{Request: in, State: "existing"}
			return s.check(chat, thread)
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		route, e := s.resolve(in.TargetChatID, in.MessageThreadID)
		if e != nil {
			return e
		}
		var pending int
		if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM reviews WHERE state IN ('preparing','pending','delivery_unknown')").Scan(&pending); e != nil {
			return e
		}
		if pending >= 25 {
			return publication.Code("review_queue_full")
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO reviews(id,original_payload,payload,editor,token,state,created,channel,message_thread_id) VALUES(?,?,?,?,?,'preparing',?,?,?)`, in.PublicationID, string(payload), string(payload), editor, token, now(), route.ChatID, route.MessageThreadID)
		if e != nil {
			return e
		}
		d = approval.Draft{ChatID: route.ChatID, MessageThreadID: route.MessageThreadID, Request: in, Original: string(payload), Editor: editor, Token: token, State: "preparing", Revision: 1}
		created = true
		return event(ctx, tx, in.PublicationID, nil, "review_created")
	})
	return d, created && err == nil, err
}

func (s *Store) DeliverReview(ctx context.Context, id, token string, messageID int64, uncertain bool) error {
	state := "pending"
	if uncertain {
		state = "delivery_unknown"
		messageID = 0
	} else if messageID <= 0 {
		return publication.Code("invalid_message_id")
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE reviews SET state=?,control_message_id=? WHERE id=? AND token=? AND state IN ('preparing','pending','delivery_unknown')`, state, messageID, id, token)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return publication.Code("review_changed")
		}
		return event(ctx, tx, id, nil, "review_"+state)
	})
}

func (s *Store) DecideReview(ctx context.Context, token string, editor, messageID int64, approve bool) (approval.Draft, bool, error) {
	var d approval.Draft
	changed := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE token=?", token))
		if err != nil {
			return err
		}
		if d.Editor != editor || d.MessageID != messageID || messageID <= 0 {
			return publication.Code("invalid_review_callback")
		}
		if d.State != "pending" {
			return nil
		}
		state := "rejected"
		if approve {
			state = "approved"
		}
		if _, err = tx.ExecContext(ctx, "UPDATE reviews SET state=? WHERE id=? AND state='pending'", state, d.Request.PublicationID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM review_edits WHERE review_id=?", d.Request.PublicationID); err != nil {
			return err
		}
		d.State = state
		changed = true
		return event(ctx, tx, d.Request.PublicationID, nil, "review_"+state)
	})
	return d, changed && err == nil, err
}
func (s *Store) FinishReview(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE reviews SET finished=1 WHERE id=? AND state='approved'", id)
	return err
}
func (s *Store) ListReviews(ctx context.Context, editor int64, unfinished bool) ([]approval.Draft, error) {
	where := " WHERE editor=? AND state IN ('pending','preparing','delivery_unknown') ORDER BY created LIMIT 25"
	if unfinished {
		where = " WHERE editor=? AND state='approved' AND finished=0 ORDER BY created"
	}
	rows, err := s.db.QueryContext(ctx, reviewQuery+where, editor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var drafts []approval.Draft
	for rows.Next() {
		d, e := scanReview(rows)
		if e != nil {
			return nil, e
		}
		drafts = append(drafts, d)
	}
	return drafts, rows.Err()
}
func (s *Store) SaveEdit(ctx context.Context, editor int64, e approval.Edit) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var valid bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reviews WHERE id=? AND editor=? AND token=? AND state='pending')", e.PublicationID, editor, e.Token).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return publication.Code("review_changed")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO review_edits VALUES(?,?,?,?,?) ON CONFLICT(editor) DO UPDATE SET review_id=excluded.review_id,token=excluded.token,field=excluded.field,prompt_id=excluded.prompt_id`, editor, e.PublicationID, e.Token, e.Field, e.PromptID)
		return err
	})
}
func (s *Store) GetEdit(ctx context.Context, editor int64) (approval.Edit, error) {
	var e approval.Edit
	err := s.db.QueryRowContext(ctx, "SELECT review_id,token,field,prompt_id FROM review_edits WHERE editor=?", editor).Scan(&e.PublicationID, &e.Token, &e.Field, &e.PromptID)
	if errors.Is(err, sql.ErrNoRows) {
		err = publication.Code("edit_not_started")
	}
	return e, err
}
func (s *Store) CancelEdit(ctx context.Context, editor int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM review_edits WHERE editor=?", editor)
	return err
}
func (s *Store) ReplaceReview(ctx context.Context, editor int64, e approval.Edit, in publication.ArticleRequest, token string) (approval.Draft, error) {
	var d approval.Draft
	if _, err := publication.PreviewArticle(in.ArticleInput); err != nil {
		return d, err
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return d, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_edits WHERE editor=? AND review_id=? AND token=? AND field=? AND prompt_id=?)`, editor, e.PublicationID, e.Token, e.Field, e.PromptID).Scan(&valid); err != nil {
			return err
		}
		if !valid || in.PublicationID != e.PublicationID || len(token) != 32 {
			return publication.Code("review_changed")
		}
		if err := reviseReviewArticle(ctx, tx, in); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE reviews SET payload=?,token=?,state='preparing',revision=revision+1,control_message_id=0 WHERE id=? AND editor=? AND token=? AND state='pending'`, string(payload), token, e.PublicationID, editor, e.Token)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return publication.Code("review_changed")
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM review_edits WHERE editor=?", editor); err != nil {
			return err
		}
		if err = event(ctx, tx, e.PublicationID, nil, "review_edited_"+e.Field); err != nil {
			return err
		}
		d, err = scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE id=?", e.PublicationID))
		return err
	})
	return d, err
}
func (s *Store) ReviewOffset(ctx context.Context) (int64, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='review_offset'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(raw, 10, 64)
}
func (s *Store) SaveReviewOffset(ctx context.Context, offset int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('review_offset',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE CAST(metadata.value AS INTEGER)<CAST(excluded.value AS INTEGER)`, strconv.FormatInt(offset, 10))
	return err
}
