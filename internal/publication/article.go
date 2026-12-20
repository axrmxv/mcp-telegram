package publication

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxAnnouncementRunes = 4096

type ArticleInput struct {
	Content
	TargetChatID    string `json:"target_chat_id,omitempty" jsonschema:"Canonical id from list_telegram_targets. Omit only for the configured default."`
	MessageThreadID int64  `json:"message_thread_id,omitempty" jsonschema:"Optional allowed topic in the selected supergroup."`

	Announcement string `json:"announcement"`
	ImageURL     string `json:"image_url,omitempty" jsonschema:"Optional public HTTPS photo URL. With a photo the post must fit 1024 characters."`
	ImageBase64  string `json:"image_base64,omitempty" jsonschema:"Optional JPEG or PNG attachment encoded as plain base64, at most 128 KiB decoded. Mutually exclusive with image_url. The default total MCP request limit is 256 KiB."`
	ImageFileID  string `json:"image_file_id,omitempty" jsonschema:"Optional existing Telegram photo file_id belonging to this bot. Use only one of image_url, image_base64 and image_file_id."`
}

type ArticlePreview struct {
	Content
	Files         []MediaItem `json:"-"`
	Announcement  string      `json:"announcement"`
	ImageURL      string      `json:"image_url,omitempty"`
	ImageAttached bool        `json:"image_attached,omitempty"`
	ImageBase64   string      `json:"-"`
	ImageFileID   string      `json:"-"`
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

// PreviewArticle renders the text locally, exactly as it will appear in Telegram.
func PreviewArticle(input ArticleInput) (ArticlePreview, error) {
	if err := input.validateContent(); err != nil {
		return ArticlePreview{}, err
	}
	if !utf8.ValidString(input.Announcement) || !input.Special() && len(input.Media) == 0 && strings.TrimSpace(input.Announcement) == "" {
		return ArticlePreview{}, Code("invalid_announcement")
	}
	normalized := normalizeNewlines(input.Announcement)
	if len(input.Entities) > 0 && normalized != input.Announcement {
		return ArticlePreview{}, badFormat
	}
	announcement, entities, err := FormatText(normalized, input.ParseMode, input.Entities)
	if err != nil {
		return ArticlePreview{}, err
	}
	if len(input.Media) > 0 && utf8.RuneCountInString(announcement) > 1024 {
		return ArticlePreview{}, Code("media_caption_too_long")
	}
	if input.Announcement != "" && strings.TrimSpace(announcement) == "" {
		return ArticlePreview{}, Code("invalid_announcement")
	}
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

	content := input.Content
	content.Entities = entities
	content.Media = nil
	for _, m := range input.Media {
		content.Media = append(content.Media, MediaItem{Type: m.Type, Filename: m.Filename})
	}
	preview := ArticlePreview{
		Content: content, Files: input.Media,
		Announcement:  announcement,
		ImageURL:      input.ImageURL,
		ImageBase64:   input.ImageBase64,
		ImageFileID:   input.ImageFileID,
		ImageAttached: input.ImageBase64 != "" || input.ImageFileID != "",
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
