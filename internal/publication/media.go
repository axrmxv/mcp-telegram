package publication

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type MediaItem struct {
	Type        string `json:"type" jsonschema:"photo, video, document, animation, audio, voice, video_note or sticker"`
	URL         string `json:"url,omitempty" jsonschema:"Public HTTPS URL fetched by Telegram. Choose exactly one source."`
	FileID      string `json:"file_id,omitempty" jsonschema:"File of the specified type known to this bot"`
	Base64      string `json:"base64,omitempty" jsonschema:"Plain base64 for small files only"`
	LocalPath   string `json:"local_path,omitempty" jsonschema:"Relative path under the configured media root. Requires sha256."`
	ResourceURI string `json:"resource_uri,omitempty" jsonschema:"Reader attachment URI without offset. Requires sha256."`
	SHA256      string `json:"sha256,omitempty" jsonschema:"Lowercase hexadecimal SHA-256 of local or Reader file"`
	Filename    string `json:"filename,omitempty" jsonschema:"Optional filename for uploads"`
}

type ReplyParameters struct {
	MessageID int64  `json:"message_id"`
	Quote     string `json:"quote,omitempty" jsonschema:"Exact excerpt of the message being replied to"`
}

type Poll struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Multiple bool     `json:"allows_multiple_answers,omitempty"`
}

type Location struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type Venue struct {
	Location
	Title   string `json:"title"`
	Address string `json:"address"`
}

