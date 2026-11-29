package sqlitejournal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func storeReviewRequest() publication.ArticleRequest {
	return publication.ArticleRequest{PublicationID: "review:store:01", ArticleInput: publication.ArticleInput{Title: "Reviewed article", ArticleText: "Exact article text", Announcement: "Exact channel post"}}
}
func storeReviewHash(in publication.ArticleInput) string {
	raw, _ := json.Marshal(in)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestReviewOwnsPublicationNamespaceBeforeApproval(t *testing.T) {
	t.Run("review blocks digest and unapproved article", func(t *testing.T) {
		s := testStore(t)
		in := storeReviewRequest()
		if _, created, err := s.CreateReview(t.Context(), in, 123, strings.Repeat("a", 32)); err != nil || !created {
			t.Fatal(created, err)
		}
		d := publication.Digest{PublicationID: in.PublicationID, PublicationDate: "2026-11-29", Text: "Different digest"}
		if created, err := s.Create(t.Context(), d, []string{d.Text}, 100); created || !errors.Is(err, publication.Code("publication_conflict")) {
			t.Fatal("digest stole a pending review ID", created, err)
		}
		if _, err := s.ReserveArticle(t.Context(), in.PublicationID, "-100123456", storeReviewHash(in.ArticleInput), 1, 100); err == nil {
			t.Fatal("unapproved review could be reserved for public delivery")
		}
		if _, err := s.ArticleStatus(t.Context(), in.PublicationID); !errors.Is(err, publication.Code("publication_not_found")) {
			t.Fatal("unapproved article reservation leaked", err)
		}
	})
	t.Run("digest blocks review", func(t *testing.T) {
		s := testStore(t)
		in := storeReviewRequest()
		d := publication.Digest{PublicationID: in.PublicationID, PublicationDate: "2026-11-29", Text: "Reserved digest"}
		if _, err := s.Create(t.Context(), d, []string{d.Text}, 100); err != nil {
			t.Fatal(err)
		}
		if _, created, err := s.CreateReview(t.Context(), in, 123, strings.Repeat("a", 32)); created || !errors.Is(err, publication.Code("publication_conflict")) {
			t.Fatal("review stole a digest ID", created, err)
		}
	})
}

func TestReviewDecisionIsBoundToEditorTokenAndMessage(t *testing.T) {
	s := testStore(t)
	in := storeReviewRequest()
	token := strings.Repeat("a", 32)
	if _, _, err := s.CreateReview(t.Context(), in, 123, token); err != nil {
		t.Fatal(err)
	}
	if err := s.DeliverReview(t.Context(), in.PublicationID, token, 40, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token           string
		editor, message int64
	}{{token, 124, 40}, {token, 123, 41}, {strings.Repeat("b", 32), 123, 40}} {
		if _, changed, err := s.DecideReview(t.Context(), tc.token, tc.editor, tc.message, true); err == nil || changed {
			t.Fatal("invalid decision accepted", changed, err)
		}
	}
	approved, changed, err := s.DecideReview(t.Context(), token, 123, 40, true)
	if err != nil || !changed || approved.State != "approved" {
		t.Fatal(approved, changed, err)
	}
	for _, approve := range []bool{true, false} {
		d, changed, err := s.DecideReview(t.Context(), token, 123, 40, approve)
		if err != nil || changed || d.State != "approved" {
			t.Fatal("a completed decision changed", d, changed, err)
		}
	}
	if _, err := s.ReserveArticle(t.Context(), in.PublicationID, "-100123456", strings.Repeat("0", 64), 1, 100); err == nil {
		t.Fatal("approved review accepted a different content hash")
	}
	if _, err := s.ReserveArticle(t.Context(), in.PublicationID, "-100123456", storeReviewHash(in.ArticleInput), 1, 100); err != nil {
		t.Fatal("approved exact content was blocked", err)
	}
}

func TestReviewEditsPreserveOriginalMCPIdentityAndInvalidateToken(t *testing.T) {
	s := testStore(t)
	in := storeReviewRequest()
	oldToken := strings.Repeat("a", 32)
	newToken := strings.Repeat("b", 32)
	if _, _, err := s.CreateReview(t.Context(), in, 123, oldToken); err != nil {
		t.Fatal(err)
	}
	if err := s.DeliverReview(t.Context(), in.PublicationID, oldToken, 40, false); err != nil {
		t.Fatal(err)
	}
	e := approval.Edit{PublicationID: in.PublicationID, Token: oldToken, Field: "post", PromptID: 41}
	if err := s.SaveEdit(t.Context(), 123, e); err != nil {
		t.Fatal(err)
	}
	changed := in
	changed.Announcement = "Редактор изменил пост 🤖\r\nВторая строка."
	wrong := e
	wrong.PromptID++
	if _, err := s.ReplaceReview(t.Context(), 123, wrong, changed, newToken); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("unrelated reply changed draft", err)
	}
	if _, err := s.ReplaceReview(t.Context(), 124, e, changed, newToken); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("other editor changed draft", err)
	}
	d, err := s.ReplaceReview(t.Context(), 123, e, changed, newToken)
	if err != nil || d.Request != changed || d.Revision != 2 || d.Token != newToken || d.State != "preparing" || d.MessageID != 0 {
		t.Fatal(d, err)
	}
	if _, err = s.ReviewByToken(t.Context(), oldToken); !errors.Is(err, publication.Code("publication_not_found")) {
		t.Fatal("old button token still exists", err)
	}
	if _, err = s.GetEdit(t.Context(), 123); !errors.Is(err, publication.Code("edit_not_started")) {
		t.Fatal("consumed edit still exists", err)
	}
	if repeated, created, err := s.CreateReview(t.Context(), in, 123, strings.Repeat("c", 32)); err != nil || created || repeated.Request != changed || repeated.Token != newToken {
		t.Fatal("original MCP retry lost editor content", repeated, created, err)
	}
	if _, _, err = s.CreateReview(t.Context(), changed, 123, strings.Repeat("c", 32)); !errors.Is(err, publication.Code("publication_conflict")) {
		t.Fatal("changed MCP input reused the review ID", err)
	}
	if _, _, err = s.CreateReview(t.Context(), in, 124, strings.Repeat("c", 32)); !errors.Is(err, publication.Code("publication_conflict")) {
		t.Fatal("a reassigned account claimed another editor's pending draft", err)
	}
}

