package sqlitejournal

import (
	"context"
	"database/sql"
	"errors"

	"mcp-telegram/internal/publication"
)

var _ publication.ArticleJournal = (*Store)(nil)

const articleStatusQuery = `SELECT id, channel, revision, stage, state,
	CASE WHEN format_version=1 THEN article_path ELSE '' END,
	CASE WHEN format_version=1 THEN article_url ELSE '' END, message_id, error,
	COALESCE((SELECT image_file_id FROM reviews WHERE reviews.id=articles.id),'')
	FROM articles WHERE id=?`

func scanArticle(row *sql.Row) (publication.ArticleStatus, error) {
	s := publication.ArticleStatus{Type: "article"}
	err := row.Scan(&s.PublicationID, &s.ChatID, &s.Revision, &s.Stage, &s.Status, &s.ArticlePath, &s.ArticleURL, &s.MessageID, &s.Error, &s.ImageFileID)
	if errors.Is(err, sql.ErrNoRows) {
		return publication.ArticleStatus{}, publication.Code("publication_not_found")
	}
	if err != nil {
		return publication.ArticleStatus{}, err
	}
	s.NextAction = s.Action()
	return s, nil
}

func (s *Store) ArticleStatus(ctx context.Context, id string) (publication.ArticleStatus, error) {
	return scanArticle(s.db.QueryRowContext(ctx, articleStatusQuery, id))
}

// ReserveArticle shares both the ID namespace and the quota with digest creation.
// The immediate transaction covers both checks and the durable reservation.
func (s *Store) ReserveArticle(ctx context.Context, id, channel, hash string, formatVersion, hourlyLimit int) (publication.ArticleStatus, error) {
	return s.reserveArticle(ctx, id, "", channel, hash, formatVersion, hourlyLimit)
}

func (s *Store) ReserveReviewArticle(ctx context.Context, id, token, channel, hash string, formatVersion, hourlyLimit int) (publication.ArticleStatus, error) {
	if token == "" {
		return publication.ArticleStatus{}, publication.Code("invalid_review")
	}
	return s.reserveArticle(ctx, id, token, channel, hash, formatVersion, hourlyLimit)
}

func (s *Store) reserveArticle(ctx context.Context, id, token, channel, hash string, formatVersion, hourlyLimit int) (publication.ArticleStatus, error) {
	var status publication.ArticleStatus
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if err := requireReview(ctx, tx, id, hash, token); err != nil {
			return err
		}
		var existingHash, existingChannel string
		var existingVersion int
		err := tx.QueryRowContext(ctx, "SELECT sha, channel, format_version FROM articles WHERE id=?", id).
			Scan(&existingHash, &existingChannel, &existingVersion)
		switch {
		case err == nil:
			if existingHash != hash || existingChannel != channel || existingVersion != formatVersion {
				return publication.Code("publication_conflict")
			}
		case errors.Is(err, sql.ErrNoRows):
			var digestExists, correctChannel bool
			const check = `SELECT EXISTS(SELECT 1 FROM publications WHERE id=?),
				EXISTS(SELECT 1 FROM metadata WHERE key='channel' AND value=?)`
			if err := tx.QueryRowContext(ctx, check, id, channel).Scan(&digestExists, &correctChannel); err != nil {
				return err
			}
			if digestExists {
				return publication.Code("publication_conflict")
			}
			if !correctChannel {
				return publication.Code("database_channel_mismatch")
			}
			if err := checkPublicationLimit(ctx, tx, hourlyLimit); err != nil {
				return err
			}
			const insert = `INSERT INTO articles (id,channel,sha,format_version,created,stage,state)
				VALUES (?,?,?,?,?,?,'pending')`
			// Current callers always reserve the Telegram-only format.
			stage := publication.AnnouncementStage
			if formatVersion == 1 {
				stage = publication.PageStage
			}
			if _, err := tx.ExecContext(ctx, insert, id, channel, hash, formatVersion, now(), stage); err != nil {
				return err
			}
			if err := event(ctx, tx, id, nil, "article_created"); err != nil {
				return err
			}
		default:
			return err
		}
		status, err = scanArticle(tx.QueryRowContext(ctx, articleStatusQuery, id))
		return err
	})
	return status, err
}

