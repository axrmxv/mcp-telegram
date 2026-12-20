package reader

import (
	"context"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mcp-telegram/internal/publication"
)

type Folder struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}
type Profile struct {
	About     string   `json:"about,omitempty"`
	Name      string   `json:"name,omitempty"`
	Username  string   `json:"username,omitempty"`
	Usernames []string `json:"usernames,omitempty"`
	Phone     string   `json:"phone,omitempty"`
	Bot       bool     `json:"bot,omitempty"`
	Verified  bool     `json:"verified,omitempty"`
}
type Entity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url,omitempty"`
}
type Reaction struct {
	Emoji string `json:"emoji"`
	Count int    `json:"count"`
}
type Media struct {
	Subtype     string       `json:"subtype"`
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	Phone       string       `json:"phone,omitempty"`
	URL         string       `json:"url,omitempty"`
	Latitude    *float64     `json:"latitude,omitempty"`
	Longitude   *float64     `json:"longitude,omitempty"`
	Options     []PollOption `json:"options,omitempty"`
	Total       *int         `json:"total_voters,omitempty"`
}
type PollOption struct {
	Text  string `json:"text"`
	Count *int   `json:"voters,omitempty"`
}
type GetInput struct {
	SourceID  string `json:"source_id,omitempty"`
	MessageID int    `json:"message_id,omitempty"`
	URL       string `json:"url,omitempty"`
	Detail    string `json:"detail,omitempty"`
}
type SearchInput struct {
	GlobalSource string `json:"global_source,omitempty"`
	SourceID     string `json:"source_id,omitempty"`
	Query        string `json:"query"`
	From         string `json:"from,omitempty"`
	To           string `json:"to,omitempty"`
	BeforeID     int    `json:"before_id,omitempty"`
	TopicID      int    `json:"topic_id,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Detail       string `json:"detail,omitempty"`
}
type ThreadInput struct {
	SourceID  string `json:"source_id"`
	MessageID int    `json:"message_id"`
	BeforeID  int    `json:"before_id,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Detail    string `json:"detail,omitempty"`
}
type Topic struct {
	ID     int    `json:"topic_id"`
	Title  string `json:"title"`
	Closed bool   `json:"closed,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
}
type TopicInput struct {
	SourceID    string `json:"source_id"`
	Query       string `json:"query,omitempty"`
	OffsetDate  int    `json:"offset_date,omitempty"`
	OffsetID    int    `json:"offset_id,omitempty"`
	OffsetTopic int    `json:"offset_topic,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}
type Topics struct {
	Topics []Topic     `json:"topics"`
	Next   *TopicInput `json:"next,omitempty"`
}
type ChatInput struct {
	SourceID string `json:"source_id"`
	Members  string `json:"members,omitempty" jsonschema:"Optional participants or admins"`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}
type Member struct {
	CommonChats []Source `json:"common_chats,omitempty"`
	ID          string   `json:"id"`
	Profile     Profile  `json:"profile"`
}
type Chat struct {
	Source     Source   `json:"source"`
	Members    []Member `json:"members,omitempty"`
	NextOffset int      `json:"next_offset,omitempty"`
}
type UserInput struct {
	IncludeCommonChats bool   `json:"include_common_chats,omitempty"`
	IncludeAbout       bool   `json:"include_about,omitempty"`
	SourceID           string `json:"source_id"`
	MessageID          int    `json:"message_id"`
}

// ContextDriver is optional. Basic drivers need only List, History and Download.
type ContextDriver interface {
	Topics(context.Context, TopicInput) (Topics, error)
	Chat(context.Context, ChatInput) (Chat, error)
	User(context.Context, UserInput) (Member, error)
}

var linkPattern = regexp.MustCompile("^https://t[.]me/(c/[1-9][0-9]{0,15}|[a-zA-Z0-9_]{1,32})/([1-9][0-9]{0,9})$")
var resourcePattern = regexp.MustCompile("^telegram-media://attachment/((?:channel|chat|user):[1-9][0-9]{0,15})/([1-9][0-9]{0,9})/((?:photo|document):-?[1-9][0-9]{0,18})(?:[?]offset=([0-9]{1,18}))?$")

func ParseResource(uri string) (FileInput, error) {
	m := resourcePattern.FindStringSubmatch(uri)
	if m == nil {
		return FileInput{}, publication.Code("invalid_telegram_file_request")
	}
	id, _ := strconv.Atoi(m[2])
	offset, _ := strconv.ParseInt(m[4], 10, 64)
	in := FileInput{SourceID: m[1], MessageID: id, AttachmentID: m[3], Offset: offset}
	return in, in.Validate()
}

func (s *Service) Get(ctx context.Context, in GetInput) (Message, error) {
	if in.URL != "" {
		m := linkPattern.FindStringSubmatch(in.URL)
		if m == nil || in.SourceID != "" || in.MessageID != 0 {
			return Message{}, invalid
		}
		in.MessageID, _ = strconv.Atoi(m[2])
		if strings.HasPrefix(m[1], "c/") {
			in.SourceID = "channel:" + m[1][2:]
		} else {
			list, err := s.List(ctx, ListInput{Query: "@" + m[1]})
			if err != nil {
				return Message{}, err
			}
			for _, src := range list.Sources {
				if strings.HasPrefix(src.ID, "channel:") && strings.EqualFold(src.Username, m[1]) {
					if in.SourceID != "" {
						return Message{}, denied
					}
					in.SourceID = src.ID
				}
			}
		}
	}
	p, err := s.History(ctx, HistoryInput{SourceID: in.SourceID, MessageIDs: []int{in.MessageID}, Detail: in.Detail})
	if err != nil {
		return Message{}, err
	}
	if len(p.Messages) != 1 || p.Messages[0].ID != in.MessageID {
		return Message{}, publication.Code("telegram_message_unavailable")
	}
	return p.Messages[0], nil
}

func (s *Service) Search(ctx context.Context, in SearchInput) (Page, error) {
	if strings.TrimSpace(in.Query) == "" || len(in.Query) > 512 {
		return Page{}, invalid
	}
	// Page one allowed chat at a time. Never ask Telegram for unrestricted search.
	var next string
	if in.SourceID == "" {
		if !s.cfg.AllowGlobalSearch || in.TopicID != 0 {
			return Page{}, denied
		}
		list, err := s.List(ctx, ListInput{})
		if err != nil {
			return Page{}, err
		}
		var ids []string
		for _, src := range list.Sources {
			ids = append(ids, src.ID)
		}
		slices.Sort(ids)
		if len(ids) == 0 {
			return Page{Messages: []Message{}}, nil
		}
		i := 0
		if in.GlobalSource != "" {
			i = slices.Index(ids, in.GlobalSource)
			if i < 0 {
				return Page{}, denied
			}
		}
		in.SourceID = ids[i]
		if i+1 < len(ids) {
			next = ids[i+1]
		}
	} else if in.GlobalSource != "" {
		return Page{}, invalid
	}
	p, err := s.History(ctx, HistoryInput{SourceID: in.SourceID, Query: in.Query, From: in.From, To: in.To, Limit: in.Limit, BeforeID: in.BeforeID, TopicID: in.TopicID, Detail: in.Detail})
	if err == nil && p.NextBeforeID == 0 {
		p.NextGlobalSource = next
	}
	return p, err
}
func (s *Service) Thread(ctx context.Context, in ThreadInput) (Page, error) {
	if !validID(in.MessageID) {
		return Page{}, invalid
	}
	return s.History(ctx, HistoryInput{SourceID: in.SourceID, ThreadID: in.MessageID, BeforeID: in.BeforeID, Limit: in.Limit, Detail: in.Detail})
}
func (s *Service) Topics(ctx context.Context, in TopicInput) (Topics, error) {
	d, ok := s.driver.(ContextDriver)
	if !ok || !s.allows(in.SourceID) {
		return Topics{}, denied
	}
	if in.Limit == 0 {
		in.Limit = 30
	}
	if in.Limit < 1 || in.Limit > 100 || len(in.Query) > 512 || in.OffsetDate < 0 || in.OffsetDate > math.MaxInt32 || in.OffsetID < 0 || in.OffsetID > math.MaxInt32 || in.OffsetTopic < 0 || in.OffsetTopic > math.MaxInt32 {
		return Topics{}, invalid
	}
	t, err := d.Topics(ctx, in)
	if t.Next != nil {
		t.Next.SourceID = in.SourceID
		t.Next.Query = in.Query
		t.Next.Limit = in.Limit
	}
	return t, err
}
func (s *Service) Chat(ctx context.Context, in ChatInput) (Chat, error) {
	d, ok := s.driver.(ContextDriver)
	if !ok || !s.allows(in.SourceID) || in.Members != "" && !s.cfg.AllowMembers {
		return Chat{}, denied
	}
	if in.Limit == 0 {
		in.Limit = 30
	}
	if in.Limit < 1 || in.Limit > 100 || in.Offset < 0 || in.Offset > math.MaxInt32-in.Limit || in.Members != "" && in.Members != "participants" && in.Members != "admins" {
		return Chat{}, invalid
	}
	c, err := d.Chat(ctx, in)
	if err != nil {
		return Chat{}, err
	}
	if c.Source.ID != in.SourceID {
		return Chat{}, denied
	}
	if in.Members == "" {
		c.Members = nil
		c.NextOffset = 0
	}
	for i, m := range c.Members {
		if m.ID == "user:777000" || m.Profile.Bot && !s.cfg.AllowBots {
			return Chat{}, denied
		}
		c.Members[i].Profile.Phone = ""
	}
	return c, nil
}
func (s *Service) User(ctx context.Context, in UserInput) (Member, error) {
	d, ok := s.driver.(ContextDriver)
	if !ok || !s.allows(in.SourceID) || !validID(in.MessageID) {
		return Member{}, denied
	}
	if (in.IncludeCommonChats || in.IncludeAbout) && !s.cfg.AllowMembers {
		return Member{}, denied
	}
	m, err := d.User(ctx, in)
	if err != nil {
		return Member{}, err
	}
	if m.ID == "user:777000" || m.Profile.Bot && !s.cfg.AllowBots {
		return Member{}, denied
	}
	m.Profile.Phone = ""
	if !in.IncludeAbout {
		m.Profile.About = ""
	}
	if !in.IncludeCommonChats {
		m.CommonChats = nil
	}
	for _, chat := range m.CommonChats {
		if !s.allows(chat.ID) || strings.HasPrefix(chat.ID, "user:") {
			return Member{}, denied
		}
	}
	return m, nil
}
