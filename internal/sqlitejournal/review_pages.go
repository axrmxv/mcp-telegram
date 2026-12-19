package sqlitejournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func (s *Store) migrateReviewPages(ctx context.Context) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var definition string
		if err := tx.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='articles'").Scan(&definition); err != nil {
			return err
		}
		if !strings.Contains(definition, "format_version = 2 AND stage = 'telegram'") {
			_, tail, start := strings.Cut(schema, "CREATE TABLE IF NOT EXISTS articles (")
			body, _, end := strings.Cut(tail, ");")
			if !start || !end {
				return errors.New("missing articles definition in embedded schema")
			}
			const columns = "id,channel,sha,format_version,created,revision,stage,state,article_path,article_url,message_id,error"
			if _, err := tx.ExecContext(ctx, "CREATE TABLE articles_migrated ("+body+`);
			 INSERT INTO articles_migrated (`+columns+`) SELECT `+columns+` FROM articles;
			 DROP TABLE articles;
			 ALTER TABLE articles_migrated RENAME TO articles;`); err != nil {
				return err
			}
		}
		var imageColumn bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('reviews') WHERE name='image_file_id')").Scan(&imageColumn); err != nil {
			return err
		}
		if !imageColumn {
			_, err := tx.ExecContext(ctx, "ALTER TABLE reviews ADD COLUMN image_file_id TEXT NOT NULL DEFAULT ''")
			if err != nil {
				return err
			}
		}
		return migrateLegacyDrafts(ctx, tx)
	})
}

// A linked preview cannot authorize a different, unlinked post. Leave historical
// receipts and uncertain writes untouched. A reconciled absence becomes eligible
// on the next open. The original request stays immutable for conflict detection.
func migrateLegacyDrafts(ctx context.Context, tx *sql.Tx) error {
	const legacy = `SELECT r.id, r.payload FROM reviews r
		LEFT JOIN articles a ON a.id=r.id
		WHERE r.state IN ('pending','preparing','delivery_unknown','approved')
		AND (a.id IS NULL OR (a.format_version=1 AND a.state IN ('pending','failed')))
		AND json_type(r.payload,'$.article_text') IS NOT NULL`
	rows, err := tx.QueryContext(ctx, legacy)
	if err != nil {
		return err
	}
	defer rows.Close()
	var drafts []publication.ArticleRequest
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var in publication.ArticleRequest
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return err
		}
		if in.PublicationID != id {
			return errors.New("inconsistent legacy review ID")
		}
		drafts = append(drafts, in)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, in := range drafts {
		id := in.PublicationID
		payload, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM review_edits WHERE review_id=?", id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE reviews SET payload=?,state='pending',control_message_id=0,
			token=lower(hex(randomblob(16))),revision=revision+1,finished=0 WHERE id=?`, string(payload), id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE articles SET sha=?,format_version=?,
			stage='telegram',state='pending',error='',revision=revision+1 WHERE id=?`, in.Hash(), publication.PostFormatVersion, id); err != nil {
			return err
		}
		if err = event(ctx, tx, id, nil, "review_post_requires_approval"); err != nil {
			return err
		}
	}
	return nil
}

// ReopenReview invalidates the old controls and durably claims a private send.
func (s *Store) ReopenReview(ctx context.Context, token string) (approval.Draft, bool, error) {
	var d approval.Draft
	var claimed bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, "UPDATE reviews SET state='preparing',control_message_id=0 WHERE token=? AND state IN ('pending','delivery_unknown')", token)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		claimed = true
		d, err = scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE token=?", token))
		return err
	})
	return d, claimed && err == nil, err
}

// SaveReviewImage pins the exact Telegram photo shown to the editor. A mutable
// URL must not silently change the approved picture at channel delivery time.
func (s *Store) SaveReviewImage(ctx context.Context, id, token, fileID string) error {
	r, err := s.db.ExecContext(ctx, "UPDATE reviews SET image_file_id=? WHERE id=? AND token=? AND state='preparing'", fileID, id, token)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return publication.Code("review_changed")
	}
	return nil
}

// Update the reservation and invalidate a changed photo in the same transaction as the edit.
func reviseReviewArticle(ctx context.Context, tx *sql.Tx, in publication.ArticleRequest) error {
	d, err := scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE id=?", in.PublicationID))
	if err != nil {
		return err
	}
	if d.Request.TargetChatID != in.TargetChatID || d.Request.MessageThreadID != in.MessageThreadID {
		return publication.Code("publication_conflict")
	}
	if !slices.Equal(d.Request.Media, in.Media) || d.Request.ImageURL != in.ImageURL || d.Request.ImageBase64 != in.ImageBase64 || d.Request.ImageFileID != in.ImageFileID {
		if _, err = tx.ExecContext(ctx, "UPDATE reviews SET image_file_id='' WHERE id=?", in.PublicationID); err != nil {
			return err
		}
	}
	status, err := scanArticle(tx.QueryRowContext(ctx, articleStatusQuery, in.PublicationID))
	if errors.Is(err, publication.Code("publication_not_found")) {
		return nil // The review has no reservation yet.
	}
	if err != nil {
		return err
	}
	if status.Stage != publication.AnnouncementStage || status.Status != publication.ArticlePending {
		return publication.Code("review_not_ready")
	}
	_, err = tx.ExecContext(ctx, "UPDATE articles SET sha=?,revision=revision+1 WHERE id=?", in.Hash(), in.PublicationID)
	return err
}