func (s *Store) ClaimArticleStage(ctx context.Context, before publication.ArticleStatus) (bool, error) {
	var claimed bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if before.Stage == publication.AnnouncementStage {
			var hash string
			if err := tx.QueryRowContext(ctx, "SELECT sha FROM articles WHERE id=?", before.PublicationID).Scan(&hash); err != nil {
				return err
			}
			if err := requireReview(ctx, tx, before.PublicationID, hash, ""); err != nil {
				return err
			}
		}
		const claim = `UPDATE articles SET state='publishing', error='', revision=revision+1
			WHERE id=? AND revision=? AND stage=? AND state=? AND state IN ('pending','failed')`
		result, err := tx.ExecContext(ctx, claim, before.PublicationID, before.Revision, before.Stage, before.Status)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		claimed = true
		return event(ctx, tx, before.PublicationID, nil, "article_"+string(before.Stage)+"_started")
	})
	return claimed && err == nil, err
}

func (s *Store) FinishArticleStage(ctx context.Context, id string, stage publication.ArticleStage, outcome publication.ArticleOutcome) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		return recordArticleOutcome(ctx, tx, id, stage, publication.ArticlePublishing, outcome)
	})
}

// recordArticleOutcome is also used for operator decisions. Guarding the old
// state and stage in each update keeps the receipt and audit event atomic.
func recordArticleOutcome(ctx context.Context, tx *sql.Tx, id string, stage publication.ArticleStage, before publication.ArticleState, outcome publication.ArticleOutcome) error {
	const guard = " WHERE id=? AND stage=? AND state=?"
	var result sql.Result
	var err error
	switch {
	case outcome.State == publication.ArticlePublished && stage == publication.PageStage:
		if !publication.ValidArticlePage(outcome.Path, outcome.URL) || outcome.MessageID != 0 || outcome.Error != "" {
			return publication.Code("invalid_article_outcome")
		}
		const update = `UPDATE articles SET article_path=?, article_url=?, stage='telegram',
			state='pending', error='', revision=revision+1`
		// During reconciliation of editPage the operator must confirm the
		// original page. Only createPage may establish a new address.
		const samePage = " AND (article_path='' OR (article_path=? AND article_url=?))"
		result, err = tx.ExecContext(ctx, update+guard+samePage, outcome.Path, outcome.URL, id, stage, before, outcome.Path, outcome.URL)
	case outcome.State == publication.ArticlePublished && stage == publication.AnnouncementStage:
		if outcome.MessageID <= 0 || outcome.Path != "" || outcome.URL != "" || outcome.Error != "" {
			return publication.Code("invalid_article_outcome")
		}
		const update = `UPDATE articles SET message_id=?, state='published', error='', revision=revision+1`
		result, err = tx.ExecContext(ctx, update+guard, outcome.MessageID, id, stage, before)
	case outcome.State == publication.ArticlePending && before == publication.ArticleNeedsReview,
		outcome.State == publication.ArticleFailed && before == publication.ArticlePublishing,
		outcome.State == publication.ArticleNeedsReview && before == publication.ArticlePublishing:
		requiresError := outcome.State != publication.ArticlePending
		if outcome.Path != "" || outcome.URL != "" || outcome.MessageID != 0 || requiresError != (outcome.Error != "") {
			return publication.Code("invalid_article_outcome")
		}
		const update = `UPDATE articles SET state=?, error=?, revision=revision+1`
		result, err = tx.ExecContext(ctx, update+guard, outcome.State, outcome.Error, id, stage, before)
	default:
		return publication.Code("invalid_article_outcome")
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return publication.Code("invalid_article_transition")
	}
	action := "article_" + string(stage) + "_" + string(outcome.State)
	if before == publication.ArticleNeedsReview {
		action = "operator_" + action
	}
	return event(ctx, tx, id, nil, action)
}
