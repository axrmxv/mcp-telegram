package approval_test

import (
	"context"
	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"slices"
	"strings"
	"testing"
)

type albumBot struct{ *privateBot }

func (b albumBot) SendReviewContent(ctx context.Context, p publication.ArticlePreview, _ string) (string, error) {
	_, err := b.Send(ctx, p.Announcement, nil, false)
	return `["photoA","videoB"]`, err
}

type albumSender struct {
	*publicDelivery
	saved      string
	incomplete bool
}

func (s *albumSender) SendContent(ctx context.Context, p publication.ArticlePreview, saved string) ([]int64, error) {
	s.posts++
	s.saved = saved
	if s.incomplete {
		return []int64{35}, &publication.SendFailure{Outcome: publication.PartUnknown, Code: "invalid_message_receipt"}
	}
	return []int64{35, 36}, nil
}

func TestAlbumApprovalAndRecovery(t *testing.T) {
	for _, partial := range []bool{false, true} {
		f := fixture(t)
		sender := &albumSender{publicDelivery: f.public, incomplete: partial}
		bind := func() {
			f.service = approval.New(f.store, publication.NewArticlePublisher(f.store, sender, reviewChannel, 100), albumBot{f.bot}, reviewEditor, reviewChannel)
		}
		bind()
		in := reviewInput()
		in.Media = []publication.MediaItem{{Type: "photo", URL: "https://example.org/a"}, {Type: "video", FileID: "initial"}}
		in.Reply = &publication.ReplyParameters{MessageID: 5, Quote: "context"}
		d := f.submit(t, in)
		if !strings.Contains(f.bot.messages[1].text, "context") || d.ImageFileID != `["photoA","videoB"]` {
			t.Fatal("missing reply or pins")
		}
		changed := in
		changed.Media = slices.Clone(in.Media)
		changed.Media[1].FileID = "different"
		if _, err := f.service.PublishArticle(t.Context(), changed); err != publication.Code("publication_conflict") {
			t.Fatal(err)
		}
		f.restart(t)
		bind()
		handle(t, f.service, callback(d, "approve"))
		handle(t, f.service, callback(d, "approve"))
		if sender.saved != d.ImageFileID || sender.posts != 1 {
			t.Fatalf("bad pin or duplicate send %q %d", sender.saved, sender.posts)
		}
		f.restart(t)
		bind()
		status, err := f.service.PublishArticle(t.Context(), in)
		if err != nil || sender.posts != 1 {
			t.Fatal(status, err)
		}
		if partial {
			if status.AlbumSize != 2 || status.Status != publication.ArticleNeedsReview || !slices.Equal(status.MessageIDs, []int64{35}) {
				t.Fatal(status)
			}
			for _, bad := range []publication.ArticleOutcome{{State: publication.ArticlePending}, {State: publication.ArticlePublished, MessageID: 35}, {State: publication.ArticlePublished, MessageID: 36, MessageIDs: []int64{36, 37}}} {
				if err := f.store.ReconcileArticle(t.Context(), in.PublicationID, publication.AnnouncementStage, bad); err != publication.Code("invalid_article_reconciliation") {
					t.Fatal("bad reconciliation", err)
				}
			}
			if err := f.store.ReconcileArticle(t.Context(), in.PublicationID, publication.AnnouncementStage, publication.ArticleOutcome{State: publication.ArticlePublished, MessageID: 35, MessageIDs: []int64{35, 36}}); err != nil {
				t.Fatal(err)
			}
		} else if status.Status != publication.ArticlePublished || status.MessageID != 35 || !slices.Equal(status.MessageIDs, []int64{35, 36}) {
			t.Fatal(status)
		}
	}
}
