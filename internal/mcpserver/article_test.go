package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
	"mcp-telegram/internal/telegram"
)

func TestArticleDeliveryOverMCP(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("a", 64)
	c.Channel = "-100123456"
	request := publication.ArticleRequest{
		PublicationID: "locus:agents:01",
		ArticleInput: publication.ArticleInput{
			Announcement: "Тестируем агента 🤖",
		},
	}
	var messages atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	releaseSend := sync.OnceFunc(func() { close(release) })
	defer releaseSend()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.telegram.org":
			if messages.Add(1) == 1 {
				close(started)
			}
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				return nil, errors.New("concurrent request did not return")
			}
			var body struct {
				Text     string
				ChatID   string `json:"chat_id"`
				Entities []struct{ Type, URL string }
			}
			if !strings.HasSuffix(r.URL.Path, "/sendMessage") || json.NewDecoder(r.Body).Decode(&body) != nil || body.ChatID != c.Channel ||
				body.Text != request.Announcement || body.Entities != nil {
				return nil, errors.New("unexpected Telegram announcement")
			}
			return response(200, `{"ok":true,"result":{"message_id":17,"chat":{"id":-100123456,"type":"channel"}}}`), nil
		default:
			return nil, errors.New("unexpected external service")
		}
	})}
	db := filepath.Join(t.TempDir(), "publications.sqlite3")
	start := func() (http.Handler, func()) {
		t.Helper()
		s, err := sqlitejournal.Open(context.Background(), db, c.Channel)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		sender := telegram.New(client, "test-bot", c.Channel)
		digests := publication.NewPublisher(s, sender, 100)
		articles := publication.NewArticlePublisher(s, sender, c.Channel, 100)
		stop := sync.OnceFunc(func() {
			digests.Close()
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		return Handler(c, &Publications{Digests: digests, Articles: articles}, s.Ping, nil), stop
	}
	h, stop := start()
	call := func(name string, args any) *httptest.ResponseRecorder {
		return rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	parseStatus := func(w *httptest.ResponseRecorder) publication.ArticleStatus {
		t.Helper()
		var envelope struct {
			Result struct{ StructuredContent publication.ArticleStatus }
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.Result.StructuredContent.PublicationID != request.PublicationID {
			t.Fatal("missing article status", w.Code, w.Body.String())
		}
		return envelope.Result.StructuredContent
	}
	if w := rpc(t, h, "invalid", "tools/call", map[string]any{"name": "publish_publication", "arguments": request}); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated publication: %d", w.Code)
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- call("publish_publication", request) }()
	select {
	case <-started:
	case w := <-first:
		t.Fatal("post delivery never started", w.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Telegram")
	}
	if inFlight := parseStatus(call("publish_publication", request)); inFlight.Status != publication.ArticlePublishing {
		t.Fatal("concurrent request did not see the in-flight attempt", inFlight)
	}
	releaseSend()
	receipt := parseStatus(<-first)
	if receipt.Status != publication.ArticlePublished || receipt.ArticleURL != "" || receipt.ArticlePath != "" || receipt.ChatID != c.Channel || receipt.MessageID != 17 || receipt.NextAction != "none" {
		t.Fatal("invalid receipt", receipt)
	}
	stop()
	h, stop = start()
	statusArgs := map[string]string{"publication_id": request.PublicationID}
	for _, result := range []*httptest.ResponseRecorder{call("get_publication_status", statusArgs), call("publish_publication", request)} {
		if got := parseStatus(result); !reflect.DeepEqual(got, receipt) {
			t.Fatalf("restarted receipt = %+v, want %+v", got, receipt)
		}
	}
	other := request
	other.Announcement += "!"
	if w := call("publish_publication", other); !strings.Contains(w.Body.String(), "publication_conflict") {
		t.Fatal("changed article with same ID accepted", w.Body.String())
	}
	stop()
	if messages.Load() != 1 {
		t.Fatal("unexpected send count", messages.Load())
	}
}
