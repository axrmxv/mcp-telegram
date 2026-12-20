// Package operations manages changes to messages with confirmed journal receipts.
package operations

import (
	"context"
	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type Filter struct {
	Target string `json:"target_chat_id,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Status string `json:"status,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}
type Receipt struct {
	ID       string            `json:"publication_id"`
	Kind     string            `json:"kind"`
	Status   string            `json:"status"`
	Created  string            `json:"created_at"`
	Route    publication.Route `json:"route"`
	Messages []int64           `json:"message_ids"`
}
type History struct {
	Items      []Receipt `json:"publications"`
	NextOffset int       `json:"next_offset,omitempty"`
}
type Request struct {
	ID            string  `json:"operation_id"`
	PublicationID string  `json:"publication_id"`
	IDs           []int64 `json:"message_ids"`
	Action        string  `json:"action" jsonschema:"edit_text, edit_caption, edit_media, copy, forward, pin, unpin, react, delete"`
	Text          string  `json:"text,omitempty"`
	MediaType     string  `json:"media_type,omitempty"`
	FileID        string  `json:"file_id,omitempty"`
	Target        string  `json:"target_chat_id,omitempty"`
	Thread        int64   `json:"message_thread_id,omitempty"`
	Emoji         string  `json:"emoji,omitempty"`
	ConfirmDelete []int64 `json:"confirm_delete_ids,omitempty"`
}
type Result struct {
	ID     int64  `json:"message_id"`
	State  string `json:"status"`
	Output int64  `json:"result_message_id,omitempty"`
	Error  string `json:"error,omitempty"`
}
type Status struct {
	ID            string             `json:"operation_id"`
	PublicationID string             `json:"publication_id"`
	Action        string             `json:"action"`
	State         string             `json:"status"`
	Source        publication.Route  `json:"source"`
	Destination   *publication.Route `json:"destination,omitempty"`
	Decision      string             `json:"decision,omitempty"`
	Results       []Result           `json:"results"`
	Error         string             `json:"error,omitempty"`
}
type Record struct {
	Status
	Request               Request
	Hash, Token, Snapshot string
	Editor, Control       int64
	Revision              int
}
type Journal interface {
	History(context.Context, Filter, string, *publication.Targets) (History, error)
	Operation(context.Context, string, bool) (Record, error)
	SaveOperation(context.Context, *Record) error
}
type Messenger interface {
	Apply(context.Context, Request, int64, publication.Route, *publication.Route) Result
}
type Observer interface {
	Get(context.Context, reader.GetInput) (reader.Message, error)
}
type Service struct {
	Journal Journal
	Targets *publication.Targets
	Actions map[string]bool
	Client  Messenger
	Bot     approval.Bot
	Editor  int64
	Reader  Observer
}

const invalid = publication.Code("invalid_operation")
const denied = publication.Code("operation_not_allowed")
const missing = publication.Code("operation_not_found")

func (f *Filter) Bounds() (int64, int64, error) {
	if f.Limit == 0 {
		f.Limit = 30
	}
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || f.Offset > 1000000 {
		return 0, 0, invalid
	}
	from, to := int64(0), int64(253402300800)
	for input, key := range map[*int64]string{&from: f.From, &to: f.To} {
		if key != "" {
			v, e := time.Parse(time.RFC3339, key)
			if e != nil || v.Nanosecond() != 0 {
				return 0, 0, invalid
			}
			*input = v.Unix()
		}
	}
	if from >= to {
		return 0, 0, invalid
	}
	return from, to, nil
}
func (s *Service) List(ctx context.Context, f Filter) (History, error) {
	if f.Target != "" {
		if _, e := s.Targets.Resolve(f.Target, 0); e != nil {
			return History{}, e
		}
	}
	return s.Journal.History(ctx, f, "", s.Targets)
}
func (s *Service) receipt(ctx context.Context, id string) (Receipt, error) {
	if !publication.ValidID(id) {
		return Receipt{}, invalid
	}
	h, e := s.Journal.History(ctx, Filter{}, id, s.Targets)
	if e != nil {
		return Receipt{}, e
	}
	if len(h.Items) != 1 || len(h.Items[0].Messages) == 0 {
		return Receipt{}, denied
	}
	return h.Items[0], nil
}
func (r Request) IsEdit() bool                { return strings.HasPrefix(r.Action, "edit_") }
func (r Request) transfer() bool              { return r.Action == "copy" || r.Action == "forward" }
func (s *Service) Enabled(action string) bool { return s.Actions[action] }
func (r Request) validate(s *Service) error {
	action := r.Action
	if r.IsEdit() {
		action = "edit"
	}
	if !s.Actions[action] {
		return denied
	}
	if !publication.ValidID(r.ID) || !publication.ValidID(r.PublicationID) || len(r.IDs) == 0 || len(r.IDs) > 20 || (len(r.IDs) > 1 && r.Action != "delete") {
		return invalid
	}
	for i, id := range r.IDs {
		if id <= 0 || slices.Contains(r.IDs[:i], id) {
			return invalid
		}
	}
	if !r.transfer() && (r.Target != "" || r.Thread != 0) || r.Action != "delete" && len(r.ConfirmDelete) > 0 || r.Action != "react" && r.Emoji != "" || r.Action != "edit_media" && (r.FileID != "" || r.MediaType != "") || !r.IsEdit() && r.Text != "" {
		return invalid
	}
	switch r.Action {
	case "edit_text":
		if strings.TrimSpace(r.Text) == "" || utf8.RuneCountInString(r.Text) > 4096 {
			return invalid
		}
	case "edit_media", "edit_caption":
		if utf8.RuneCountInString(r.Text) > 1024 {
			return invalid
		}
		if r.Action == "edit_media" && (!publication.ValidImageFileID(r.FileID) || !slices.Contains([]string{"photo", "video", "document", "audio", "animation"}, r.MediaType)) {
			return invalid
		}
	case "pin", "unpin":
	case "copy", "forward":
		if r.Target == "" {
			return invalid
		}
	case "react":
		if utf8.RuneCountInString(r.Emoji) > 16 || strings.ContainsAny(r.Emoji, "\n\r\x00") {
			return invalid
		}
	case "delete":
		if !slices.Equal(r.IDs, r.ConfirmDelete) {
			return publication.Code("confirm_exact_message_ids")
		}
	default:
		return invalid
	}
	return nil
}
