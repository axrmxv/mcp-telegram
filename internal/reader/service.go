package reader

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
)

type Driver interface {
	List(context.Context, ListInput) (Sources, error)
	History(context.Context, HistoryInput) (Page, error)
	Download(context.Context, FileInput) (Chunk, error)
}

const (
	denied    = publication.Code("telegram_source_unavailable")
	invalid   = publication.Code("invalid_telegram_page")
	badCursor = publication.Code("invalid_telegram_cursor")
	oversized = publication.Code("telegram_message_too_large_retry_detail_minimal")
)

type RateLimit struct{ RetryAfter int }

func (*RateLimit) Error() string   { return "telegram_reader_rate_limited" }
func (r *RateLimit) Unwrap() error { return publication.Code(r.Error()) }

// Service contains immutable policy. Restricted instances share the driver's
// session and cursor key without sharing mutable permission flags.
type Service struct {
	driver Driver
	cfg    config.Reader
	media  bool
	key    [32]byte
}

func NewService(driver Driver, cfg config.Reader) *Service {
	if cfg.ResponseMaxBytes == 0 {
		cfg.ResponseMaxBytes = 36 << 10
	}
	if cfg.MaxFileBytes == 0 {
		cfg.MaxFileBytes = 50 << 20
	}
	s := &Service{driver: driver, cfg: cfg, media: true}
	rand.Read(s.key[:])
	return s
}
func (s *Service) Restricted(media, sensitive bool) *Service {
	v := *s
	v.media = v.media && media
	if !sensitive {
		v.cfg.AllowPhone = false
		v.cfg.AllowMembers = false
	}
	return &v
}
func (s *Service) MediaAllowed() bool { return s.media }
func (s *Service) allows(id string) bool {
	return id != "user:777000" && s.cfg.Sources.Allows(id) && (!strings.HasPrefix(id, "user:") || s.cfg.AllowDM && s.cfg.Sources[id])
}

func (s *Service) List(ctx context.Context, in ListInput) (Sources, error) {
	if len(in.Query) > 512 {
		return Sources{}, invalid
	}
	list, err := s.driver.List(ctx, in)
	if err != nil {
		return Sources{}, err
	}
	for _, src := range list.Sources {
		if !s.allows(src.ID) || src.Kind == "bot" && !s.cfg.AllowBots {
			return Sources{}, denied
		}
	}
	return list, nil
}

func (s *Service) Download(ctx context.Context, in FileInput) (Chunk, error) {
	if !s.media || !s.allows(in.SourceID) {
		return Chunk{}, denied
	}
	if err := in.Validate(); err != nil {
		return Chunk{}, err
	}
	if in.Offset >= s.cfg.MaxFileBytes {
		return Chunk{}, publication.Code("telegram_file_too_large")
	}
	chunk, err := s.driver.Download(ctx, in)
	if err != nil {
		return Chunk{}, err
	}
	if chunk.Attachment.Size > s.cfg.MaxFileBytes {
		return Chunk{}, publication.Code("telegram_file_too_large")
	}
	remaining := chunk.Attachment.Size - in.Offset
	next := int64(0)
	if remaining > ChunkSize {
		next = in.Offset + ChunkSize
	}
	if chunk.Offset != in.Offset || chunk.Attachment.ID != in.AttachmentID || remaining <= 0 || int64(len(chunk.Data)) != min(ChunkSize, remaining) || next != chunk.NextOffset {
		return Chunk{}, publication.Code("telegram_attachment_unavailable")
	}
	chunk.Attachment.URI = uri(in.SourceID, in.MessageID, in.AttachmentID)
	return chunk, nil
}

func uri(src string, id int, attachment string) string {
	return fmt.Sprintf("telegram-media://attachment/%s/%d/%s", src, id, attachment)
}

func validID(id int) bool { return id > 0 && id < math.MaxInt32 }

// Bounds are exclusive at the bottom, inclusive at the top. An empty
// filtered page may still advance LastID over skipped raw records.
type bounds struct{ Last, Upper int }

func (s *Service) sign(in HistoryInput, account string, b bounds) []byte {
	mac := hmac.New(sha256.New, s.key[:])
	in.Cursor = ""
	// The account is authenticated but never included in the public token.
	_ = json.NewEncoder(mac).Encode([]any{in, account, b})
	return mac.Sum(nil)
}

// Validate the MAC before a driver lookup. The private account binding
// is compared separately after the session has been revalidated.
type continuation struct {
	Bounds  bounds
	Binding []byte
}

func (s *Service) token(in HistoryInput, account string, b bounds) string {
	data, _ := json.Marshal(continuation{b, s.sign(in, account, b)})
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(data)
	mac.Write(s.sign(in, "", b))
	return base64.RawURLEncoding.EncodeToString(append(mac.Sum(nil), data...))
}

