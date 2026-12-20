package publication

import (
	"encoding/xml"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Entity struct {
	CustomEmojiID string `json:"custom_emoji_id,omitempty"`
	Type          string `json:"type"`
	Offset        int    `json:"offset" jsonschema:"UTF-16 code units"`
	Length        int    `json:"length" jsonschema:"UTF-16 code units"`
	URL           string `json:"url,omitempty"`
	Language      string `json:"language,omitempty"`
}

const badFormat = Code("invalid_text_format")

// FormatText renders once and sends explicit entities. No second interpretation
// of markup occurs between the editor preview and the public message.
func FormatText(text, mode string, entities []Entity) (string, []Entity, error) {
	if !utf8.ValidString(text) || mode != "" && len(entities) > 0 || len(entities) > 100 {
		return "", nil, badFormat
	}
	if mode != "" {
		var m markup
		var err error
		switch mode {
		case "HTML":
			err = m.html(text)
		case "MarkdownV2":
			err = m.markdown(text)
		default:
			return "", nil, badFormat
		}
		if err != nil || len(m.open) > 0 {
			return "", nil, badFormat
		}
		text, entities = m.text.String(), m.entities
	}
	if len(entities) == 0 {
		return text, nil, nil
	}
	if len(entities) > 100 {
		return "", nil, badFormat
	}
	boundaries := map[int]bool{0: true}
	n := 0
	for _, r := range text {
		n += utf16.RuneLen(r)
		boundaries[n] = true
	}
	entities = append([]Entity(nil), entities...)
	sort.SliceStable(entities, func(i, j int) bool {
		a, b := entities[i], entities[j]
		if a.Offset == b.Offset {
			return a.Length > b.Length
		}
		return a.Offset < b.Offset
	})
	plain := func(e Entity) bool { return e.Type == "code" || e.Type == "pre" }
	style := func(e Entity) bool {
		switch e.Type {
		case "bold", "italic", "underline", "strikethrough", "spoiler":
			return true
		}
		return false
	}
	for i, e := range entities {
		if e.Length <= 0 || e.Length > n || !boundaries[e.Offset] || !boundaries[e.Offset+e.Length] {
			return "", nil, badFormat
		}
		if e.CustomEmojiID != "" && e.Type != "custom_emoji" {
			return "", nil, badFormat
		}
		if e.Language != "" && (e.Type != "pre" || len(e.Language) > 64) || e.URL != "" && e.Type != "text_link" {
			return "", nil, badFormat
		}
		switch e.Type {
		case "bold", "italic", "underline", "strikethrough", "spoiler", "code", "pre", "blockquote", "expandable_blockquote", "url", "mention", "hashtag", "email", "phone_number", "bot_command", "cashtag":
		case "custom_emoji":
			id, err := strconv.ParseUint(e.CustomEmojiID, 10, 64)
			if err != nil || id == 0 || strconv.FormatUint(id, 10) != e.CustomEmojiID {
				return "", nil, badFormat
			}
		case "text_link":
			if !ValidImageURL(e.URL) {
				return "", nil, badFormat
			}
		default:
			return "", nil, badFormat
		}
		for _, prev := range entities[:i] {
			end := prev.Offset + prev.Length
			if end <= e.Offset {
				continue
			}
			if end < e.Offset+e.Length || plain(prev) || plain(e) || (!style(prev) && !style(e)) {
				return "", nil, badFormat
			}
		}
	}
	return text, entities, nil
}

type markup struct {
	text     strings.Builder
	units    int
	entities []Entity
	open     []int
}

func (m *markup) append(s string) {
	m.text.WriteString(s)
	for _, r := range s {
		m.units += utf16.RuneLen(r)
	}
}
func (m *markup) begin(e Entity) error {
	if len(m.entities) >= 100 {
		return badFormat
	}
	e.Offset = m.units
	m.open = append(m.open, len(m.entities))
	m.entities = append(m.entities, e)
	return nil
}
func (m *markup) current() *Entity {
	if len(m.open) == 0 {
		return nil
	}
	return &m.entities[m.open[len(m.open)-1]]
}
func (m *markup) end() error {
	e := m.current()
	if e == nil || m.units <= e.Offset {
		return badFormat
	}
	e.Length = m.units - e.Offset
	m.open = m.open[:len(m.open)-1]
	return nil
}

func (m *markup) html(text string) error {
	text = strings.ReplaceAll(text, "<blockquote expandable>", `<blockquote expandable="true">`)
	d := xml.NewDecoder(strings.NewReader(text))
	tags := map[string]string{"tg-emoji": "custom_emoji", "b": "bold", "strong": "bold", "i": "italic", "em": "italic", "s": "strikethrough", "del": "strikethrough", "strike": "strikethrough", "u": "underline", "ins": "underline", "a": "text_link", "code": "code", "pre": "pre", "blockquote": "blockquote", "tg-spoiler": "spoiler", "span": "spoiler"}
	preCode := false
	for {
		token, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return badFormat
		}
		switch t := token.(type) {
		case xml.CharData:
			m.append(string(t))
		case xml.StartElement:
			tag := t.Name.Local
			e := Entity{Type: tags[tag]}
			if t.Name.Space != "" || e.Type == "" || len(t.Attr) > 1 || preCode {
				return badFormat
			}
			var key, value string
			if len(t.Attr) == 1 {
				if t.Attr[0].Name.Space != "" {
					return badFormat
				}
				key, value = t.Attr[0].Name.Local, t.Attr[0].Value
			}
			switch {
			case tag == "tg-emoji" && key == "emoji-id":
				e.CustomEmojiID = value
			case tag == "a" && key == "href":
				e.URL = value
			case tag == "span" && key == "class" && value == "tg-spoiler":
			case tag == "code" && m.current() != nil && m.current().Type == "pre" && (key == "" || key == "class" && strings.HasPrefix(value, "language-")):
				preCode = true
				m.current().Language = strings.TrimPrefix(value, "language-")
				continue
			case tag == "blockquote" && key == "expandable":
				e.Type = "expandable_blockquote"
			case key != "" || tag == "span":
				return badFormat
			}
			if err = m.begin(e); err != nil {
				return err
			}
		case xml.EndElement:
			if preCode {
				preCode = false
				continue
			}
			if err = m.end(); err != nil {
				return err
			}
		default:
			return badFormat
		}
	}
}

