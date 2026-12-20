package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func mustPreview(t *testing.T, in publication.ArticleInput) publication.ArticlePreview {
	t.Helper()
	p, err := publication.PreviewArticle(in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSendContentAndPrivateAlbum(t *testing.T) {
	const base = "http://127.0.0.1:8081"
	const editor = int64(200)
	options := Options{BaseURL: base}
	calls := 0
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != base+"/bot"+testToken+"/sendMediaGroup" {
			t.Fatal("unexpected endpoint")
		}
		var body struct {
			ChatID    string                       `json:"chat_id"`
			ThreadID  int64                        `json:"message_thread_id"`
			Reply     *publication.ReplyParameters `json:"reply_parameters"`
			Silent    bool                         `json:"disable_notification"`
			Protected bool                         `json:"protect_content"`
			Media     []struct {
				Type, Media, Caption string
				Entities             []publication.Entity `json:"caption_entities"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Media) != 2 || body.Media[0].Caption != "Hi" || len(body.Media[0].Entities) != 1 || body.Media[1].Caption != "" {
			t.Fatal(body, err)
		}
		typ := "private"
		thread := ""
		if calls == 1 {
			if body.ChatID != "200" || body.Reply != nil || body.Silent || body.Protected || body.ThreadID != 0 || body.Media[0].Media != "https://img.test/1" {
				t.Fatal(body)
			}
		} else {
			if body.ChatID != testChannel || body.Reply == nil || body.Reply.MessageID != 9 || !body.Silent || !body.Protected || body.ThreadID != 12 || body.Media[0].Media != "pinA" || body.Media[1].Media != "pinB" {
				t.Fatal(body)
			}
			typ = "supergroup"
			thread = `,"message_thread_id":12,"is_topic_message":true`
		}
		chat := fmt.Sprintf(`"chat":{"id":%s,"type":"%s"}%s`, body.ChatID, typ, thread)
		return response(200, fmt.Sprintf(`{"ok":true,"result":[{"message_id":21,"media_group_id":"x",%s,"photo":[{"file_id":"pinA"}]},{"message_id":22,"media_group_id":"x",%s,"video":{"file_id":"pinB"}}]}`, chat, chat)), nil
	})
	client := &http.Client{Transport: transport}
	bot := NewReviewBot(client, testToken, editor, options)
	sender := New(client, testToken, testChannel, options)
	p := mustPreview(t, publication.ArticleInput{Announcement: "<b>Hi</b>", Content: publication.Content{
		ParseMode: "HTML", Media: []publication.MediaItem{{Type: "photo", URL: "https://img.test/1"}, {Type: "video", FileID: "file"}},
		Reply: &publication.ReplyParameters{MessageID: 9}, Silent: true, Protected: true,
	}})
	pins, err := bot.SendReviewContent(t.Context(), p, "")
	if err != nil || pins != `["pinA","pinB"]` {
		t.Fatal(pins, err)
	}
	ctx := publication.WithRoute(t.Context(), publication.Route{ChatID: testChannel, Type: "supergroup", MessageThreadID: 12})
	ids, err := sender.SendContent(ctx, p, pins)
	if err != nil || !slices.Equal(ids, []int64{21, 22}) || calls != 2 {
		t.Fatal(ids, err)
	}
}

func TestIncompleteAndWrongAlbumReceipts(t *testing.T) {
	items := []publication.MediaItem{{Type: "photo"}, {Type: "video"}}
	for _, suffix := range []string{"", `,{"message_id":9,"media_group_id":"x","chat":{"id":-5,"type":"channel"},"video":{"file_id":"b"}}`, `,{"message_id":9,"media_group_id":"y","chat":{"id":-100123456,"type":"channel"},"video":{"file_id":"b"}}`, `,{"message_id":8,"media_group_id":"x","chat":{"id":-100123456,"type":"channel"},"video":{"file_id":"b"}}`} {
		ids, _, err := decodeContent(200, []byte(`{"ok":true,"result":[{"message_id":8,"media_group_id":"x","chat":{"id":-100123456,"type":"channel"},"photo":[{"file_id":"a"}]}`+suffix+`]}`), publication.Route{ChatID: testChannel, Type: "channel"}, items)
		var failure *publication.SendFailure
		if !errors.As(err, &failure) || failure.Outcome != publication.PartUnknown || !slices.Equal(ids, []int64{8}) {
			t.Fatal(ids, err)
		}
	}
}

func TestUploadImmutableBoundedSnapshot(t *testing.T) {
	const data = "private document"
	root := t.TempDir()
	name := filepath.Join(root, "a.txt")
	write := func(s string) {
		if err := os.WriteFile(name, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(data)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		write("changed")
		if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("document") != "attach://attachment0" || r.FormValue("caption") != "text" {
			t.Fatal(err, r.Form)
		}
		f, _, err := r.FormFile("attachment0")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		got, err := io.ReadAll(f)
		if err != nil || string(got) != data {
			t.Fatal(string(got), err)
		}
		return response(200, `{"ok":true,"result":{"message_id":35,"chat":{"id":-100123456,"type":"channel"},"document":{"file_id":"abc"}}}`), nil
	})}
	options := Options{MediaRoot: root, MaxInlineBytes: 3}
	sender := New(client, testToken, testChannel, options)
	send := func(m publication.MediaItem, pinned string) error {
		_, err := sender.SendContent(t.Context(), mustPreview(t, publication.ArticleInput{Announcement: "text", Content: publication.Content{Media: []publication.MediaItem{m}}}), pinned)
		return err
	}
	local := publication.MediaItem{Type: "document", Filename: "a.txt", LocalPath: "a.txt", SHA256: digest}
	if err := send(local, ""); err != nil {
		t.Fatal(err)
	}
	if err := send(local, ""); err == nil {
		t.Fatal("accepted changed file")
	}
	if err := send(publication.MediaItem{Type: "document", Base64: "QUJDRA=="}, ""); err == nil {
		t.Fatal("ignored inline limit")
	}
	uri := publication.MediaItem{Type: "document", ResourceURI: "telegram-media://attachment/chat:1/1/id", SHA256: digest}
	if err := send(uri, ""); err == nil {
		t.Fatal("reader unexpectedly enabled")
	}
	sender.options.Reader = func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(data)), nil
	}
	if err := send(uri, ""); err != nil {
		t.Fatal(err)
	}
	sender.options.Reader = func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("replaced")), nil
	}
	if err := send(uri, `["pin"]`); err == nil || calls != 2 {
		t.Fatal("reader source not rechecked", calls)
	}
}

func TestLocalBotAPIAllEndpoints(t *testing.T) {
	for _, s := range []string{"http://public.org", "http://1.2.3.4", "https://u:p@localhost", "http://127.0.0.1/?x", "https://gateway.test/bot"} {
		if ValidBaseURL(s) {
			t.Fatal("allowed", s)
		}
	}
	for _, s := range []string{"", "https://gateway.test", "http://[::1]:8081", "http://10.2.3.4:8081"} {
		if !ValidBaseURL(s) {
			t.Fatal("rejected", s)
		}
	}
	options := Options{BaseURL: "http://10.1.2.3:8081/"}
	count := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		count++
		if r.URL.Host != "10.1.2.3:8081" {
			t.Fatal("wrong API host")
		}
		switch filepath.Base(r.URL.Path) {
		case "getUpdates":
			return response(200, `{"ok":true,"result":[]}`), nil
		case "getFile":
			return response(200, `{"ok":true,"result":{"file_path":"documents/file.txt","file_size":2}}`), nil
		case "file.txt":
			return response(200, "ok"), nil
		case "sendMessage":
			return response(200, `{"ok":true,"result":{"message_id":23,"chat":{"id":-100123456,"type":"channel"}}}`), nil
		}
		t.Fatal("unexpected path")
		return nil, nil
	})}
	bot := NewReviewBot(client, testToken, reviewEditor, options)
	if _, err := bot.Poll(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if got, err := bot.ReadTextFile(t.Context(), approval.Document{FileID: "a", Name: "file.txt"}); got != "ok" || err != nil {
		t.Fatal(err)
	}
	if _, err := New(client, testToken, testChannel, options).Send(t.Context(), "text"); err != nil || count != 4 {
		t.Fatal(err, count)
	}
}

func TestIndividualMediaAndSpecialTypes(t *testing.T) {
	route := publication.Route{ChatID: testChannel, Type: "channel"}
	for kind, want := range map[string]string{"photo": "sendPhoto", "video": "sendVideo", "animation": "sendAnimation", "audio": "sendAudio", "voice": "sendVoice", "document": "sendDocument", "video_note": "sendVideoNote", "sticker": "sendSticker"} {
		p := mustPreview(t, publication.ArticleInput{Content: publication.Content{Media: []publication.MediaItem{{Type: kind, FileID: "id1"}}}})
		method, fields := contentPayload(p, route, p.Files)
		if method != want || fields[kind] != "id1" || fields["caption"] != nil {
			t.Fatalf("%s %v", kind, fields)
		}
		pin := `{"file_id":"x"}`
		if kind == "photo" {
			pin = "[" + pin + "]"
		}
		resp := fmt.Sprintf(`{"ok":true,"result":{"message_id":111,"chat":{"id":-100123456,"type":"channel"},"%s":%s}}`, kind, pin)
		ids, pins, err := decodeContent(200, []byte(resp), route, p.Files)
		if err != nil || len(ids) != 1 || ids[0] != 111 || len(pins) != 1 || pins[0] != "x" {
			t.Fatal(kind, ids, pins, err)
		}
	}
	for want, c := range map[string]publication.Content{
		"sendPoll":     {Poll: &publication.Poll{Question: "Where?", Options: []string{"here", "there"}}},
		"sendVenue":    {Venue: &publication.Venue{Title: "Office", Address: "Street"}},
		"sendLocation": {Location: &publication.Location{Latitude: 1, Longitude: 2}},
		"sendContact":  {Contact: &publication.Contact{Phone: "+123", FirstName: "Test"}},
	} {
		p := mustPreview(t, publication.ArticleInput{Content: c})
		method, fields := contentPayload(p, route, nil)
		if method != want || fields["text"] != nil || fields["caption"] != nil {
			t.Fatal(want, method, fields)
		}
	}
	p := mustPreview(t, publication.ArticleInput{Announcement: "*Hi*", Content: publication.Content{ParseMode: "MarkdownV2", LinkPreview: true}})
	method, fields := contentPayload(p, route, nil)
	if method != "sendMessage" || fields["text"] != "Hi" || fields["entities"] == nil || fields["link_preview_options"].(previewOptions).IsDisabled {
		t.Fatal(fields)
	}
}

func TestUploadCancellationCleansSnapshotBeforeSend(t *testing.T) {
	tmp := t.TempDir()
	for _, key := range []string{"TEMP", "TMP", "TMPDIR"} {
		t.Setenv(key, tmp)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := New(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("canceled upload reached Bot API")
		return nil, nil
	})}, testToken, testChannel)
	p := mustPreview(t, publication.ArticleInput{Content: publication.Content{Media: []publication.MediaItem{{Type: "document", Base64: "YQ=="}}}})
	_, err := client.SendContent(ctx, p, "")
	var failure *publication.SendFailure
	if !errors.As(err, &failure) || failure.Outcome != publication.PartFailed {
		t.Fatal(err)
	}
	files, err := os.ReadDir(tmp)
	if err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
