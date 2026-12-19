package approval_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

const fullCatalog = `[{"id":"channel:123456789","type":"channel","name":"News"},{"id":"channel:99","type":"supergroup","name":"Forum","topics":[5]},{"id":"chat:3","type":"group","name":"Team"}]`
const restrictedCatalog = `[{"id":"chat:3","type":"group","name":"Team"}]`

type routeSender struct {
	routes  []publication.Route
	photos  []string
	failure error
}

func (b *routeSender) Send(ctx context.Context, text string) (int64, error) {
	return b.SendAnnouncement(ctx, text, "")
}

func (b *routeSender) SendAnnouncement(ctx context.Context, text, photo string) (int64, error) {
	route, ok := publication.RouteFromContext(ctx)
	if !ok {
		return 0, errors.New("route missing")
	}
	b.routes = append(b.routes, route)
	b.photos = append(b.photos, photo)
	if b.failure != nil {
		return 0, b.failure
	}
	return int64(len(b.routes)), nil
}

func openRouted(t *testing.T, path, catalog, def string, bot *privateBot, sender *routeSender) (*reviewFixture, *publication.ArticlePublisher, *publication.Publisher) {
	t.Helper()
	c, err := publication.ParseTargets(catalog, def)
	if err != nil {
		t.Fatal(err)
	}
	s, err := sqlitejournal.OpenTargets(t.Context(), path, c, "123:local")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	articles := publication.NewArticlePublisher(s, sender, c.DefaultChatID(), 100)
	articles.SetTargets(c)
	reviews := approval.New(s, articles, bot, reviewEditor, c.DefaultChatID())
	reviews.SetTargets(c)
	digests := publication.NewPublisher(s, sender, 100)
	digests.SetTargets(c)
	f := &reviewFixture{store: s, bot: bot, service: reviews}
	t.Cleanup(func() {
		digests.Close()
		if f.store != nil {
			_ = f.store.Close()
		}
	})
	return f, articles, digests
}

func TestDestinationMatrix(t *testing.T) {
	for _, tc := range []struct {
		id    string
		topic int64
		name  string
	}{
		{"channel:123456789", 0, "News"}, {"channel:99", 0, "Forum"}, {"channel:99", 5, "Forum"}, {"chat:3", 0, "Team"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			sender := &routeSender{}
			f, a, digests := openRouted(t, filepath.Join(t.TempDir(), "matrix.db"), fullCatalog, "", &privateBot{}, sender)
			in := reviewInput()
			in.TargetChatID = tc.id
			in.MessageThreadID = tc.topic
			in.ImageFileID = "src"
			draft := f.submit(t, in)
			control := f.bot.messages[len(f.bot.messages)-1].text
			if !strings.Contains(control, tc.id) || !strings.Contains(control, tc.name) || !strings.Contains(control, draft.ChatID) || (tc.topic > 0 && !strings.Contains(control, "Тема 5")) {
				t.Fatal(control)
			}
			handle(t, f.service, callback(draft, "approve"))
			handle(t, f.service, callback(draft, "approve"))
			if len(sender.routes) != 1 || sender.photos[0] != "reviewed-photo-file" {
				t.Fatal(sender)
			}
			in.PublicationID = "direct"
			result, err := a.PublishArticle(t.Context(), in)
			if err != nil || result.ChatID != draft.ChatID || result.MessageThreadID != tc.topic || result.Status != publication.ArticlePublished {
				t.Fatal(result, err)
			}
			dig := publication.Digest{PublicationID: "daily", Text: "daily", PublicationDate: "2026-01-01", TargetChatID: tc.id, MessageThreadID: tc.topic}
			snap, err := digests.Publish(t.Context(), dig)
			if err != nil || snap.ChatID != draft.ChatID || snap.MessageThreadID != tc.topic || snap.Status != publication.Published {
				t.Fatal(snap, err)
			}
			if len(sender.routes) != 3 {
				t.Fatal(sender)
			}
			for _, route := range sender.routes {
				if route.TargetChatID != tc.id || route.MessageThreadID != tc.topic {
					t.Fatal(route)
				}
			}
			in.MessageThreadID = 6
			if _, err := a.PublishArticle(t.Context(), in); !errors.Is(err, publication.Code("publication_conflict")) {
				t.Fatal(err)
			}
			in.PublicationID = "bad"
			if _, err := a.PublishArticle(t.Context(), in); !errors.Is(err, publication.Code("target_not_allowed")) {
				t.Fatal(err)
			}
			if _, err := f.store.ArticleStatus(t.Context(), "bad"); !errors.Is(err, publication.Code("publication_not_found")) {
				t.Fatal(err)
			}
		})
	}
}

