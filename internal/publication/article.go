package publication

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	maxArticleTitleRunes     = 256
	maxTelegraphContentBytes = 64 * 1024
	maxAnnouncementRunes     = 4096
	articleLinkLabel         = "Читать статью"
)

type ArticleInput struct {
	Title        string `json:"title"`
	ArticleText  string `json:"article_text"`
	Announcement string `json:"announcement"`
}

type ArticlePreview struct {
	Title        string   `json:"title"`
	Paragraphs   []string `json:"paragraphs"`
	Announcement string   `json:"announcement"`
}

// PreviewArticle renders the text locally, including the visible link label.
func PreviewArticle(input ArticleInput) (ArticlePreview, error) {
	if !utf8.ValidString(input.Title) || strings.TrimSpace(input.Title) == "" || utf8.RuneCountInString(input.Title) > maxArticleTitleRunes {
		return ArticlePreview{}, Code("invalid_article_title")
	}
	if !utf8.ValidString(input.ArticleText) || strings.TrimSpace(input.ArticleText) == "" {
		return ArticlePreview{}, Code("invalid_article_text")
	}
	if !utf8.ValidString(input.Announcement) || strings.TrimSpace(input.Announcement) == "" {
		return ArticlePreview{}, Code("invalid_announcement")
	}
	announcement := normalizeNewlines(input.Announcement) + "\n\n" + articleLinkLabel
	if utf8.RuneCountInString(announcement) > maxAnnouncementRunes {
		return ArticlePreview{}, Code("announcement_too_long")
	}

	preview := ArticlePreview{
		Title:        input.Title,
		Paragraphs:   articleParagraphs(input.ArticleText),
		Announcement: announcement,
	}
	content, err := preview.TelegraphContent()
	if err != nil {
		return ArticlePreview{}, err
	}
	if len(content) > maxTelegraphContentBytes {
		return ArticlePreview{}, Code("article_content_too_large")
	}
	return preview, nil
}

func normalizeNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// Blank lines separate paragraphs. Other lines retain their text and line breaks.
func articleParagraphs(text string) []string {
	var paragraphs, lines []string
	for line := range strings.SplitSeq(normalizeNewlines(text), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		} else if len(lines) != 0 {
			paragraphs = append(paragraphs, strings.Join(lines, "\n"))
			lines = lines[:0]
		}
	}
	if len(lines) != 0 {
		paragraphs = append(paragraphs, strings.Join(lines, "\n"))
	}
	return paragraphs
}

// TelegraphContent produces the exact JSON array used to measure the content byte limit.
func (p ArticlePreview) TelegraphContent() ([]byte, error) {
	type node struct {
		Tag      string `json:"tag"`
		Children []any  `json:"children,omitempty"`
	}
	nodes := make([]node, 0, len(p.Paragraphs))
	for _, paragraph := range p.Paragraphs {
		var children []any
		for line := range strings.SplitSeq(paragraph, "\n") {
			if len(children) > 0 {
				children = append(children, node{Tag: "br"})
			}
			children = append(children, line)
		}
		nodes = append(nodes, node{Tag: "p", Children: children})
	}
	return json.Marshal(nodes)
}
