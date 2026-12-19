package publication_test

import (
	"context"
	"path/filepath"
	"reflect"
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
	messages     atomic.Int32
	announcement string
	send         func(context.Context) (int64, error)
}

func (a *articleAdapters) SendAnnouncement(ctx context.Context, text, image string) (int64, error) {
	a.messages.Add(1)
	a.announcement = text
	if a.send != nil {
		return a.send(ctx)
	}
	return 42, nil
}

func (a *articleAdapters) assertCalls(t *testing.T, messages int32) {
	t.Helper()
	if a.messages.Load() != messages {
		t.Fatalf("got %d calls, want %d", a.messages.Load(), messages)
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
	return store, adapters, publication.NewArticlePublisher(store, adapters, channelID, 10)
}

func articleRequest() publication.ArticleRequest {
	return publication.ArticleRequest{PublicationID: "locus-ai:2026-11-29:01", ArticleInput: publication.ArticleInput{
		Announcement: "Проверяем качество\nAI-агента 🤖",
	}}
}

func TestArticlePublishedReceiptAndRawIdentity(t *testing.T) {
	_, adapters, publisher := newArticleFixture(t)
	request := articleRequest()
	first, err := publisher.PublishArticle(t.Context(), request)
	if err != nil || first.Status != publication.ArticlePublished || first.ArticlePath != "" ||
		first.ArticleURL != "" || first.ChatID != channelID || first.MessageID != 42 ||
		first.PublicationID != request.PublicationID || first.NextAction != "none" {
		t.Fatalf("receipt = %+v, err = %v", first, err)
	}
	preview, err := publication.PreviewArticle(request.ArticleInput)
	if err != nil {
		t.Fatal(err)
	}
	if adapters.announcement != preview.Announcement {
		t.Fatalf("sent payload differs from preview: %v", err)
	}
	receipt, err := publisher.PublishArticle(t.Context(), request)
	if err != nil || !reflect.DeepEqual(receipt, first) {
		t.Fatalf("repeat = %+v, err = %v", receipt, err)
	}
	status, err := publisher.ArticleStatus(t.Context(), request.PublicationID)
	if err != nil || !reflect.DeepEqual(status, first) {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	// The renderer normalizes CRLF, but the caller supplied a different payload.
	request.Announcement = strings.ReplaceAll(request.Announcement, "\n", "\r\n")
	if _, err = publisher.PublishArticle(t.Context(), request); publication.SafeError(err) != "publication_conflict" {
		t.Fatalf("expected conflict, got %v", err)
	}
	adapters.assertCalls(t, 1)
}

func TestArticleConcurrentCallsHaveOneOwner(t *testing.T) {
	_, adapters, publisher := newArticleFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	adapters.send = func(ctx context.Context) (int64, error) {
		close(started)
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-release:
			return 1, nil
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
		t.Fatalf("publisher stopped before sending post: %v", err)
	}
	concurrent, err := publisher.PublishArticle(t.Context(), request)
	close(release)
	if err != nil || concurrent.Status != publication.ArticlePublishing || concurrent.Stage != publication.AnnouncementStage {
		t.Fatalf("concurrent = %+v, err = %v", concurrent, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	adapters.assertCalls(t, 1)
}

func TestArticleInvalidRequestsDoNotReserveID(t *testing.T) {
	store, adapters, publisher := newArticleFixture(t)
	request := articleRequest()
	disabled := publication.NewArticlePublisher(store, nil, channelID, 10)
	if _, err := disabled.PublishArticle(t.Context(), request); publication.SafeError(err) != "article_publishing_not_configured" {
		t.Fatalf("missing sender: %v", err)
	}
	request.Announcement = ""
	if _, err := publisher.PublishArticle(t.Context(), request); publication.SafeError(err) != "invalid_announcement" {
		t.Fatalf("blank announcement: %v", err)
	}
	if _, err := publisher.ArticleStatus(t.Context(), request.PublicationID); publication.SafeError(err) != "publication_not_found" {
		t.Fatalf("unexpected status: %v", err)
	}
	adapters.assertCalls(t, 0)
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
