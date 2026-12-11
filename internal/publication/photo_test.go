package publication

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPhotoCaptionLimitsAndOptionalIdentity(t *testing.T) {
	in := ArticleInput{Title: "Title", ArticleText: "Article", Announcement: "Post"}
	raw, err := json.Marshal(in)
	if err != nil || string(raw) != `{"title":"Title","article_text":"Article","announcement":"Post"}` {
		t.Fatal("empty image changed legacy identity", string(raw), err)
	}
	in.ImageURL = "https://example.com/image.jpg?a=1&b=2"
	in.Announcement = strings.Repeat("🤖", 1024-2-utf8.RuneCountInString(ArticleLinkLabel))
	preview, err := PreviewArticle(in)
	if err != nil || preview.ImageURL != in.ImageURL || utf8.RuneCountInString(preview.Announcement) != 1024 {
		t.Fatal(preview, err)
	}
	in.Announcement += "!"
	if _, err = PreviewArticle(in); SafeError(err) != "photo_caption_too_long" {
		t.Fatal("oversized caption accepted", err)
	}
	in.ImageURL = ""
	if _, err = PreviewArticle(in); err != nil {
		t.Fatal("text-only post inherited photo limit", err)
	}
	for _, bad := range []string{"file:///tmp/image.jpg", "http://example.com/image.jpg", "https://user:pass@example.com/a", "https://", "https://example.com/a#b", " https://example.com/a", "https://example.com/a\n", "attach://file"} {
		in.Announcement, in.ImageURL = "Post", bad
		if _, err = PreviewArticle(in); SafeError(err) != "invalid_image_url" {
			t.Fatalf("image %q: %v", bad, err)
		}
	}
}

func TestTelegramPhotoSourceValidationAndCaptionLimit(t *testing.T) {
	in := ArticleInput{Title: "Title", ArticleText: "Article", Announcement: "Post", ImageFileID: "AgAC-photo_123"}
	preview, err := PreviewArticle(in)
	if err != nil || !preview.ImageAttached || preview.PhotoSource() != in.ImageFileID {
		t.Fatal(preview, err)
	}
	raw, err := json.Marshal(preview)
	if err != nil || strings.Contains(string(raw), in.ImageFileID) || strings.Contains(string(raw), "image_file_id") {
		t.Fatal("preview exposed internal photo reference", string(raw), err)
	}
	in.ImageURL = "https://example.com/image.jpg"
	if _, err = PreviewArticle(in); SafeError(err) != "conflicting_image_sources" {
		t.Fatal("conflicting photo sources accepted", err)
	}
	in.ImageURL, in.ImageBase64 = "", "encoded"
	if _, err = PreviewArticle(in); SafeError(err) != "conflicting_image_sources" {
		t.Fatal("conflicting attachment accepted", err)
	}
	in.ImageBase64, in.Announcement = "", strings.Repeat("a", 1024)
	if _, err = PreviewArticle(in); SafeError(err) != "photo_caption_too_long" {
		t.Fatal("Telegram photo bypassed caption limit", err)
	}
	in.Announcement = "Post"
	for _, id := range []string{"https://example.com/image.jpg", "upload:bytes", "attach://file", "C:\\photo.jpg", "with space", "line\nbreak", strings.Repeat("a", 2049)} {
		in.ImageFileID = id
		if _, err = PreviewArticle(in); SafeError(err) != "invalid_image_file_id" {
			t.Fatalf("unsafe file reference %q accepted: %v", id, err)
		}
	}
}