type Contact struct {
	Phone     string `json:"phone_number"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
}

// Content extends the v2 request. Omission of every new field preserves old hashes.
type Content struct {
	ParseMode   string           `json:"parse_mode,omitempty" jsonschema:"HTML or MarkdownV2. Mutually exclusive with entities."`
	Entities    []Entity         `json:"entities,omitempty"`
	LinkPreview bool             `json:"link_preview,omitempty" jsonschema:"Enable Telegram link preview for text posts"`
	Media       []MediaItem      `json:"media,omitempty" jsonschema:"One attachment or 2–10 compatible album items. Cannot be combined with image_*."`
	Poll        *Poll            `json:"poll,omitempty"`
	Location    *Location        `json:"location,omitempty"`
	Venue       *Venue           `json:"venue,omitempty"`
	Contact     *Contact         `json:"contact,omitempty"`
	Reply       *ReplyParameters `json:"reply_parameters,omitempty"`
	Silent      bool             `json:"disable_notification,omitempty"`
	Protected   bool             `json:"protect_content,omitempty"`
}

func (in ArticleInput) HasReaderMedia() bool {
	for _, m := range in.Media {
		if m.ResourceURI != "" {
			return true
		}
	}
	return false
}

func (c Content) Special() bool {
	return c.Poll != nil || c.Location != nil || c.Venue != nil || c.Contact != nil
}

func (c Content) Extended() bool {
	return c.ParseMode != "" || len(c.Entities) > 0 || c.LinkPreview || len(c.Media) > 0 || c.Special() || c.Reply != nil || c.Silent || c.Protected
}

func (c Content) EditableText() bool {
	return !c.Special() && (len(c.Media) == 0 || c.Media[0].Type != "sticker" && c.Media[0].Type != "video_note")
}

func validField(s string, n int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= n
}

func (l Location) valid() bool {
	return l.Latitude >= -90 && l.Latitude <= 90 && l.Longitude >= -180 && l.Longitude <= 180
}

func (in ArticleInput) validateContent() error {
	if in.Reply != nil && (in.Reply.MessageID <= 0 || utf8.RuneCountInString(in.Reply.Quote) > 1024) {
		return Code("invalid_reply_parameters")
	}
	if in.LinkPreview && (in.HasImage() || len(in.Media) > 0 || in.Special()) {
		return Code("invalid_link_preview")
	}
	if in.Special() {
		count := 0
		if p := in.Poll; p != nil {
			count++
			if !validField(p.Question, 300) || len(p.Options) < 2 || len(p.Options) > 12 {
				return Code("invalid_poll")
			}
			for _, opt := range p.Options {
				if !validField(opt, 100) {
					return Code("invalid_poll")
				}
			}
		}
		if l := in.Location; l != nil {
			count++
			if !l.valid() {
				return Code("invalid_location")
			}
		}
		if v := in.Venue; v != nil {
			count++
			if !v.valid() || !validField(v.Title, 256) || !validField(v.Address, 512) {
				return Code("invalid_venue")
			}
		}
		if c := in.Contact; c != nil {
			count++
			if !validField(c.Phone, 64) || !validField(c.FirstName, 128) || utf8.RuneCountInString(c.LastName) > 128 {
				return Code("invalid_contact")
			}
		}
		if count != 1 || in.HasImage() || len(in.Media) > 0 {
			return Code("conflicting_content")
		}
	}
	if !in.EditableText() && (in.Announcement != "" || in.ParseMode != "" || len(in.Entities) > 0) {
		return Code("caption_not_supported")
	}
	if len(in.Media) == 0 {
		return nil
	}
	if in.HasImage() || len(in.Media) > 10 {
		return Code("invalid_media_group")
	}
	for _, m := range in.Media {
		if len(in.Media) > 1 {
			first := in.Media[0].Type
			switch m.Type {
			case "photo", "video":
				if first != "photo" && first != "video" {
					return Code("invalid_media_group")
				}
			case "audio", "document":
				if first != m.Type {
					return Code("invalid_media_group")
				}
			default:
				return Code("invalid_media_group")
			}
		}
		if err := m.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (m MediaItem) validate() error {
	switch m.Type {
	case "photo", "video", "document", "animation", "audio", "voice", "video_note", "sticker":
	default:
		return Code("invalid_media_type")
	}
	n := 0
	for _, s := range []string{m.URL, m.FileID, m.Base64, m.ResourceURI, m.LocalPath} {
		if s != "" {
			n++
		}
	}
	if n != 1 {
		return Code("invalid_media_source")
	}
	if m.FileID != "" && !ValidImageFileID(m.FileID) {
		return Code("invalid_media_file_id")
	}
	if m.URL != "" && (!ValidImageURL(m.URL) || m.Type == "video_note") {
		return Code("invalid_media_url")
	}
	if m.Filename != "" && (m.URL != "" || m.FileID != "" || !filepath.IsLocal(m.Filename) || len(m.Filename) > 200 || strings.ContainsAny(m.Filename, "/\\:\"\r\n\x00")) {
		return Code("invalid_media_filename")
	}
	if m.LocalPath != "" && (!filepath.IsLocal(m.LocalPath) || strings.ContainsAny(m.LocalPath, ":\x00")) {
		return Code("invalid_media_path")
	}
	if m.ResourceURI != "" && (!strings.HasPrefix(m.ResourceURI, "telegram-media://attachment/") || strings.ContainsAny(m.ResourceURI, "?#")) {
		return Code("invalid_media_resource")
	}
	if m.ResourceURI != "" || m.LocalPath != "" {
		if _, err := hex.DecodeString(m.SHA256); err != nil || len(m.SHA256) != 64 || strings.ToLower(m.SHA256) != m.SHA256 {
			return Code("invalid_media_sha256")
		}
	} else if m.SHA256 != "" {
		return Code("invalid_media_sha256")
	}
	if m.Base64 != "" {
		b, err := base64.StdEncoding.Strict().DecodeString(m.Base64)
		if err != nil || len(b) == 0 {
			return Code("invalid_media_base64")
		}
		if m.Type == "photo" {
			if _, err := CheckPhoto(bytes.NewReader(b)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReviewFileIDs decodes the order-preserving pin set kept with a draft.
// Legacy photos keep their single opaque identifier.
func ReviewFileIDs(saved string, n int) ([]string, error) {
	var ids []string
	if n == 0 {
		if ValidImageFileID(saved) {
			return []string{saved}, nil
		}
	} else if json.Unmarshal([]byte(saved), &ids) == nil && len(ids) == n {
		for _, id := range ids {
			if !ValidImageFileID(id) {
				return nil, Code("invalid_review_media")
			}
		}
		return ids, nil
	}
	return nil, Code("invalid_review_media")
}
