// Package reader defines the Telegram source, history and attachment contracts.
package reader

import (
	"math"
	"regexp"
	"time"

	"mcp-telegram/internal/publication"
)

type Source struct {
	Archived bool     `json:"archived,omitempty"`
	Pinned   bool     `json:"pinned,omitempty"`
	Forum    bool     `json:"forum,omitempty"`
	Unread   int      `json:"unread_count,omitempty"`
	Folders  []Folder `json:"folders,omitempty"`
	ID       string   `json:"source_id"`
	Title    string   `json:"title"`
	Kind     string   `json:"kind"`
	Username string   `json:"username,omitempty"`
}

type ListInput struct {
	IncludeFolders bool   `json:"include_folders,omitempty"`
	Query          string `json:"query,omitempty" jsonschema:"Optional substring of title or username"`
}

type Sources struct {
	Sources []Source `json:"sources"`
}

type HistoryInput struct {
	SourceID           string `json:"source_id" jsonschema:"Exact source_id from list_telegram_sources"`
	From               string `json:"from,omitempty" jsonschema:"Inclusive start in RFC3339 with time zone"`
	To                 string `json:"to,omitempty" jsonschema:"Exclusive end in RFC3339 with time zone"`
	MessageIDs         []int  `json:"message_ids,omitempty"`
	AfterID            *int   `json:"after_id,omitempty"`
	Cursor             string `json:"cursor,omitempty"`
	TopicID            int    `json:"topic_id,omitempty"`
	Detail             string `json:"detail,omitempty"`
	Query              string `json:"-"`
	ThreadID           int    `json:"-"`
	UpperID            int    `json:"-"`
	ResumeID           int    `json:"-"`
	Limit              int    `json:"limit,omitempty" jsonschema:"Telegram records per page (1-100; default 30)"`
	BeforeID           int    `json:"before_id,omitempty" jsonschema:"Pass next_before_id for the next older page"`
	IncludeAuthorPhone bool   `json:"include_author_phone,omitempty" jsonschema:"Request author_phone only when explicitly asked for phone numbers. Defaults to false. Only numbers visible to the configured Telegram account can be returned."`
}

type Message struct {
	AccountID      string      `json:"-"`
	EditedAt       string      `json:"edited_at,omitempty"`
	ReplyTo        int         `json:"reply_to,omitempty"`
	TopicID        int         `json:"topic_id,omitempty"`
	Quote          string      `json:"quote,omitempty"`
	Forwarded      bool        `json:"forwarded,omitempty"`
	ForwardDate    string      `json:"forward_date,omitempty"`
	Views          *int        `json:"views,omitempty"`
	Forwards       *int        `json:"forwards,omitempty"`
	Comments       *int        `json:"comments,omitempty"`
	Reactions      []Reaction  `json:"reactions,omitempty"`
	Pinned         bool        `json:"pinned,omitempty"`
	PostAuthor     string      `json:"post_author,omitempty"`
	ViaBotID       string      `json:"via_bot_id,omitempty"`
	Entities       []Entity    `json:"entities,omitempty"`
	Media          *Media      `json:"media,omitempty"`
	Service        string      `json:"service,omitempty"`
	ID             int         `json:"message_id"`
	AuthorID       string      `json:"author_id,omitempty"`
	AuthorName     string      `json:"author_name,omitempty"`
	AuthorUsername string      `json:"author_username,omitempty"`
	AuthorPhone    string      `json:"author_phone,omitempty"`
	Date           string      `json:"date"`
	Text           string      `json:"text"`
	URL            string      `json:"url,omitempty"`
	AlbumID        string      `json:"album_id,omitempty"`
	Attachment     *Attachment `json:"attachment,omitempty"`
}

type Page struct {
	NextGlobalSource string             `json:"next_global_source,omitempty"`
	AccountID        string             `json:"-"`
	UpperID          int                `json:"-"`
	LastID           int                `json:"-"`
	NextCursor       string             `json:"next_cursor,omitempty"`
	CompletedAfterID *int               `json:"completed_after_id,omitempty"`
	Users            map[string]Profile `json:"users,omitempty"`
	Chats            map[string]Profile `json:"chats,omitempty"`
	RemainingIDs     []int              `json:"remaining_ids,omitempty"`
	Source           Source             `json:"source"`
	Messages         []Message          `json:"messages"`
	NextBeforeID     int                `json:"next_before_id,omitempty"`
}

// Period validates the history request and supplies the default page size.
func (in *HistoryInput) Period() (start, end int64, err error) {
	from, e1 := time.Parse(time.RFC3339, in.From)
	to, e2 := time.Parse(time.RFC3339, in.To)
	if e1 != nil || e2 != nil || !from.Before(to) || from.Unix() < 0 || to.Unix() > math.MaxInt32 || from.Nanosecond() != 0 || to.Nanosecond() != 0 {
		return 0, 0, publication.Code("invalid_telegram_period")
	}
	if in.Limit == 0 {
		in.Limit = 30
	}
	if in.Limit < 1 || in.Limit > 100 || in.BeforeID < 0 || in.BeforeID > math.MaxInt32 {
		return 0, 0, publication.Code("invalid_telegram_page")
	}
	return from.Unix(), to.Unix(), nil
}

const ChunkSize = 1 << 20

var attachmentID = regexp.MustCompile(`^(photo|document):-?[1-9][0-9]{0,18}$`)

type Attachment struct {
	Subtype  string  `json:"subtype,omitempty"`
	Duration float64 `json:"duration,omitempty"`
	Width    int     `json:"width,omitempty"`
	Height   int     `json:"height,omitempty"`
	URI      string  `json:"uri,omitempty"`
	ID       string  `json:"attachment_id"`
	Kind     string  `json:"kind"`
	Name     string  `json:"name,omitempty"`
	MIME     string  `json:"mime_type"`
	Size     int64   `json:"size_bytes"`
}

type FileInput struct {
	SourceID     string `json:"source_id"`
	MessageID    int    `json:"message_id"`
	AttachmentID string `json:"attachment_id" jsonschema:"Exact attachment_id from the message"`
	Offset       int64  `json:"offset,omitempty" jsonschema:"Start at zero then use next_offset from the preceding response"`
}

type Chunk struct {
	AccountID  string     `json:"-"`
	Attachment Attachment `json:"attachment"`
	Offset     int64      `json:"offset"`
	NextOffset int64      `json:"next_offset,omitempty"`
	Data       []byte     `json:"-"`
}

func (in FileInput) Validate() error {
	if in.MessageID <= 0 || in.MessageID >= math.MaxInt32 || !attachmentID.MatchString(in.AttachmentID) || in.Offset < 0 || in.Offset%ChunkSize != 0 {
		return publication.Code("invalid_telegram_file_request")
	}
	return nil
}
