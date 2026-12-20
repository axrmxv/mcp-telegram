package publication

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestFormatTextUTF16AndMarkup(t *testing.T) {
	for _, tc := range []struct{ mode, text string }{
		{"HTML", "☀️ <b>🤖<i>да</i></b> &amp; <a href=\"https://example.org\">ещё</a>"},
		{"MarkdownV2", "☀️ *🤖_да_* & [ещё](https://example.org)"},
	} {
		got, entities, err := FormatText(tc.text, tc.mode, nil)
		want := []Entity{{Type: "bold", Offset: 3, Length: 4}, {Type: "italic", Offset: 5, Length: 2}, {Type: "text_link", Offset: 10, Length: 3, URL: "https://example.org"}}
		if err != nil || got != "☀️ 🤖да & ещё" || !slices.Equal(entities, want) {
			t.Fatalf("%s: %q %+v %v", tc.mode, got, entities, err)
		}
	}
	for _, c := range []Content{
		{ParseMode: "html"},
		{ParseMode: "HTML", Entities: []Entity{{Type: "bold", Length: 2}}},
		{Entities: []Entity{{Type: "bold", Offset: 1, Length: 1}}},
		{Entities: []Entity{{Type: "bold", Offset: 0, Length: 3}, {Type: "italic", Offset: 2, Length: 2}}},
		{Entities: []Entity{{Type: "pre", Length: 4}, {Type: "italic", Length: 2}}},
		{Entities: []Entity{{Type: "text_link", Length: 2, URL: "javascript:alert(1)"}}},
	} {
		if _, _, err := FormatText("🤖да", c.ParseMode, c.Entities); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	for _, tc := range []struct{ mode, text string }{{"HTML", "<b>"}, {"HTML", "<script>bad</script>"}, {"HTML", "<a href=\"file:///bad\">bad</a>"}, {"MarkdownV2", "*open"}, {"MarkdownV2", "[x]("}} {
		if _, _, err := FormatText(tc.text, tc.mode, nil); err == nil {
			t.Error("accepted invalid markup", tc)
		}
	}
	in := ArticleInput{Announcement: "<b>" + strings.Repeat("x", 4096) + "</b>", Content: Content{ParseMode: "HTML"}}
	if p, err := PreviewArticle(in); err != nil || len(p.Announcement) != 4096 {
		t.Fatal(err)
	}
}

func TestMediaValidationAndPreviewRedaction(t *testing.T) {
	media := []MediaItem{{Type: "photo", URL: "https://secret.test/media"}, {Type: "video", FileID: "secretID"}}
	p, err := PreviewArticle(ArticleInput{Content: Content{Media: media}})
	raw, _ := json.Marshal(p)
	if err != nil || strings.Contains(string(raw), "secret") || len(p.Files) != 2 || len(p.Media) != 2 {
		t.Fatal(string(raw), err)
	}
	for _, bad := range []ArticleInput{
		{Content: Content{Media: media}, ImageURL: "https://test.invalid"},
		{Content: Content{Media: media}, Announcement: strings.Repeat("a", 1025)},
		{Content: Content{Media: append(media, MediaItem{Type: "document", FileID: "doc"})}},
		{Content: Content{Media: []MediaItem{{Type: "voice", FileID: "v"}, {Type: "voice", FileID: "b"}}}},
		{Content: Content{Media: []MediaItem{{Type: "photo", URL: "https://img.test", FileID: "photo"}}}},
		{Content: Content{Media: []MediaItem{{Type: "video_note", URL: "https://img.test"}}}},
		{Content: Content{Media: []MediaItem{{Type: "photo", Base64: "YQ=="}}}},
		{Content: Content{Media: []MediaItem{{Type: "sticker", FileID: "id"}}}, Announcement: "bad"},
		{Content: Content{Media: []MediaItem{{Type: "document", LocalPath: "../a", SHA256: strings.Repeat("0", 64)}}}},
		{Content: Content{Media: []MediaItem{{Type: "document", LocalPath: "a"}}}},
		{Content: Content{Media: []MediaItem{{Type: "document", Filename: "\r\nheader", Base64: "YQ=="}}}},
		{Content: Content{Media: []MediaItem{{Type: "video", ResourceURI: "telegram-media://attachment/1/2/3?offset=1", SHA256: strings.Repeat("1", 64)}}}},
		{Content: Content{Location: &Location{Latitude: 91}}},
		{Content: Content{Contact: &Contact{FirstName: "a"}}},
		{Content: Content{Venue: &Venue{Title: "title"}}},
		{Content: Content{Poll: &Poll{Question: "a", Options: []string{"a"}}}},
		{Content: Content{Location: &Location{}, Poll: &Poll{Question: "a", Options: []string{"a", "b"}}}},
		{Content: Content{LinkPreview: true, Media: media}},
		{Content: Content{Reply: &ReplyParameters{}}, Announcement: "reply"},
	} {
		if _, err := PreviewArticle(bad); err == nil {
			t.Errorf("accepted invalid input %+v", bad)
		}
	}
}

func TestExpandableQuoteAndEmoji(t *testing.T) {
	for mode, input := range map[string]string{
		"HTML":       "<blockquote expandable>Hi\n<b>you</b></blockquote>\n<tg-emoji emoji-id=\"123\">🙂</tg-emoji>",
		"MarkdownV2": ">Hi\n>*you*||\n![🙂](tg://emoji?id=123)",
	} {
		got, entities, err := FormatText(input, mode, nil)
		want := []Entity{{Type: "expandable_blockquote", Length: 6}, {Type: "bold", Offset: 3, Length: 3}, {Type: "custom_emoji", CustomEmojiID: "123", Offset: 7, Length: 2}}
		if err != nil || got != "Hi\nyou\n🙂" || !slices.Equal(entities, want) {
			t.Fatalf("%s %q %+v %v", mode, got, entities, err)
		}
	}
}
