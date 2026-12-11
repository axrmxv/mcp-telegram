package publication

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"
)

func encodedPNG(t *testing.T, width, height int) string {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(data.Bytes())
}

func TestInlineImagePreviewDoesNotExposeBytes(t *testing.T) {
	in := ArticleInput{Title: "Title", ArticleText: "Article", Announcement: "Post", ImageBase64: encodedPNG(t, 2, 2)}
	preview, err := PreviewArticle(in)
	if err != nil || !preview.ImageAttached || preview.PhotoSource() != "upload:"+in.ImageBase64 {
		t.Fatal(preview.ImageAttached, err)
	}
	encoded, err := json.Marshal(preview)
	if err != nil || bytes.Contains(encoded, []byte(in.ImageBase64)) || bytes.Contains(encoded, []byte("image_base64")) {
		t.Fatal("preview echoed image data")
	}
	in.ImageURL = "https://example.com/image.jpg"
	if _, err = PreviewArticle(in); SafeError(err) != "conflicting_image_sources" {
		t.Fatal(err)
	}
	in.ImageURL = ""
	in.Announcement = strings.Repeat("a", 1024)
	if _, err = PreviewArticle(in); SafeError(err) != "photo_caption_too_long" {
		t.Fatal(err)
	}
}

func TestInlineImageValidation(t *testing.T) {
	for _, test := range []struct{ value, code string }{
		{"!", "invalid_image_base64"},
		{base64.StdEncoding.EncodeToString([]byte("not a photo")), "invalid_image_format"},
		{strings.Repeat("A", base64.StdEncoding.EncodedLen(MaxInlineImageBytes)+4), "image_too_large"},
		{encodedPNG(t, 10001, 1), "invalid_image_dimensions"},
		{encodedPNG(t, 21, 1), "invalid_image_dimensions"},
	} {
		_, _, err := DecodeInlineImage(test.value)
		if SafeError(err) != test.code {
			t.Fatalf("got %v, want %s", err, test.code)
		}
	}
}
