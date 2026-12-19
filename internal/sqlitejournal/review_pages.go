package sqlitejournal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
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
		if !strings.Contains(definition, "stage = 'telegraph' AND ((") {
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
			return err
		}
		return nil
	})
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

// Called in the same transaction that installs a new review revision. A page
// update keeps its URL, but no new controls can be delivered until it succeeds.
func reviseReviewArticle(ctx context.Context, tx *sql.Tx, in publication.ArticleRequest) error {
	d, err := scanReview(tx.QueryRowContext(ctx, reviewQuery+" WHERE id=?", in.PublicationID))
	if err != nil {
		return err
	}
	if d.Request.ImageURL != in.ImageURL || d.Request.ImageBase64 != in.ImageBase64 || d.Request.ImageFileID != in.ImageFileID {
		if _, err = tx.ExecContext(ctx, "UPDATE reviews SET image_file_id='' WHERE id=?", in.PublicationID); err != nil {
			return err
		}
	}
	status, err := scanArticle(tx.QueryRowContext(ctx, articleStatusQuery, in.PublicationID))
	if errors.Is(err, publication.Code("publication_not_found")) {
		return nil // A review created by an older server has no page yet.
	}
	if err != nil {
		return err
	}
	if status.Stage != publication.AnnouncementStage || status.Status != publication.ArticlePending {
		return publication.Code("review_page_not_ready")
	}
	raw, err := json.Marshal(in.ArticleInput)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	stage := publication.AnnouncementStage
	if d.Request.Title != in.Title || d.Request.ArticleText != in.ArticleText {
		stage = publication.PageStage
	}
	_, err = tx.ExecContext(ctx, "UPDATE articles SET sha=?,stage=?,revision=revision+1 WHERE id=?", hex.EncodeToString(sum[:]), stage, in.PublicationID)
	return err
}
