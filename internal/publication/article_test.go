package publication

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func exampleArticle() ArticleInput {
	return ArticleInput{
		Announcement: "Сравниваем модели 🤖",
	}
}

func TestPreviewPostRendersPlainText(t *testing.T) {
	input := exampleArticle()
	input.Announcement = "  LLM 🤖\r\nИтоги\rhttps://example.com/ "
	preview, err := PreviewArticle(input)
	if err != nil || preview.Announcement != "  LLM 🤖\nИтоги\nhttps://example.com/ " {
		t.Fatal(preview, err)
	}
}

func TestPreviewArticleRejectsEmptyAndInvalidUTF8(t *testing.T) {
	for name, invalid := range map[string]string{"empty": "", "whitespace": " \u00a0\r\n\t", "invalid_utf8": "\xff"} {
		t.Run(name, func(t *testing.T) {
			input := exampleArticle()
			input.Announcement = invalid
			_, err := PreviewArticle(input)
			checkCode(t, err, "invalid_announcement")
		})
	}
}

func TestPreviewArticleVisibleCharacterLimits(t *testing.T) {
	input := exampleArticle()
	input.Announcement = strings.Repeat("🤖", 4096)
	preview, err := PreviewArticle(input)
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(preview.Announcement) != 4096 {
		t.Fatal("expected the full post to fit exactly")
	}
	input.Announcement += "Я"
	_, err = PreviewArticle(input)
	checkCode(t, err, "announcement_too_long")
}