func (s *Service) decode(in HistoryInput) (continuation, error) {
	var c continuation
	if len(in.Cursor) > 512 {
		return c, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(in.Cursor)
	if err != nil || len(raw) <= 32 || json.Unmarshal(raw[32:], &c) != nil {
		return c, badCursor
	}
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(raw[32:])
	mac.Write(s.sign(in, "", c.Bounds))
	if !hmac.Equal(mac.Sum(nil), raw[:32]) {
		return c, badCursor
	}
	return c, nil
}

func (in *HistoryInput) Validate() error {
	if in.Limit == 0 {
		in.Limit = 30
	}
	if in.Detail == "" {
		in.Detail = "standard"
	}
	if in.Detail != "minimal" && in.Detail != "standard" && in.Detail != "full" || in.Limit < 1 || in.Limit > 100 || in.BeforeID < 0 || in.BeforeID > math.MaxInt32 || in.TopicID < 0 || in.TopicID >= math.MaxInt32 {
		return invalid
	}
	if in.AfterID != nil {
		if *in.AfterID < 0 || *in.AfterID >= math.MaxInt32 || in.BeforeID != 0 || in.From != "" || in.To != "" || in.MessageIDs != nil || in.Query != "" || in.ThreadID != 0 {
			return invalid
		}
		return nil
	}
	if in.Cursor != "" {
		return invalid
	}
	if in.MessageIDs != nil {
		if in.From != "" || in.To != "" || in.TopicID != 0 || in.BeforeID != 0 || len(in.MessageIDs) == 0 || len(in.MessageIDs) > 100 || in.Query != "" || in.ThreadID != 0 {
			return invalid
		}
		seen := map[int]bool{}
		for _, id := range in.MessageIDs {
			if !validID(id) || seen[id] {
				return invalid
			}
			seen[id] = true
		}
		return nil
	}
	if (in.Query != "" || in.ThreadID != 0) && in.From == "" && in.To == "" {
		return nil
	}
	_, _, err := in.Period()
	return err
}

func (s *Service) History(ctx context.Context, in HistoryInput) (Page, error) {
	if !s.allows(in.SourceID) {
		return Page{}, denied
	}
	if in.IncludeAuthorPhone && !s.cfg.AllowPhone {
		return Page{}, publication.Code("telegram_phone_not_allowed")
	}
	if err := in.Validate(); err != nil {
		return Page{}, err
	}
	var c continuation
	if in.AfterID != nil {
		in.ResumeID = *in.AfterID
		if in.Cursor != "" {
			var err error
			c, err = s.decode(in)
			if err != nil {
				return Page{}, err
			}
			in.UpperID, in.ResumeID = c.Bounds.Upper, c.Bounds.Last
		}
	}
	p, err := s.driver.History(ctx, in)
	if err != nil {
		return Page{}, err
	}
	if p.Source.ID != in.SourceID && (in.ThreadID == 0 || !s.allows(p.Source.ID)) {
		return Page{}, denied
	}
	if in.Cursor != "" && !hmac.Equal(c.Binding, s.sign(in, p.AccountID, c.Bounds)) {
		return Page{}, badCursor
	}
	if in.AfterID != nil && (p.AccountID == "" || p.UpperID < in.ResumeID || p.UpperID >= math.MaxInt32 || p.LastID < in.ResumeID || p.LastID > p.UpperID || in.Cursor != "" && p.UpperID != in.UpperID || p.LastID == in.ResumeID && p.LastID != p.UpperID) {
		return Page{}, badCursor
	}
	prev := in.ResumeID
	for i := range p.Messages {
		m := &p.Messages[i]
		if !validID(m.ID) || m.AuthorID == "user:777000" || m.Service != "" && !s.cfg.AllowServiceMessages {
			return Page{}, denied
		}
		if in.MessageIDs != nil && !slices.Contains(in.MessageIDs, m.ID) {
			return Page{}, denied
		}
		if in.AfterID != nil && (m.ID <= prev || m.ID > p.LastID) {
			return Page{}, badCursor
		}
		prev = m.ID
		m.AccountID = p.AccountID
		if !in.IncludeAuthorPhone {
			m.AuthorPhone = ""
			if m.Media != nil {
				m.Media.Phone = ""
			}
		}
		if m.Attachment != nil {
			m.Attachment.URI = uri(p.Source.ID, m.ID, m.Attachment.ID)
		}
		if in.Detail == "minimal" {
			*m = Message{ID: m.ID, AccountID: p.AccountID, Date: m.Date, Text: m.Text}
		}
	}
	return s.fit(in, p)
}

func addProfile(p *Page, m Message) {
	if m.AuthorID == "" {
		return
	}
	target := &p.Chats
	if strings.HasPrefix(m.AuthorID, "user:") {
		target = &p.Users
	}
	if *target == nil {
		*target = map[string]Profile{}
	}
	(*target)[m.AuthorID] = Profile{Name: m.AuthorName, Username: m.AuthorUsername, Phone: m.AuthorPhone}
}

// Marshal candidate prefixes, including the actual continuation and dictionaries.
// No skipped, protected or truncated record can leave its author in the output.
func (s *Service) fit(in HistoryInput, raw Page) (Page, error) {
	candidate := func(n int) Page {
		p := Page{Source: raw.Source, AccountID: raw.AccountID, Messages: raw.Messages[:n], NextBeforeID: raw.NextBeforeID}
		if p.Messages == nil {
			p.Messages = []Message{}
		}
		last := raw.LastID
		if n < len(raw.Messages) {
			last = p.Messages[n-1].ID
			if in.MessageIDs != nil {
				for _, m := range raw.Messages[n:] {
					p.RemainingIDs = append(p.RemainingIDs, m.ID)
				}
			} else if in.AfterID == nil {
				p.NextBeforeID = last
			}
		}
		if in.AfterID != nil {
			p.NextBeforeID = 0
			if last < raw.UpperID {
				p.NextCursor = s.token(in, p.AccountID, bounds{last, raw.UpperID})
			} else {
				p.CompletedAfterID = &last
			}
		}
		if in.Detail == "full" {
			for _, m := range p.Messages {
				addProfile(&p, m)
			}
		}
		return p
	}
	fits := func(p Page) bool {
		data, err := json.Marshal(p)
		// Reserve room for MCP trust metadata and cross-source pagination.
		return err == nil && len(data)+96 <= s.cfg.ResponseMaxBytes
	}
	p := candidate(len(raw.Messages))
	if fits(p) {
		return p, nil
	}
	lo, hi := 0, len(raw.Messages)
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if fits(candidate(mid)) {
			lo = mid
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return Page{}, oversized
	}
	return candidate(lo), nil
}
