package publication_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestArticleDefinitiveAnnouncementFailureResumesAtTelegram(t *testing.T) {
	_, adapters, publisher := newArticleFixture(t)
	adapters.send = func(context.Context) (int64, error) {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "telegram_forbidden"}
	}
	in := articleRequest()
	status, err := publisher.PublishArticle(t.Context(), in)
	if err != nil || status.Status != publication.ArticleFailed || status.Stage != publication.AnnouncementStage ||
		status.ArticleURL != "" || status.Error != "telegram_forbidden" || status.NextAction != "retry_same_request" {
		t.Fatalf("rejection = %+v, err = %v", status, err)
	}
	adapters.send = nil
	status, err = publisher.PublishArticle(t.Context(), in)
	if err != nil || status.Status != publication.ArticlePublished {
		t.Fatalf("resumed = %+v, err = %v", status, err)
	}
	adapters.assertCalls(t, 2)
}

func TestUnknownArticleOutcomeRemainsBlockedAfterRestart(t *testing.T) {
	stage := publication.AnnouncementStage
	path := filepath.Join(t.TempDir(), "journal.db")
	store := openArticleStore(t, path)
	adapters := &articleAdapters{}
	// The remote write occurred, but its acknowledgement was lost.
	lost := errors.New("network error containing private details")
	adapters.send = func(context.Context) (int64, error) { return 0, lost }
	publisher := publication.NewArticlePublisher(store, adapters, channelID, 10)
	in := articleRequest()
	status, err := publisher.PublishArticle(t.Context(), in)
	closeErr := store.Close()
	if err != nil || closeErr != nil || status.Status != publication.ArticleNeedsReview || status.Stage != stage ||
		status.NextAction != "operator_reconcile" || status.Error != "transport_outcome_unknown" {
		t.Fatalf("ambiguous = %+v, err = %v, close = %v", status, err, closeErr)
	}
	reopened := openArticleStore(t, path)
	defer reopened.Close()
	if err := reopened.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	publisher = publication.NewArticlePublisher(reopened, adapters, channelID, 10)
	repeat, err := publisher.PublishArticle(t.Context(), in)
	if err != nil || !reflect.DeepEqual(repeat, status) {
		t.Fatalf("post-restart = %+v, err = %v", repeat, err)
	}
	adapters.assertCalls(t, 1)
}

func TestTelegramReceiptSurvivesDisconnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	store := openArticleStore(t, path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	adapters := &articleAdapters{}
	adapters.send = func(context.Context) (int64, error) {
		cancel()
		return 42, nil
	}
	publisher := publication.NewArticlePublisher(store, adapters, channelID, 10)
	in := articleRequest()
	_, err := publisher.PublishArticle(ctx, in)
	closeErr := store.Close()
	if !errors.Is(err, context.Canceled) || closeErr != nil {
		t.Fatalf("expected canceled client, got %v, close = %v", err, closeErr)
	}
	adapters.assertCalls(t, 1)
	reopened := openArticleStore(t, path)
	defer reopened.Close()
	if err := reopened.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	publisher = publication.NewArticlePublisher(reopened, adapters, channelID, 10)
	status, err := publisher.ArticleStatus(t.Context(), in.PublicationID)
	if err != nil || status.Status != publication.ArticlePublished || status.MessageID != 42 || status.Stage != publication.AnnouncementStage || status.ArticleURL != "" {
		t.Fatalf("saved = %+v, err = %v", status, err)
	}
	status, err = publisher.PublishArticle(t.Context(), in)
	if err != nil || status.Status != publication.ArticlePublished {
		t.Fatalf("resumed = %+v, err = %v", status, err)
	}
	adapters.assertCalls(t, 1)
}
