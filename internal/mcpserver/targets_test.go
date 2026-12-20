package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
	"mcp-telegram/internal/telegram"
)

func TestTargetSelectionAndMediaOverMCP(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("x", 64)
	targets, err := publication.ParseTargets(`[{"id":"channel:8","name":"Forum","type":"supergroup","topics":[42]},{"id":"chat:9","name":"Group","type":"group"}]`, "chat:9")
	if err != nil {
		t.Fatal(err)
	}
	c.Channel = targets.DefaultChatID()
	db, err := sqlitejournal.OpenTargets(t.Context(), filepath.Join(t.TempDir(), "routes.db"), targets, "42:local")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var in struct {
			ChatID   string `json:"chat_id"`
			ThreadID int64  `json:"message_thread_id"`
			Media    []struct{ Type, Media string }
		}
		if !strings.HasSuffix(r.URL.Path, "/sendMediaGroup") || json.NewDecoder(r.Body).Decode(&in) != nil || in.ChatID != "-1000000000008" || in.ThreadID != 42 || len(in.Media) != 2 || in.Media[0].Media != "first" || in.Media[1].Media != "second" {
			t.Errorf("wrong route or media %#v", in)
			return nil, errors.New("bad payload")
		}
		body := `{"ok":true,"result":[
   {"message_id":901,"media_group_id":"album","chat":{"id":-1000000000008,"type":"supergroup"},"is_topic_message":true,"message_thread_id":42,"photo":[{"file_id":"first"}]},
   {"message_id":902,"media_group_id":"album","chat":{"id":-1000000000008,"type":"supergroup"},"is_topic_message":true,"message_thread_id":42,"photo":[{"file_id":"second"}]}]}`
		if calls.Add(1) == 2 {
			body = strings.Replace(body, `"message_thread_id":42`, `"message_thread_id":43`, 1)
		}
		return response(200, body), nil
	})}
	sender := telegram.New(client, "42:local", c.Channel)
	a := publication.NewArticlePublisher(db, sender, c.Channel, 100)
	a.SetTargets(targets)
	ops := &operations.Service{Targets: targets, Journal: db, Actions: map[string]bool{"delete": true}, Client: sender}
	h := Handler(c, &Publications{Articles: a, Targets: targets, Operations: ops}, db.Ping, nil)
	call := func(tool string, args any) string {
		return rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": tool, "arguments": args}).Body.String()
	}
	if result := call("list_telegram_targets", struct{}{}); !strings.Contains(result, `"chat_id":-1000000000008`) || !strings.Contains(result, `"topics":[42]`) || !strings.Contains(result, `"default":true`) {
		t.Fatal(result)
	}
	for _, bad := range []map[string]any{
		{"announcement": "invalid", "target_chat_id": ""},
		{"announcement": "invalid", "message_thread_id": 0},
	} {
		if result := call("preview_publication", bad); !strings.Contains(result, "target_not_allowed") {
			t.Fatal(result)
		}
		bad["publication_id"] = "bad"
		if result := call("publish_publication", bad); !strings.Contains(result, "target_not_allowed") {
			t.Fatal(result)
		}
	}
	args := map[string]any{"announcement": "Album", "target_chat_id": "channel:8", "message_thread_id": 43, "media": []publication.MediaItem{{Type: "photo", FileID: "first"}, {Type: "photo", FileID: "second"}}}
	if result := call("preview_publication", args); !strings.Contains(result, "target_not_allowed") {
		t.Fatal(result)
	}
	args["message_thread_id"] = 42
	if result := call("preview_publication", args); !strings.Contains(result, `"chat_id":"-1000000000008"`) || !strings.Contains(result, `"message_thread_id":42`) || calls.Load() != 0 {
		t.Fatal(result)
	}
	args["publication_id"] = "album"
	for range 2 {
		if result := call("publish_publication", args); !strings.Contains(result, `"message_ids":[901,902]`) || !strings.Contains(result, `"status":"published"`) {
			t.Fatal(result)
		}
	}
	if result := call("list_telegram_publications", map[string]any{"target_chat_id": "channel:8", "status": "published"}); !strings.Contains(result, `"message_ids":[901,902]`) || strings.Contains(result, "Album") {
		t.Fatal(result)
	}
	if result := call("manage_telegram_message", map[string]any{"operation_id": "deny", "action": "delete", "publication_id": "album", "message_ids": []int{902}}); !strings.Contains(result, "confirm_exact_message_ids") {
		t.Fatal(result)
	}
	args["publication_id"] = "wrong-thread"
	for range 2 {
		if result := call("publish_publication", args); !strings.Contains(result, `"status":"needs_review"`) || !strings.Contains(result, `"message_ids":[902]`) {
			t.Fatal(result)
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	in := publication.ArticleRequest{PublicationID: "canceled", ArticleInput: publication.ArticleInput{Announcement: "canceled", TargetChatID: "channel:8", MessageThreadID: 42}}
	if _, err := a.PublishArticle(canceled, in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := a.ArticleStatus(t.Context(), in.PublicationID); !errors.Is(err, publication.Code("publication_not_found")) {
		t.Fatal(err)
	}
}

func TestRoutedCancellationAndStatusAfterRevocation(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("x", 64)
	catalog, err := publication.ParseTargets(`[{"id":"channel:8","name":"Forum","type":"supergroup","topics":[42]},{"id":"chat:9","name":"Group","type":"group"}]`, "chat:9")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db, err := sqlitejournal.OpenTargets(ctx, filepath.Join(t.TempDir(), "routes.db"), catalog, "42:local")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		route, ok := publication.RouteFromContext(r.Context())
		if !ok || route.MessageThreadID != 42 || route.ChatID != "-1000000000008" {
			t.Errorf("route %#v", route)
		}
		cancel()
		return nil, context.Canceled
	})}
	sender := telegram.New(client, "42:local", catalog.DefaultChatID())
	a := publication.NewArticlePublisher(db, sender, catalog.DefaultChatID(), 100)
	a.SetTargets(catalog)
	d := publication.NewPublisher(db, sender, 100)
	d.SetTargets(catalog)
	defer d.Close()
	in := publication.ArticleRequest{PublicationID: "canceled", ArticleInput: publication.ArticleInput{Announcement: "post", TargetChatID: "channel:8", MessageThreadID: 42}}
	in.Media = []publication.MediaItem{{Type: "document", FileID: "file"}}
	if _, err := a.PublishArticle(canceled, in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if status, err := a.PublishArticle(ctx, in); err != nil || status.Status != publication.ArticleNeedsReview || calls.Load() != 1 {
		t.Fatal(status, err)
	}
	dig := digest()
	dig.TargetChatID = in.TargetChatID
	dig.MessageThreadID = in.MessageThreadID
	if _, err := db.Create(ctx, dig, []string{dig.Text}, 100); err != nil {
		t.Fatal(err)
	}
	if err := db.Stop(ctx, dig.PublicationID); err != nil {
		t.Fatal(err)
	}
	revoked, err := publication.ParseTargets(`[{"id":"channel:8","name":"Forum","type":"supergroup","topics":[43]}]`, "")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(c, &Publications{Articles: a, Digests: d, Targets: revoked}, db.Ping, nil)
	for _, id := range []string{in.PublicationID, dig.PublicationID} {
		w := rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": "get_publication_status", "arguments": map[string]string{"publication_id": id}})
		if !strings.Contains(w.Body.String(), "target_not_allowed") || strings.Contains(w.Body.String(), "chat_id") {
			t.Fatal(w.Body.String())
		}
	}
}
