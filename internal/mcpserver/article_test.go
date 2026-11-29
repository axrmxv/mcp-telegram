package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
	"mcp-telegram/internal/telegram"
	"mcp-telegram/internal/telegraph"
)

func TestArticleDeliveryOverMCP(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("a", 64)
	c.Channel = "-100123456"
	const pageURL = "https://telegra.ph/AI-agents-11-29"
	request := publication.ArticleRequest{
		PublicationID: "locus:agents:01",
		ArticleInput: publication.ArticleInput{
			Title: "AI agents", ArticleText: "Model evaluation", Announcement: "Тестируем агента 🤖",
		},
	}
	var pages, messages atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	releasePage := sync.OnceFunc(func() { close(release) })
	defer releasePage()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.telegra.ph":
			if pages.Add(1) == 1 {
				close(started)
			}
			if r.URL.Path != "/createPage" || r.FormValue("title") != request.Title || r.FormValue("content") != `[{"tag":"p","children":["Model evaluation"]}]` {
				return nil, errors.New("unexpected Telegraph request")
			}
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				return nil, errors.New("concurrent request did not return")
			}
			return response(200, `{"ok":true,"result":{"path":"AI-agents-11-29","url":"`+pageURL+`"}}`), nil
		case "api.telegram.org":
			messages.Add(1)
			var body struct {
				Text     string
				ChatID   string `json:"chat_id"`
				Entities []struct{ Type, URL string }
			}
			if !strings.HasSuffix(r.URL.Path, "/sendMessage") || json.NewDecoder(r.Body).Decode(&body) != nil || body.ChatID != c.Channel ||
				body.Text != request.Announcement+"\n\nЧитать статью" || len(body.Entities) != 1 || body.Entities[0].Type != "text_link" || body.Entities[0].URL != pageURL {
				return nil, errors.New("unexpected Telegram announcement")
			}
			return response(200, `{"ok":true,"result":{"message_id":17,"chat":{"id":-100123456,"type":"channel"}}}`), nil
		default:
			return nil, errors.New("unexpected external service")
		}
	})}
	db := filepath.Join(t.TempDir(), "publications.sqlite3")
	start := func(creator publication.PageCreator) (http.Handler, func()) {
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
		articles := publication.NewArticlePublisher(s, creator, sender, c.Channel, 100)
		stop := sync.OnceFunc(func() {
			digests.Close()
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		return Handler(c, &Publications{Digests: digests, Articles: articles}, s.Ping, nil), stop
	}
	creator := telegraph.New(client, "test-page-token")
	h, stop := start(creator)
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
		t.Fatal("page creation never started", w.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Telegraph")
	}
	if inFlight := parseStatus(call("publish_publication", request)); inFlight.Status != publication.ArticlePublishing {
		t.Fatal("concurrent request did not see the in-flight attempt", inFlight)
	}
	releasePage()
	receipt := parseStatus(<-first)
	if receipt.Status != publication.ArticlePublished || receipt.ArticleURL != pageURL || receipt.ArticlePath != "AI-agents-11-29" || receipt.ChatID != c.Channel || receipt.MessageID != 17 || receipt.NextAction != "none" {
		t.Fatal("invalid receipt", receipt)
	}
	stop()
	h, stop = start(creator)
	statusArgs := map[string]string{"publication_id": request.PublicationID}
	for _, result := range []*httptest.ResponseRecorder{call("get_publication_status", statusArgs), call("publish_publication", request)} {
		if got := parseStatus(result); got != receipt {
			t.Fatalf("restarted receipt = %+v, want %+v", got, receipt)
		}
	}
	other := request
	other.Announcement += "!"
	if w := call("publish_publication", other); !strings.Contains(w.Body.String(), "publication_conflict") {
		t.Fatal("changed article with same ID accepted", w.Body.String())
	}
	stop()
	h, _ = start(nil)
	if got := parseStatus(call("get_publication_status", statusArgs)); got != receipt {
		t.Fatal("saved receipt unavailable without Telegraph token", got)
	}
	other.PublicationID += ":disabled"
	if w := call("publish_publication", other); !strings.Contains(w.Body.String(), "article_publishing_not_configured") {
		t.Fatal("missing configuration accepted", w.Body.String())
	}
	if w := call("get_publication_status", map[string]string{"publication_id": other.PublicationID}); !strings.Contains(w.Body.String(), "publication_not_found") {
		t.Fatal("disabled publication reserved the ID", w.Body.String())
	}
	if pages.Load() != 1 || messages.Load() != 1 {
		t.Fatalf("createPage = %d, sendMessage = %d", pages.Load(), messages.Load())
	}
}
