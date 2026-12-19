package sqlitejournal

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-telegram/internal/publication"
)

func routedFixture(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := os.ReadFile("testdata/" + name + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRoutedDigestMigration(t *testing.T) {
	path := routedFixture(t, "publication-journal")
	targets, err := publication.ParseTargets("", "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := OpenTargets(t.Context(), path, targets, "123:local")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		if snap := mustStatus(t, s, "legacy:sent", "published"); snap.ChatID != "-100123456" || *snap.Parts[0].MessageID != 42 {
			t.Fatal(snap)
		}
		mustStatus(t, s, "legacy:interrupted", "unknown")
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoutedTelegramMigration(t *testing.T) {
	path := routedFixture(t, "telegram-journal")
	ctx := t.Context()
	const saved = "-1000123456789"
	const catalog = `[{"id":"channel:123456789","type":"channel","name":"News"},{"id":"chat:3","type":"group","name":"Default"}]`
	targets, err := publication.ParseTargets(catalog, "chat:3")
	if err != nil {
		t.Fatal(err)
	}
	wrong, _ := publication.ParseTargets("", "-1000000000888")
	if _, err := OpenTargets(ctx, path, wrong, "123:local"); !errors.Is(err, publication.Code("database_channel_mismatch")) {
		t.Fatal(err)
	}
	for _, token := range []string{"123:local", "123:rotated"} {
		s, err := OpenTargets(ctx, path, targets, token)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if got := getArticle(t, s, "old"); got.ArticleURL != "https://telegra.ph/Archive-12-01" || got.MessageID != 21 || got.ChatID != saved {
			t.Fatal(got)
		}
		if got := getArticle(t, s, "sent"); got.MessageID != 22 || got.ChatID != saved {
			t.Fatal(got)
		}
		if got := getArticle(t, s, "interrupted"); got.Status != publication.ArticleNeedsReview || got.ChatID != saved {
			t.Fatal(got)
		}
		if snap := mustStatus(t, s, "daily", "unknown"); snap.ChatID != saved || *snap.Parts[0].MessageID != 23 || snap.Parts[1].State != publication.PartUnknown {
			t.Fatal(snap)
		}
		if err := s.PrepareResume(ctx, "daily"); !errors.Is(err, publication.Code("reconcile_unknown_first")) {
			t.Fatal(err)
		}
		if d, e := s.Review(ctx, "sent"); e != nil || !d.Finished || d.State != "approved" || d.ChatID != saved {
			t.Fatal(d, e)
		}
		if d, e := s.Review(ctx, "unreserved"); e != nil || d.ChatID != saved || d.State != "delivery_unknown" {
			t.Fatal(d, e)
		}
		in := publication.ArticleRequest{PublicationID: "draft", ArticleInput: publication.ArticleInput{Announcement: "original", ImageURL: "https://example.org/photo.jpg"}}
		if d, created, e := s.CreateReview(ctx, in, 123, strings.Repeat("x", 32)); e != nil || created || d.Revision != 2 || d.Request.Announcement != "corrected" || d.ChatID != saved || d.ImageFileID != "reviewed-photo" {
			t.Fatal(d, e)
		}
		if edit, e := s.GetEdit(ctx, 123); e != nil || edit.PromptID != 53 {
			t.Fatal(edit, e)
		}
		if st, e := s.ReserveRoutedArticle(ctx, publication.ArticleRequest{PublicationID: "interrupted", ArticleInput: publication.ArticleInput{Announcement: "in transit"}}, "", 100); e != nil || st.Status != publication.ArticleNeedsReview {
			t.Fatal(st, e)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := OpenTargets(ctx, path, targets, "456:local"); !errors.Is(err, publication.Code("database_bot_mismatch")) {
		t.Fatal(err)
	}
	if _, err := Open(ctx, path, saved); !errors.Is(err, publication.Code("database_channel_mismatch")) {
		t.Fatal(err)
	}
	s, err := OpenTargets(ctx, path, targets, "123:test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, ok, err := s.ReopenReview(ctx, strings.Repeat("c", 32))
	if err != nil || !ok {
		t.Fatal(err)
	}
	if st, e := s.ReserveRoutedArticle(ctx, d.Request, d.Token, 100); e != nil || st.ChatID != saved {
		t.Fatal(st, e)
	}
}

func TestStoredRouteCannotBeSubstituted(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	in := storeReviewRequest()
	token := strings.Repeat("a", 32)
	if _, _, e := s.CreateReview(ctx, in, 123, token); e != nil {
		t.Fatal(e)
	}
	st, err := s.ReserveReviewArticle(ctx, in.PublicationID, token, articleTestChannel, in.Hash(), publication.PostFormatVersion, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DeliverReview(ctx, in.PublicationID, token, 50, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.DecideReview(ctx, token, 123, 50, true); err != nil {
		t.Fatal(err)
	}
	altered := st
	altered.MessageThreadID = 1
	if ok, err := s.ClaimArticleStage(ctx, altered); err != nil || ok {
		t.Fatal(ok, err)
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE reviews SET channel='-9' WHERE id=?", in.PublicationID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimArticleStage(ctx, st); ok || !errors.Is(err, publication.Code("publication_conflict")) {
		t.Fatal(ok, err)
	}
}
