package sqlitejournal

import (
	"context"
	"database/sql"
	"errors"

	"mcp-telegram/internal/publication"
)

// Called while the offline process owns the journal lock. The database guard
// independently requires the stage to have an unresolved external write.
func (s *Store) ReconcileArticle(ctx context.Context, id string, stage publication.ArticleStage, outcome publication.ArticleOutcome) error {
	if outcome.State != publication.ArticlePending && outcome.State != publication.ArticlePublished {
		return publication.Code("invalid_article_reconciliation")
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		err := recordArticleOutcome(ctx, tx, id, stage, publication.ArticleNeedsReview, outcome)
		if errors.Is(err, publication.Code("invalid_article_transition")) || errors.Is(err, publication.Code("invalid_article_outcome")) {
			return publication.Code("invalid_article_reconciliation")
		}
		return err
	})
}

func recoverArticles(ctx context.Context, tx *sql.Tx) error {
	const record = `INSERT INTO events (publication_id,number,action,at)
		SELECT id,NULL,'article_' || stage || '_interrupted',? FROM articles WHERE state='publishing'`
	if _, err := tx.ExecContext(ctx, record, now()); err != nil {
		return err
	}
	const recover = `UPDATE articles SET state='needs_review', error='interrupted', revision=revision+1
		WHERE state='publishing'`
	_, err := tx.ExecContext(ctx, recover)
	return err
}
