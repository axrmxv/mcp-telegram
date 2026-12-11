package publication

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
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
	ImageURL     string `json:"image_url,omitempty" jsonschema:"Optional public HTTPS photo URL. With a photo the post including the automatic link label must fit 1024 characters."`
	ImageBase64  string `json:"image_base64,omitempty" jsonschema:"Optional JPEG or PNG attachment encoded as plain base64, at most 128 KiB decoded. Mutually exclusive with image_url. The total MCP request must fit 256 KiB."`
	ImageFileID  string `json:"image_file_id,omitempty" jsonschema:"Optional existing Telegram photo file_id belonging to this bot. Use only one of image_url, image_base64 and image_file_id."`
}

type ArticlePreview struct {
	Title         string   `json:"title"`
	Paragraphs    []string `json:"paragraphs"`
	Announcement  string   `json:"announcement"`
	ImageURL      string   `json:"image_url,omitempty"`
	ImageAttached bool     `json:"image_attached,omitempty"`
	ImageBase64   string   `json:"-"`
	ImageFileID   string   `json:"-"`
}

func (in ArticleInput) HasImage() bool {
	return in.ImageURL != "" || in.ImageBase64 != "" || in.ImageFileID != ""
}

// PhotoSource is internal adapter data, never a filesystem path or a public URL
// for uploaded bytes. Telegram receives these bytes directly as multipart data.
func (p ArticlePreview) PhotoSource() string {
	if p.ImageFileID != "" {
		return p.ImageFileID
	}
	if p.ImageBase64 != "" {
		return "upload:" + p.ImageBase64
	}
	return p.ImageURL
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
	if input.HasImage() {
		if (input.ImageURL != "" && input.ImageBase64 != "") || (input.ImageFileID != "" && (input.ImageURL != "" || input.ImageBase64 != "")) {
			return ArticlePreview{}, Code("conflicting_image_sources")
		}
		if input.ImageFileID != "" && !ValidImageFileID(input.ImageFileID) {
			return ArticlePreview{}, Code("invalid_image_file_id")
		}
		if input.ImageURL != "" && !ValidImageURL(input.ImageURL) {
			return ArticlePreview{}, Code("invalid_image_url")
		}
		if input.ImageBase64 != "" {
			if _, _, err := DecodeInlineImage(input.ImageBase64); err != nil {
				return ArticlePreview{}, err
			}
		}
		if utf8.RuneCountInString(announcement) > 1024 {
			return ArticlePreview{}, Code("photo_caption_too_long")
		}
	}

	preview := ArticlePreview{
		Title:         input.Title,
		Paragraphs:    articleParagraphs(input.ArticleText),
		Announcement:  announcement,
		ImageURL:      input.ImageURL,
		ImageBase64:   input.ImageBase64,
		ImageFileID:   input.ImageFileID,
		ImageAttached: input.ImageBase64 != "" || input.ImageFileID != "",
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

// A file ID must remain an opaque Telegram reference, never a URL, multipart
// attachment directive or the adapter's upload: prefix.
func ValidImageFileID(id string) bool {
	if id == "" || len(id) > 2048 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '=') {
			return false
		}
	}
	return true
}

// Images are fetched by Telegram, never by this server. Local paths and
// credentials in URLs are not accepted as image inputs.
func ValidImageURL(raw string) bool {
	if len(raw) > 2048 || !utf8.ValidString(raw) || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.Contains(raw, "#")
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