func (m *markup) markdown(s string) error {
	tokens := map[string]string{"*": "bold", "_": "italic", "__": "underline", "~": "strikethrough", "||": "spoiler", "[": "text_link", "`": "code", "```": "pre"}
	for len(s) > 0 {
		cur := m.current()
		if s[0] == '\\' {
			if len(s) < 2 || s[1] < 1 || s[1] > 126 {
				return badFormat
			}
			m.append(s[1:2])
			s = s[2:]
			continue
		}
		if cur != nil && (cur.Type == "pre" || cur.Type == "code") {
			delimiter := "`"
			if cur.Type == "pre" {
				delimiter = "```"
			}
			if strings.HasPrefix(s, delimiter) {
				if err := m.end(); err != nil {
					return err
				}
				s = s[len(delimiter):]
				continue
			}
		} else if (strings.HasPrefix(s, ">") || strings.HasPrefix(s, "**>")) && (m.text.Len() == 0 || strings.HasSuffix(m.text.String(), "\n")) && cur == nil {
			if strings.HasPrefix(s, "**>") {
				s = s[2:]
			}
			var quoted strings.Builder
			for strings.HasPrefix(s, ">") {
				line, rest, newline := strings.Cut(s[1:], "\n")
				quoted.WriteString(line)
				s = rest
				if !strings.HasPrefix(s, ">") {
					if newline {
						s = "\n" + s
					}
					break
				}
				quoted.WriteByte('\n')
			}
			if err := m.begin(Entity{Type: "blockquote"}); err != nil {
				return err
			}
			if err := m.markdown(quoted.String()); err != nil || len(m.open) != 1 || m.end() != nil {
				return badFormat
			}
			continue
		} else if strings.ContainsRune("_*[]()~`>#+-=|{}.!", rune(s[0])) {
			if s == "||" && cur != nil && cur.Type == "blockquote" {
				cur.Type = "expandable_blockquote"
				return nil
			}
			if strings.HasPrefix(s, "![") {
				alt, tail, ok := strings.Cut(s[2:], "](tg://emoji?id=")
				if !ok {
					return badFormat
				}
				id, rest, ok := strings.Cut(tail, ")")
				if !ok || m.begin(Entity{Type: "custom_emoji", CustomEmojiID: id}) != nil {
					return badFormat
				}
				m.append(alt)
				if m.end() != nil {
					return badFormat
				}
				s = rest
				continue
			}
			if strings.HasPrefix(s, "](") && cur != nil && cur.Type == "text_link" {
				var href strings.Builder
				s = s[2:]
				for len(s) > 0 && s[0] != ')' {
					if strings.HasPrefix(s, "\\") && len(s) > 1 {
						s = s[1:]
					}
					href.WriteByte(s[0])
					s = s[1:]
				}
				if len(s) == 0 {
					return badFormat
				}
				cur.URL = href.String()
				if err := m.end(); err != nil {
					return err
				}
				s = s[1:]
				continue
			}
			tok := s[:1]
			if strings.HasPrefix(s, "__") || strings.HasPrefix(s, "||") {
				tok = s[:2]
			}
			if strings.HasPrefix(s, "```") {
				tok = s[:3]
			}
			kind := tokens[tok]
			if kind == "" {
				return badFormat
			}
			s = s[len(tok):]
			if cur != nil && cur.Type == kind {
				if kind == "text_link" || m.end() != nil {
					return badFormat
				}
			} else {
				e := Entity{Type: kind}
				if kind == "pre" {
					if language, rest, ok := strings.Cut(s, "\n"); ok && !strings.ContainsAny(language, " `") {
						e.Language = language
						s = rest
					}
				}
				if err := m.begin(e); err != nil {
					return err
				}
			}
			continue
		}
		_, n := utf8.DecodeRuneInString(s)
		m.append(s[:n])
		s = s[n:]
	}
	return nil
}
