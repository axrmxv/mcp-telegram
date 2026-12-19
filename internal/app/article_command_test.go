package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

func TestArticleCommandValidationBeforeOpeningJournal(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	for _, tc := range []struct {
		args []string
		code publication.Code
	}{
		{[]string{"confirm-article", "model-eval"}, "operator_confirmation_required"},
		{[]string{"confirm-article", "model-eval", "--article-path", "AI-11-29", "--article-url", "https://example.com/AI-11-29", "--confirmed"}, "invalid_article_page"},
		{[]string{"confirm-article", "model-eval", "--article-path", "AI-11-29", "--article-url", "https://telegra.ph/other", "--confirmed"}, "invalid_article_page"},
		{[]string{"confirm-announcement", "model-eval", "--message-id", "0", "--confirmed"}, "positive_message_id_required"},
		{[]string{"confirm-absent", "model-eval", "--confirmed"}, "invalid_article_stage"},
		{[]string{"confirm-absent", "model-eval", "--stage", "both", "--confirmed"}, "invalid_article_stage"},
		{[]string{"confirm-absent", "model-eval", "--stage", "telegraph"}, "operator_confirmation_required"},
		{[]string{"confirm-absent", "model-eval", "--stage", "telegram", "--message-id", "42", "--confirmed"}, "invalid_arguments"},
	} {
		if err := Run(t.Context(), append([]string{"admin"}, tc.args...), io.Discard); !errors.Is(err, tc.code) {
			t.Errorf("%v: got %v, want %s before configuration is loaded", tc.args, err, tc.code)
		}
	}
}

func TestOfflineStatusIncludesReviewWithoutPage(t *testing.T) {
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.ApprovalRequired, cfg.ReviewerID = true, 123
	store, err := sqlitejournal.Open(ctx, cfg.Database, cfg.Channel)
	if err != nil {
		t.Fatal(err)
	}
	in := publication.ArticleRequest{
		PublicationID: "review:offline",
		ArticleInput:  publication.ArticleInput{Title: "Title", ArticleText: "Private draft", Announcement: "Post"},
	}
	_, _, err = store.CreateReview(ctx, in, cfg.ReviewerID, strings.Repeat("a", 32))
	if closeErr := store.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	var out bytes.Buffer
	if err := runConfigured(ctx, command{name: "status", id: in.PublicationID}, &out, cfg, ""); err != nil {
		t.Fatal(err)
	}
	var got publication.ArticleStatus
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Status != publication.ArticleNeedsReview ||
		got.NextAction != "open_draft_in_bot" || got.Stage != "review" || strings.Contains(out.String(), in.ArticleText) {
		t.Fatal(got, err)
	}
}

func TestOfflineArticleReconciliation(t *testing.T) {
	const (
		id   = "ai:agent-eval"
		path = "Agent-evaluation-11-29"
		url  = "https://telegra.ph/" + path
	)
	for _, tc := range []struct {
		name      string
		stage     publication.ArticleStage
		args      []string
		wantStage publication.ArticleStage
		wantState publication.ArticleState
	}{
		{"found page", publication.PageStage, []string{"confirm-article", id, "--article-path", path, "--article-url", url, "--confirmed"}, publication.AnnouncementStage, publication.ArticlePending},
		{"found post", publication.AnnouncementStage, []string{"confirm-announcement", id, "--message-id", "918", "--confirmed"}, publication.AnnouncementStage, publication.ArticlePublished},
		{"missing page", publication.PageStage, []string{"confirm-absent", id, "--stage", "telegraph", "--confirmed"}, publication.PageStage, publication.ArticlePending},
		{"missing post", publication.AnnouncementStage, []string{"confirm-absent", id, "--stage", "telegram", "--confirmed"}, publication.AnnouncementStage, publication.ArticlePending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cfg := testConfig(t)
			store, err := sqlitejournal.Open(ctx, cfg.Database, cfg.Channel)
			if err != nil {
				t.Fatal(err)
			}
			status, err := store.ReserveArticle(ctx, id, cfg.Channel, strings.Repeat("a", 64), 1, 6)
			if err != nil {
				t.Fatal(err)
			}
			claim := func(s publication.ArticleStatus) {
				t.Helper()
				if claimed, err := store.ClaimArticleStage(ctx, s); err != nil || !claimed {
					t.Fatalf("claim: %v, %v", claimed, err)
				}
			}
			claim(status)
			if tc.stage == publication.AnnouncementStage {
				err := store.FinishArticleStage(ctx, id, publication.PageStage, publication.ArticleOutcome{State: publication.ArticlePublished, Path: path, URL: url})
				if err != nil {
					t.Fatal(err)
				}
				status, err = store.ArticleStatus(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				claim(status)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			// Each command uses the normal startup/recovery path and its own OS lock.
			run := func(args ...string) (publication.ArticleStatus, error) {
				t.Helper()
				var result publication.ArticleStatus
				cmd, err := parseCommand(append([]string{"admin"}, args...))
				if err != nil {
					return result, err
				}
				var out bytes.Buffer
				if err := runConfigured(ctx, cmd, &out, cfg, ""); err != nil {
					return result, err
				}
				err = json.Unmarshal(out.Bytes(), &result)
				return result, err
			}
			before, err := run("status", id)
			if err != nil || before.Type != "article" || before.Status != publication.ArticleNeedsReview || before.Stage != tc.stage {
				t.Fatal("interrupted status", before, err)
			}
			otherStage := publication.PageStage
			if tc.stage == publication.PageStage {
				otherStage = publication.AnnouncementStage
			}
			if _, err := run("confirm-absent", id, "--stage", string(otherStage), "--confirmed"); err == nil {
				t.Fatal("accepted reconciliation of another stage")
			}
			after, err := run(tc.args...)
			if err != nil || after.Status != tc.wantState || after.Stage != tc.wantStage {
				t.Fatal("reconciled status", after, err)
			}
			if after.Stage == publication.AnnouncementStage && (after.ArticleURL != url || after.ArticlePath != path) {
				t.Fatal("lost confirmed page in receipt", after)
			}
			if after.Status == publication.ArticlePublished && after.MessageID != 918 {
				t.Fatal("wrong message ID", after)
			}
			if _, err := run(tc.args...); err == nil {
				t.Fatal("accepted repeated operator decision")
			}
		})
	}
}
