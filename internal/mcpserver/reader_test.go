package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/reader"
)

type fakeReader struct{}

func (fakeReader) List(context.Context, reader.ListInput) (reader.Sources, error) {
	return reader.Sources{Sources: []reader.Source{{ID: "chat:1", Title: "Test", Kind: "group"}}}, nil
}

func (fakeReader) History(_ context.Context, in reader.HistoryInput) (reader.Page, error) {
	if in.SourceID != "chat:1" {
		return reader.Page{}, errors.New("secret-session")
	}
	msg := reader.Message{ID: 7, AuthorID: "user:42", AuthorName: "Anna Test", AuthorUsername: "anna_test", Text: "caption"}
	if in.IncludeAuthorPhone {
		msg.AuthorPhone = "12025550123"
	}
	return reader.Page{Messages: []reader.Message{
		msg,
		{ID: 6, Text: "unknown sender"},
	}}, nil
}

func (fakeReader) Download(_ context.Context, in reader.FileInput) (reader.Chunk, error) {
	a := reader.Attachment{ID: in.AttachmentID, Kind: "document", MIME: "text/plain", Size: 3}
	if a.ID == "photo:10" {
		a.Kind = "photo"
		a.MIME = "image/jpeg"
	}
	return reader.Chunk{Attachment: a, Data: []byte("abc")}, nil
}

func TestOptionalReaderTools(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("x", 48)
	disabled := Handler(c, &Publications{}, nil, nil)
	if strings.Contains(rpc(t, disabled, c.BearerToken, "tools/list", nil).Body.String(), "list_telegram_sources") {
		t.Fatal("reader advertised while disabled")
	}
	h := Handler(c, &Publications{Reader: fakeReader{}}, nil, nil)
	for _, method := range []string{"tools/list", "tools/call"} {
		if w := rpc(t, h, "invalid", method, nil); w.Code != http.StatusUnauthorized {
			t.Fatal(w.Code)
		}
	}
	var listing struct {
		Result struct {
			Tools []struct {
				Name        string
				Annotations struct{ ReadOnlyHint bool }
			}
		}
	}
	w := rpc(t, h, c.BearerToken, "tools/list", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, tool := range listing.Result.Tools {
		found[tool.Name] = tool.Annotations.ReadOnlyHint
	}
	for _, name := range []string{"list_telegram_sources", "read_telegram_messages", "download_telegram_attachment"} {
		if !found[name] {
			t.Fatal(name, w.Body.String())
		}
	}
	call := func(name string, args map[string]any) string {
		t.Helper()
		w := rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": name, "arguments": args})
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	if body := call("list_telegram_sources", map[string]any{}); !strings.Contains(body, "chat:1") {
		t.Fatal(body)
	}
	args := map[string]any{"source_id": "chat:1", "from": "2026-01-01T00:00:00Z", "to": "2026-02-01T00:00:00Z"}
	if body := call("read_telegram_messages", args); !strings.Contains(body, "caption") ||
		!strings.Contains(body, `"author_name":"Anna Test"`) || !strings.Contains(body, `"author_username":"anna_test"`) ||
		!strings.Contains(body, `"author_id":"user:42"`) || strings.Contains(body, "author_phone") {
		t.Fatal(body)
	}
	args["include_author_phone"] = true
	if body := call("read_telegram_messages", args); !strings.Contains(body, `"author_phone":"12025550123"`) ||
		!strings.Contains(body, `\"author_phone\":\"12025550123\"`) {
		t.Fatal(body)
	}
	args["source_id"] = "chat:2"
	if body := call("read_telegram_messages", args); strings.Contains(body, "secret-session") || !strings.Contains(body, "isError") {
		t.Fatal(body)
	}
	for id, field := range map[string]string{"photo:10": "data", "document:11": "blob"} {
		body := call("download_telegram_attachment", map[string]any{"source_id": "chat:1", "message_id": 7, "attachment_id": id})
		if !strings.Contains(body, `"`+field+`":"YWJj"`) || strings.Count(body, "YWJj") != 1 || !strings.Contains(body, "structuredContent") {
			t.Fatal(body)
		}
	}
}
