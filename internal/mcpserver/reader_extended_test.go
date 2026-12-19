package mcpserver

import (
	"context"
	"strings"
	"testing"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/reader"
)

type activeReader struct{ fakeReader }

func (activeReader) History(_ context.Context, in reader.HistoryInput) (reader.Page, error) {
	if in.Query == "wait" {
		return reader.Page{}, &reader.RateLimit{RetryAfter: 24}
	}
	return reader.Page{Source: reader.Source{ID: in.SourceID}, Messages: []reader.Message{{ID: 7, Text: "caption", AccountID: "secret"}}}, nil
}

func TestReaderResourcesAndNewTools(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("x", 48)
	svc := reader.NewService(activeReader{}, appconfig.Reader{Sources: appconfig.SourceSet{"chat:1": true}})
	h := Handler(c, &Publications{Reader: svc}, nil, nil)
	list := rpc(t, h, c.BearerToken, "tools/list", nil).Body.String()
	for _, name := range []string{"get_telegram_message", "search_telegram_messages", "get_telegram_thread", "list_telegram_topics", "get_telegram_chat", "get_telegram_user"} {
		if !strings.Contains(list, name) {
			t.Fatal(name)
		}
	}
	call := func(name string, args map[string]any) string {
		return rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": name, "arguments": args}).Body.String()
	}
	msg := call("get_telegram_message", map[string]any{"source_id": "chat:1", "message_id": 7})
	if !strings.Contains(msg, "caption") || !strings.Contains(msg, "_trust") || strings.Contains(msg, "secret") {
		t.Fatal(msg)
	}
	limit := call("search_telegram_messages", map[string]any{"source_id": "chat:1", "query": "wait"})
	if !strings.Contains(limit, "telegram_reader_rate_limited") || !strings.Contains(limit, "retry_after") {
		t.Fatal(limit)
	}
	uri := "telegram-media://attachment/chat:1/7/document:2"
	hash := call("download_telegram_attachment", map[string]any{"source_id": "chat:1", "message_id": 7, "attachment_id": "document:2", "sha256_only": true})
	if !strings.Contains(hash, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad") || strings.Contains(hash, "YWJj") {
		t.Fatal(hash)
	}
	if !strings.Contains(call("read_telegram_messages", map[string]any{"source_id": "chat:1", "message_ids": []int{7}}), "caption") {
		t.Fatal("batch failed")
	}
	read := func(uri string) string {
		return rpc(t, h, c.BearerToken, "resources/read", map[string]any{"uri": uri}).Body.String()
	}
	for _, raw := range []string{uri, uri + "?offset=0"} {
		if body := read(raw); !strings.Contains(body, "YWJj") {
			t.Fatal(body)
		}
	}
	if body := read(strings.Replace(uri, "chat:1", "chat:2", 1)); strings.Contains(body, "YWJj") {
		t.Fatal(body)
	}
	h = Handler(c, &Publications{Reader: svc.Restricted(false, false)}, nil, nil)
	if strings.Contains(rpc(t, h, c.BearerToken, "tools/list", nil).Body.String(), "download_telegram_attachment") || strings.Contains(read(uri), "YWJj") {
		t.Fatal("media available")
	}
}
