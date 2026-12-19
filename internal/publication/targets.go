package publication

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Target is a server-owned catalog entry. ChatID is a Bot API ID. ID is the
// canonical peer ID used in MCP requests. Names never participate in routing.
type Target struct {
	ID      string  `json:"id"`
	ChatID  int64   `json:"chat_id"`
	Type    string  `json:"type"`
	Name    string  `json:"name"`
	Topics  []int64 `json:"topics,omitempty"`
	Default bool    `json:"default"`
}

type Targets struct {
	entries     []Target
	defaultChat string
}

type Route struct {
	ChatID          string `json:"chat_id"`
	TargetChatID    string `json:"target_chat_id,omitempty"`
	Type            string `json:"chat_type,omitempty"`
	Name            string `json:"chat_name,omitempty"`
	MessageThreadID int64  `json:"message_thread_id,omitempty"`
}

const channelOffset = 1_000_000_000_000
const maxChannelID = 997_852_516_352
const invalidTargets = Code("invalid_write_targets")

// https://core.telegram.org/api/bots%2Fids (monoforums and users excluded).
func botChatID(id, kind string) (int64, error) {
	prefix, digits, ok := strings.Cut(id, ":")
	n, err := strconv.ParseInt(digits, 10, 64)
	if !ok || err != nil || n < 1 || strconv.FormatInt(n, 10) != digits {
		return 0, invalidTargets
	}
	switch {
	case prefix == "chat" && kind == "group" && n < channelOffset:
		return -n, nil
	case prefix == "channel" && (kind == "supergroup" || kind == "channel") && n <= maxChannelID:
		return -(channelOffset + n), nil
	}
	return 0, invalidTargets
}

func ParseTargets(raw, defaultChannel string) (*Targets, error) {
	catalog := &Targets{}
	if raw == "" {
		// Retain legacy -100... identifiers exactly, including short test IDs.
		n, err := strconv.ParseInt(defaultChannel, 10, 64)
		if err != nil || !strings.HasPrefix(defaultChannel, "-100") || n >= -100 || n < -(channelOffset+maxChannelID) || n == -channelOffset {
			return nil, invalidTargets
		}
		id := defaultChannel
		if n < -channelOffset {
			id = "channel:" + strconv.FormatInt(-n-channelOffset, 10)
		}
		catalog.entries = []Target{{ID: id, ChatID: n, Type: "channel", Name: defaultChannel, Default: true}}
		catalog.defaultChat = defaultChannel
		return catalog, nil
	}
	var entries []struct {
		ID     string  `json:"id"`
		Type   string  `json:"type"`
		Name   string  `json:"name"`
		Topics []int64 `json:"topics"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !utf8.ValidString(raw) || decoder.Decode(&entries) != nil || decoder.Decode(new(any)) != io.EOF || len(entries) == 0 {
		return nil, invalidTargets
	}
	ids := map[int64]bool{}
	for _, v := range entries {
		chat, err := botChatID(v.ID, v.Type)
		if err != nil || ids[chat] || strings.TrimSpace(v.Name) == "" || utf8.RuneCountInString(v.Name) > 128 || strings.IndexFunc(v.Name, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
		}) >= 0 {
			return nil, invalidTargets
		}
		ids[chat] = true
		topics := map[int64]bool{}
		for _, topic := range v.Topics {
			if v.Type != "supergroup" || topic <= 0 || topic > 2147483647 || topics[topic] {
				return nil, invalidTargets
			}
			topics[topic] = true
		}
		numeric := strconv.FormatInt(chat, 10)
		isDefault := defaultChannel == v.ID || defaultChannel == numeric
		if isDefault {
			catalog.defaultChat = numeric
		}
		catalog.entries = append(catalog.entries, Target{ID: v.ID, ChatID: chat, Type: v.Type, Name: v.Name, Topics: v.Topics, Default: isDefault})
	}
	if defaultChannel != "" && catalog.defaultChat == "" {
		return nil, invalidTargets
	}
	return catalog, nil
}

func (t *Targets) List() []Target {
	out := slices.Clone(t.entries)
	for i := range out {
		out[i].Topics = slices.Clone(out[i].Topics)
	}
	return out
}

func (t *Targets) DefaultChatID() string { return t.defaultChat }

func (t *Targets) Resolve(id string, thread int64) (Route, error) {
	if id == "" {
		return t.Check(t.defaultChat, thread)
	}
	for _, v := range t.entries {
		if id == v.ID {
			return t.Check(strconv.FormatInt(v.ChatID, 10), thread)
		}
	}
	return Route{}, Code("target_not_allowed")
}

// Check always requires the stored destination, even when a default exists.
func (t *Targets) Check(chat string, thread int64) (Route, error) {
	for _, v := range t.entries {
		if chat == strconv.FormatInt(v.ChatID, 10) && (thread == 0 || slices.Contains(v.Topics, thread)) {
			return Route{ChatID: chat, TargetChatID: v.ID, Type: v.Type, Name: v.Name, MessageThreadID: thread}, nil
		}
	}
	return Route{}, Code("target_not_allowed")
}

type routeContextKey struct{}

// WithRoute carries the validated destination of a single outgoing API call.
func WithRoute(ctx context.Context, route Route) context.Context {
	return context.WithValue(ctx, routeContextKey{}, route)
}

func RouteFromContext(ctx context.Context) (Route, bool) {
	route, ok := ctx.Value(routeContextKey{}).(Route)
	return route, ok
}
