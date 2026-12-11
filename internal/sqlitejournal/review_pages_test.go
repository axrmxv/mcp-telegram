package sqlitejournal

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func TestReviewPreparationCannotClaimChannelDelivery(t *testing.T) {
	s := testStore(t)
	in := storeReviewRequest()
	token := strings.Repeat("a", 32)
	if _, _, err := s.CreateReview(t.Context(), in, 123, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveReviewArticle(t.Context(), in.PublicationID, strings.Repeat("b", 32), articleTestChannel, storeReviewHash(in.ArticleInput), 1, 100); publication.SafeError(err) != "review_changed" {
		t.Fatal("stale token was accepted", err)
	}
	if _, err := s.ReserveReviewArticle(t.Context(), in.PublicationID, token, articleTestChannel, "different", 1, 100); publication.SafeError(err) != "publication_conflict" {
		t.Fatal("different page payload accepted", err)
	}
	status, err := s.ReserveReviewArticle(t.Context(), in.PublicationID, token, articleTestChannel, storeReviewHash(in.ArticleInput), 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	claimTestArticle(t, s, status)
	if err = s.FinishArticleStage(t.Context(), in.PublicationID, publication.PageStage, articlePageConfirmed()); err != nil {
		t.Fatal(err)
	}
	status = getArticle(t, s, in.PublicationID)
	if claimed, err := s.ClaimArticleStage(t.Context(), status); claimed || publication.SafeError(err) != "telegram_approval_required" {
		t.Fatal("page preparation bypassed channel approval", claimed, err)
	}
}

func TestReviewPageMigrationPreservesReceiptsAndActiveEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v06.sqlite3")
	legacy := strings.Replace(schema, "stage = 'telegraph' AND ((article_path = '' AND article_url = '') OR (article_path <> '' AND article_url <> ''))", "stage = 'telegraph' AND article_path = '' AND article_url = ''", 1)
	legacy = strings.Replace(legacy, ",\n image_file_id TEXT NOT NULL DEFAULT ''", "", 1)
	legacy = strings.ReplaceAll(legacy, ",'image'", "")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(legacy); err != nil {
		t.Fatal(err)
	}
	in := storeReviewRequest()
	raw, _ := json.Marshal(in)
	token := strings.Repeat("a", 32)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"INSERT INTO metadata VALUES('channel',?)", []any{articleTestChannel}},
		{`INSERT INTO articles(id,channel,sha,format_version,created,stage,state,article_path,article_url,message_id) VALUES('published',?,?,1,0,'telegram','published','Saved-12-09','https://telegra.ph/Saved-12-09',42)`, []any{articleTestChannel, articleTestHash}},
		{`INSERT INTO reviews(id,original_payload,payload,editor,token,state,created,control_message_id) VALUES(?,?,?,123,?,'pending',0,40)`, []any{in.PublicationID, string(raw), string(raw), token}},
		{`INSERT INTO review_edits VALUES(123,?,?,'article',41)`, []any{in.PublicationID, token}},
	} {
		if _, err = db.Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path, articleTestChannel)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	status := getArticle(t, s, "published")
	if status.Status != publication.ArticlePublished || status.MessageID != 42 || status.ArticleURL != "https://telegra.ph/Saved-12-09" {
		t.Fatal("legacy receipt changed", status)
	}
	d, err := s.Review(t.Context(), in.PublicationID)
	if err != nil || d.Request != in || d.State != "pending" || d.ImageFileID != "" {
		t.Fatal("legacy review changed", d, err)
	}
	edit, err := s.GetEdit(t.Context(), 123)
	if err != nil || edit.Field != "article" || edit.PromptID != 41 {
		t.Fatal("active edit lost", edit, err)
	}
	edit.Field = "image"
	if err = s.SaveEdit(t.Context(), 123, edit); err != nil {
		t.Fatal("image editing was not migrated", err)
	}
	// Legacy reviews without pages may still be edited and then prepared.
	in.ImageURL = "https://example.com/image.jpg"
	newToken := strings.Repeat("b", 32)
	if _, err = s.ReplaceReview(t.Context(), 123, edit, in, newToken); err != nil {
		t.Fatal(err)
	}
	page, err := s.ReserveReviewArticle(t.Context(), in.PublicationID, newToken, articleTestChannel, storeReviewHash(in.ArticleInput), 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	claimTestArticle(t, s, page)
	if err = s.FinishArticleStage(t.Context(), in.PublicationID, publication.PageStage, articlePageConfirmed()); err != nil {
		t.Fatal(err)
	}
	if err = s.DeliverReview(t.Context(), in.PublicationID, newToken, 44, false); err != nil {
		t.Fatal(err)
	}
	edit = approval.Edit{PublicationID: in.PublicationID, Token: newToken, Field: "article", PromptID: 45}
	if err = s.SaveEdit(t.Context(), 123, edit); err != nil {
		t.Fatal(err)
	}
	in.ArticleText += " Updated"
	if _, err = s.ReplaceReview(t.Context(), 123, edit, in, strings.Repeat("c", 32)); err != nil {
		t.Fatal("migrated page cannot be updated at the same URL", err)
	}
	if page = getArticle(t, s, in.PublicationID); page.Stage != publication.PageStage || page.ArticleURL == "" {
		t.Fatal(page)
	}
}