func TestReviewRecoveryRetainsPendingAndApprovedButInvalidatesInFlightDelivery(t *testing.T) {
	db := filepath.Join(t.TempDir(), "approval.db")
	s, err := Open(context.Background(), db, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for i, state := range []string{"preparing", "pending", "approved"} {
		in := storeReviewRequest()
		in.PublicationID += "-" + state
		token := strings.Repeat(string(rune('a'+i)), 32)
		if _, _, err = s.CreateReview(t.Context(), in, 123, token); err != nil {
			t.Fatal(err)
		}
		if state != "preparing" {
			if err = s.DeliverReview(t.Context(), in.PublicationID, token, 40+int64(i), false); err != nil {
				t.Fatal(err)
			}
		}
		if state == "approved" {
			if _, _, err = s.DecideReview(t.Context(), token, 123, 42, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	edit := approval.Edit{PublicationID: "review:store:01-pending", Token: strings.Repeat("b", 32), Field: "article", PromptID: 50}
	if err = s.SaveEdit(t.Context(), 123, edit); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveReviewOffset(t.Context(), 1001); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveReviewOffset(t.Context(), 1000); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), db, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, want string
		message  int64
	}{{"preparing", "delivery_unknown", 0}, {"pending", "pending", 41}, {"approved", "approved", 42}} {
		d, err := s.Review(t.Context(), "review:store:01-"+tc.id)
		if err != nil || d.State != tc.want || d.MessageID != tc.message {
			t.Fatal("wrong recovered review", d, err)
		}
	}
	if got, err := s.GetEdit(t.Context(), 123); err != nil || got != edit {
		t.Fatal("pending edit session lost", got, err)
	}
	if offset, err := s.ReviewOffset(t.Context()); err != nil || offset != 1001 {
		t.Fatal("offset regressed or lost", offset, err)
	}
	if drafts, err := s.ListReviews(t.Context(), 123, true); err != nil || len(drafts) != 1 || drafts[0].State != "approved" {
		t.Fatal("approved recovery queue lost", drafts, err)
	}
	if drafts, err := s.ListReviews(t.Context(), 124, false); err != nil || len(drafts) != 0 {
		t.Fatal("pending list leaked another editor's drafts", drafts, err)
	}
	if err = s.FinishReview(t.Context(), "review:store:01-approved"); err != nil {
		t.Fatal(err)
	}
	if drafts, err := s.ListReviews(t.Context(), 123, true); err != nil || len(drafts) != 0 {
		t.Fatal("completed approval remains queued", drafts, err)
	}
}
