package sqlitejournal

import (
	"path/filepath"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestRecoverAndReconcileInterruptedArticle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "journal.sqlite3")
	open := func() *Store {
		s, err := Open(ctx, path, articleTestChannel)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	const id = "ai:model-card"
	claimTestArticle(t, s, reserveTestArticle(t, s, id))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	uncertain := getArticle(t, s, id)
	if uncertain.Status != publication.ArticleNeedsReview || uncertain.Stage != publication.PageStage || uncertain.Error != "interrupted" {
		t.Fatal(uncertain)
	}
	if claimed, err := s.ClaimArticleStage(ctx, uncertain); err != nil || claimed {
		t.Fatal("unsafe retry", claimed, err)
	}
	page := articlePageConfirmed()
	sent := publication.ArticleOutcome{State: publication.ArticlePublished, MessageID: 21}
	absent := publication.ArticleOutcome{State: publication.ArticlePending}
	checkCode(t, s.ReconcileArticle(ctx, id, publication.AnnouncementStage, sent), "invalid_article_reconciliation")
	badPage := page
	badPage.URL = "https://invalid.example/page"
	checkCode(t, s.ReconcileArticle(ctx, id, publication.PageStage, badPage), "invalid_article_reconciliation")
	if err := s.ReconcileArticle(ctx, id, publication.PageStage, page); err != nil {
		t.Fatal(err)
	}
	// A confirmed page with no announcement attempt survives recovery as-is.
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	before := getArticle(t, s, id)
	if before.Stage != publication.AnnouncementStage || before.Status != publication.ArticlePending || before.ArticleURL != page.URL {
		t.Fatal(before)
	}
	checkCode(t, s.ReconcileArticle(ctx, id, publication.AnnouncementStage, absent), "invalid_article_reconciliation")
	claimTestArticle(t, s, before)
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileArticle(ctx, id, publication.AnnouncementStage, absent); err != nil {
		t.Fatal(err)
	}
	retry := getArticle(t, s, id)
	if retry.ArticleURL != page.URL || retry.Stage != publication.AnnouncementStage || retry.Status != publication.ArticlePending || retry.Error != "" {
		t.Fatal(retry)
	}
	claimTestArticle(t, s, retry)
	if err := s.FinishArticleStage(ctx, id, publication.AnnouncementStage, publication.ArticleOutcome{State: publication.ArticleNeedsReview, Error: "telegram_unknown"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileArticle(ctx, id, publication.AnnouncementStage, sent); err != nil {
		t.Fatal(err)
	}
	checkCode(t, s.ReconcileArticle(ctx, id, publication.AnnouncementStage, sent), "invalid_article_reconciliation")
	result := reserveTestArticle(t, s, id)
	if result.Status != publication.ArticlePublished || result.ArticleURL != page.URL || result.MessageID != 21 || result.Error != "" {
		t.Fatal(result)
	}
	for _, action := range []string{"article_telegraph_interrupted", "article_telegram_interrupted", "operator_article_telegraph_published", "operator_article_telegram_pending", "operator_article_telegram_published"} {
		var n int
		err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE publication_id=? AND action=?", id, action).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("audit %q = %d, error %v", action, n, err)
		}
	}
}
