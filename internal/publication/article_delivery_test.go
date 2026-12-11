package publication_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

const (
	channelID = "-10012345"
	pagePath  = "LLM-11-29"
	pageURL   = "https://telegra.ph/LLM-11-29"
)

type articleAdapters struct {
	pages, messages              atomic.Int32
	title, content, announcement string
	create                       func(context.Context) (string, string, error)
	send                         func(context.Context) (int64, error)
}

func (a *articleAdapters) CreatePage(ctx context.Context, title string, content []byte) (string, string, error) {
	a.pages.Add(1)
	a.title, a.content = title, string(content)
	if a.create != nil {
		return a.create(ctx)
	}
	return pagePath, pageURL, nil
}

func (a *articleAdapters) EditPage(ctx context.Context, path, title string, content []byte) (string, string, error) {
	panic("unexpected page update")
}

func (a *articleAdapters) SendAnnouncement(ctx context.Context, text, url, image string) (int64, error) {
	a.messages.Add(1)
	a.announcement = text
	if url != pageURL || !strings.HasSuffix(text, "\n\n"+publication.ArticleLinkLabel) {
		panic("incorrect announcement payload")
	}
	if a.send != nil {
		return a.send(ctx)
	}
	return 42, nil
}

func (a *articleAdapters) assertCalls(t *testing.T, pages, messages int32) {
	t.Helper()
	if a.pages.Load() != pages || a.messages.Load() != messages {
		t.Fatalf("got calls %d/%d, want %d/%d", a.pages.Load(), a.messages.Load(), pages, messages)
	}
}

func openArticleStore(t *testing.T, path string) *sqlitejournal.Store {
	t.Helper()
	store, err := sqlitejournal.Open(t.Context(), path, channelID)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func newArticleFixture(t *testing.T) (*sqlitejournal.Store, *articleAdapters, *publication.ArticlePublisher) {
	t.Helper()
	store := openArticleStore(t, filepath.Join(t.TempDir(), "journal.db"))
	t.Cleanup(func() { _ = store.Close() })
	adapters := &articleAdapters{}
	return store, adapters, publication.NewArticlePublisher(store, adapters, adapters, channelID, 10)
}

func articleRequest() publication.ArticleRequest {
	return publication.ArticleRequest{PublicationID: "locus-ai:2026-11-29:01", ArticleInput: publication.ArticleInput{
		Title: "Оценка AI-агента", ArticleText: "Как проверять точность?\n\nСравним ответы с эталоном.",
		Announcement: "Проверяем качество AI-агента 🤖",
	}}
}

func TestArticlePublishedReceiptAndRawIdentity(t *testing.T) {
	_, adapters, publisher := newArticleFixture(t)
	request := articleRequest()
	first, err := publisher.PublishArticle(t.Context(), request)
	if err != nil || first.Status != publication.ArticlePublished || first.ArticlePath != pagePath ||
		first.ArticleURL != pageURL || first.ChatID != channelID || first.MessageID != 42 ||
		first.PublicationID != request.PublicationID || first.NextAction != "none" {
		t.Fatalf("receipt = %+v, err = %v", first, err)
	}
	preview, err := publication.PreviewArticle(request.ArticleInput)
	if err != nil {
		t.Fatal(err)
	}
	content, err := preview.TelegraphContent()
	if err != nil || adapters.title != preview.Title || adapters.content != string(content) || adapters.announcement != preview.Announcement {
		t.Fatalf("sent payload differs from preview: %v", err)
	}
	receipt, err := publisher.PublishArticle(t.Context(), request)
	if err != nil || receipt != first {
		t.Fatalf("repeat = %+v, err = %v", receipt, err)
	}
	status, err := publisher.ArticleStatus(t.Context(), request.PublicationID)
	if err != nil || status != first {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	// The renderer normalizes CRLF, but the caller supplied a different payload.
	request.ArticleText = strings.ReplaceAll(request.ArticleText, "\n", "\r\n")
	if _, err = publisher.PublishArticle(t.Context(), request); publication.SafeError(err) != "publication_conflict" {
		t.Fatalf("expected conflict, got %v", err)
	}
	adapters.assertCalls(t, 1, 1)
}

func TestArticleConcurrentCallsHaveOneOwner(t *testing.T) {
	_, adapters, publisher := newArticleFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	adapters.create = func(ctx context.Context) (string, string, error) {
		close(started)
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-release:
			return pagePath, pageURL, nil
		}
	}
	request := articleRequest()
	done := make(chan error, 1)
	go func() {
		_, err := publisher.PublishArticle(t.Context(), request)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("publisher stopped before creating page: %v", err)
	}
	concurrent, err := publisher.PublishArticle(t.Context(), request)
	close(release)
	if err != nil || concurrent.Status != publication.ArticlePublishing || concurrent.Stage != publication.PageStage {
		t.Fatalf("concurrent = %+v, err = %v", concurrent, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	adapters.assertCalls(t, 1, 1)
}

func TestArticleInvalidRequestsDoNotReserveID(t *testing.T) {
	store, adapters, publisher := newArticleFixture(t)
	request := articleRequest()
	disabled := publication.NewArticlePublisher(store, nil, adapters, channelID, 10)
	if _, err := disabled.PublishArticle(t.Context(), request); publication.SafeError(err) != "article_publishing_not_configured" {
		t.Fatalf("missing token: %v", err)
	}
	request.Announcement = ""
	if _, err := publisher.PublishArticle(t.Context(), request); publication.SafeError(err) != "invalid_announcement" {
		t.Fatalf("blank announcement: %v", err)
	}
	if _, err := publisher.ArticleStatus(t.Context(), request.PublicationID); publication.SafeError(err) != "publication_not_found" {
		t.Fatalf("unexpected status: %v", err)
	}
	adapters.assertCalls(t, 0, 0)
}

func TestArticlePageIdentity(t *testing.T) {
	for _, tc := range []struct {
		path, url string
		valid     bool
	}{
		{pagePath, pageURL, true},
		{"Искусственный-интеллект", "https://telegra.ph/Искусственный-интеллект", true},
		{"a", "https://telegra.ph/a?", false},
		{"a", "https://telegra.ph/a#", false},
		{"a", "https://example.org/a", false},
		{"a", "https://telegra.ph/ab", false},
		{"a", "https://token@telegra.ph/a", false},
		{"%2E%2E", "https://telegra.ph/%2E%2E", false},
		{"a/b", "https://telegra.ph/a%2fb", false},
	} {
		if got := publication.ValidArticlePage(tc.path, tc.url); got != tc.valid {
			t.Errorf("ValidArticlePage(%q,%q) = %t", tc.path, tc.url, got)
		}
	}
}
