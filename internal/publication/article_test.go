package publication

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func exampleArticle() ArticleInput {
	return ArticleInput{
		Title:        "Как выбрать LLM для AI-агента",
		ArticleText:  "Измеряем точность вызова инструментов.",
		Announcement: "Сравниваем модели 🤖",
	}
}

func TestPreviewArticleRendersTextAndTelegraphNodes(t *testing.T) {
	input := exampleArticle()
	input.ArticleText = "\r\nLLM & MCP\rв агенте 🤖\r\n \t\n\nТекст <b>без разметки</b>.\r\n"
	input.Announcement = "LLM 🤖\r\nИтоги"
	preview, err := PreviewArticle(input)
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs := []string{"LLM & MCP\nв агенте 🤖", "Текст <b>без разметки</b>."}
	if preview.Title != input.Title || !slices.Equal(preview.Paragraphs, wantParagraphs) || preview.Announcement != "LLM 🤖\nИтоги\n\nЧитать статью" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	content, err := preview.TelegraphContent()
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"tag":"p","children":["LLM \u0026 MCP",{"tag":"br"},"в агенте 🤖"]},{"tag":"p","children":["Текст \u003cb\u003eбез разметки\u003c/b\u003e."]}]`
	if string(content) != want {
		t.Fatalf("content = %s, want %s", content, want)
	}
}

func TestPreviewArticleRejectsEmptyAndInvalidUTF8(t *testing.T) {
	for name, invalid := range map[string]string{"empty": "", "whitespace": " \u00a0\r\n\t", "invalid_utf8": "\xff"} {
		t.Run(name, func(t *testing.T) {
			input := exampleArticle()
			input.Title = invalid
			_, err := PreviewArticle(input)
			checkCode(t, err, "invalid_article_title")

			input = exampleArticle()
			input.ArticleText = invalid
			_, err = PreviewArticle(input)
			checkCode(t, err, "invalid_article_text")

			input = exampleArticle()
			input.Announcement = invalid
			_, err = PreviewArticle(input)
			checkCode(t, err, "invalid_announcement")
		})
	}
}

func TestPreviewArticleVisibleCharacterLimits(t *testing.T) {
	input := exampleArticle()
	input.Title = strings.Repeat("🤖", 256)
	input.Announcement = strings.Repeat("🤖", 4096-utf8.RuneCountInString("\n\nЧитать статью"))
	preview, err := PreviewArticle(input)
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(preview.Announcement) != 4096 {
		t.Fatal("expected the link label to fit exactly")
	}
	input.Title += "Я"
	_, err = PreviewArticle(input)
	checkCode(t, err, "invalid_article_title")

	input.Title = exampleArticle().Title
	input.Announcement += "Я"
	_, err = PreviewArticle(input)
	checkCode(t, err, "announcement_too_long")
}

func TestPreviewArticleSerializedContentLimit(t *testing.T) {
	// The first character occupies six bytes after JSON escaping, the second two.
	text := "&Я"
	overhead := len(`[{"tag":"p","children":["\u0026Я"]}]`)
	input := exampleArticle()
	input.ArticleText = text + strings.Repeat("a", 64*1024-overhead)
	preview, err := PreviewArticle(input)
	if err != nil {
		t.Fatal(err)
	}
	content, err := preview.TelegraphContent()
	if err != nil || len(content) != 64*1024 {
		t.Fatalf("content length = %d, error = %v", len(content), err)
	}
	input.ArticleText += "a"
	_, err = PreviewArticle(input)
	checkCode(t, err, "article_content_too_large")

	input.ArticleText = strings.Repeat("a\n\n", 3000)
	_, err = PreviewArticle(input)
	checkCode(t, err, "article_content_too_large")
}