func TestRestartPreservesDestinationAndHonorsRevocation(t *testing.T) {
	for name, catalog := range map[string]string{"new default": fullCatalog, "revoked": restrictedCatalog} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "restart.db")
			bot := &privateBot{}
			sender := &routeSender{failure: &publication.SendFailure{Outcome: publication.PartFailed, Code: "unavailable"}}
			f, a, digests := openRouted(t, path, fullCatalog, "channel:123456789", bot, sender)
			in := reviewInput()
			draft := f.submit(t, in)
			direct := in
			direct.PublicationID = "direct"
			if s, e := a.PublishArticle(ctx, direct); e != nil || s.Status != publication.ArticleFailed {
				t.Fatal(s, e)
			}
			dig := publication.Digest{PublicationID: "daily", Text: "daily", PublicationDate: "2026-01-01"}
			if snap, e := digests.Publish(ctx, dig); e != nil || snap.Status != publication.Failed {
				t.Fatal(snap, e)
			}
			digests.Close()
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			f.store = nil
			sender = &routeSender{}
			f, a, digests = openRouted(t, path, catalog, "chat:3", bot, sender)
			bad := in
			bad.TargetChatID = "chat:3"
			if _, e := f.service.PublishArticle(ctx, bad); !errors.Is(e, publication.Code("publication_conflict")) {
				t.Fatal(e)
			}
			bad.PublicationID = "direct"
			if _, e := a.PublishArticle(ctx, bad); !errors.Is(e, publication.Code("publication_conflict")) {
				t.Fatal(e)
			}
			changed := dig
			changed.TargetChatID = "chat:3"
			if _, e := digests.Publish(ctx, changed); !errors.Is(e, publication.Code("publication_conflict")) {
				t.Fatal(e)
			}
			handle(t, f.service, callback(draft, "approve"))
			_, reviewErr := f.service.PublishArticle(ctx, in)
			_, postErr := a.PublishArticle(ctx, direct)
			_, digestErr := digests.Resume(ctx, dig.PublicationID)
			for _, err := range []error{reviewErr, postErr, digestErr} {
				if catalog == fullCatalog && err != nil || catalog == restrictedCatalog && !errors.Is(err, publication.Code("target_not_allowed")) {
					t.Fatal(err)
				}
			}
			if catalog == restrictedCatalog {
				if len(sender.routes) != 0 || f.draft(t, in.PublicationID).State != "pending" {
					t.Fatal(sender)
				}
				return
			}
			if len(sender.routes) != 3 {
				t.Fatal(sender)
			}
			for _, route := range sender.routes {
				if route.ChatID != "-1000123456789" {
					t.Fatal(route)
				}
			}
		})
	}
}

func TestDisableApprovalDoesNotRepublishReviewedDraft(t *testing.T) {
	for _, state := range []string{"pending", "rejected", "approved"} {
		t.Run(state, func(t *testing.T) {
			sender := &routeSender{}
			f, articles, _ := openRouted(t, filepath.Join(t.TempDir(), "approval.db"), fullCatalog, "chat:3", &privateBot{}, sender)
			in := reviewInput()
			d := f.submit(t, in)
			wantState, wantAction := "awaiting_approval", "restore_approval_mode"
			if state == "rejected" {
				handle(t, f.service, callback(d, "reject"))
				wantState, wantAction = "rejected", "none"
			}
			if state == "approved" {
				handle(t, f.service, callback(d, "approve"))
				wantState, wantAction = "published", "none"
			}
			before := len(sender.routes)
			targets, err := publication.ParseTargets(fullCatalog, "channel:99")
			if err != nil {
				t.Fatal(err)
			}
			direct := approval.NewDirect(f.store, articles, targets.DefaultChatID(), targets)
			got, err := direct.PublishArticle(t.Context(), in)
			if err != nil || got.ChatID != "-3" || string(got.Status) != wantState || got.NextAction != wantAction {
				t.Fatal(got, err)
			}
			in.TargetChatID = "channel:99"
			if _, err := direct.PublishArticle(t.Context(), in); !errors.Is(err, publication.Code("publication_conflict")) {
				t.Fatal(err)
			}
			if len(sender.routes) != before {
				t.Fatal(sender)
			}
		})
	}
}
