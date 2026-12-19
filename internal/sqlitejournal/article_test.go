package sqlitejournal

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"mcp-telegram/internal/publication"
)

const articleTestChannel = "-100123456"
const articleTestHash = "2564cecd410bb4df469be9c68aef3dd7e0003b089755bf038278ca4167065c08"

func reserveTestArticle(t *testing.T, s *Store, id string) publication.ArticleStatus {
	t.Helper()
	status, err := s.ReserveArticle(t.Context(), id, articleTestChannel, articleTestHash, 1, 6)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func claimTestArticle(t *testing.T, s *Store, before publication.ArticleStatus) {
	t.Helper()
	ok, err := s.ClaimArticleStage(t.Context(), before)
	if err != nil || !ok {
		t.Fatal("claim", before.Stage, before.Status, ok, err)
	}
}

func TestArticleIdentityAndSharedQuota(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	d := digest()
	if _, err := s.Create(ctx, d, []string{d.Text}, 2); err != nil {
		t.Fatal(err)
	}
	_, err := s.ReserveArticle(ctx, d.PublicationID, articleTestChannel, articleTestHash, 1, 1)
	checkCode(t, err, "publication_conflict")
	_, err = s.ReserveArticle(ctx, "new", articleTestChannel, articleTestHash, 1, 1)
	checkCode(t, err, "publication_rate_limited")
	_, err = s.ReserveArticle(ctx, "new", "-100999", articleTestHash, 1, 2)
	checkCode(t, err, "database_channel_mismatch")

	const id = "ai:article"
	initial := reserveTestArticle(t, s, id)
	if initial.Stage != publication.PageStage || initial.Status != publication.ArticlePending || initial.Type != "article" || initial.ChatID != articleTestChannel {
		t.Fatal(initial)
	}
	replay, err := s.ReserveArticle(ctx, id, articleTestChannel, articleTestHash, 1, 1)
	if err != nil || !reflect.DeepEqual(initial, replay) {
		t.Fatal(replay, err)
	}
	for _, tc := range []struct {
		channel, hash string
		version       int
	}{{articleTestChannel, "different", 1}, {articleTestChannel, articleTestHash, 2}, {"-100999", articleTestHash, 1}} {
		_, err = s.ReserveArticle(ctx, id, tc.channel, tc.hash, tc.version, 2)
		checkCode(t, err, "publication_conflict")
	}
	d.PublicationID = id
	_, err = s.Create(ctx, d, []string{d.Text}, 2)
	checkCode(t, err, "publication_conflict")
	d.PublicationID = "another:digest"
	_, err = s.Create(ctx, d, []string{d.Text}, 2)
	checkCode(t, err, "publication_rate_limited")
}

func TestArticleAndDigestContendForSameID(t *testing.T) {
	s := testStore(t)
	db, err := sql.Open("sqlite", s.dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other := &Store{db: db, channel: s.channel}
	d := digest()
	ctx := t.Context()
	results := make(chan error, 2)
	start := make(chan struct{})
	go func() {
		<-start
		_, err := s.Create(ctx, d, []string{d.Text}, 6)
		results <- err
	}()
	go func() {
		<-start
		_, err := other.ReserveArticle(ctx, d.PublicationID, articleTestChannel, articleTestHash, 1, 6)
		results <- err
	}()
	close(start)
	a, b := <-results, <-results
	conflict := publication.Code("publication_conflict")
	if !(a == nil && errors.Is(b, conflict) || b == nil && errors.Is(a, conflict)) {
		t.Fatalf("digest/article reservations: %v, %v", a, b)
	}
}

func articlePageConfirmed() publication.ArticleOutcome {
	return publication.ArticleOutcome{State: publication.ArticlePublished, Path: "AI-Agents-11-29", URL: "https://telegra.ph/AI-Agents-11-29"}
}

func getArticle(t *testing.T, s *Store, id string) publication.ArticleStatus {
	t.Helper()
	status, err := s.ArticleStatus(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestArticleStageClaimRejectsStaleRevision(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	const id = "ai:agents"
	start := reserveTestArticle(t, s, id)
	claimTestArticle(t, s, start)
	if ok, err := s.ClaimArticleStage(ctx, start); err != nil || ok {
		t.Fatal("duplicate claim", ok, err)
	}
	page := articlePageConfirmed()
	if err := s.FinishArticleStage(ctx, id, publication.PageStage, page); err != nil {
		t.Fatal(err)
	}
	next := getArticle(t, s, id)
	if next.Stage != publication.AnnouncementStage || next.Status != publication.ArticlePending || next.ArticleURL != page.URL || next.ArticlePath != page.Path {
		t.Fatal(next)
	}
	claimTestArticle(t, s, next)
	failed := publication.ArticleOutcome{State: publication.ArticleFailed, Error: "telegram_rejected"}
	if err := s.FinishArticleStage(ctx, id, publication.AnnouncementStage, failed); err != nil {
		t.Fatal(err)
	}
	retry := getArticle(t, s, id)
	if retry.Status != publication.ArticleFailed || retry.Error != failed.Error || retry.ArticleURL != page.URL {
		t.Fatal(retry)
	}
	claimTestArticle(t, s, retry)
	if err := s.FinishArticleStage(ctx, id, publication.AnnouncementStage, failed); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimArticleStage(ctx, retry); err != nil || claimed {
		t.Fatal("claimed same stage and state with stale revision", claimed, err)
	}
	claimTestArticle(t, s, getArticle(t, s, id))
	sent := publication.ArticleOutcome{State: publication.ArticlePublished, MessageID: 17}
	if err := s.FinishArticleStage(ctx, id, publication.AnnouncementStage, sent); err != nil {
		t.Fatal(err)
	}
	result := getArticle(t, s, id)
	if result.Status != publication.ArticlePublished || result.ArticleURL != page.URL || result.MessageID != 17 || result.Error != "" {
		t.Fatal(result)
	}
}
