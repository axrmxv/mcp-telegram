package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	appconfig "mcp-telegram/internal/config"
)

func TestOnlyAuthorizedRequestsConsumeQuota(t *testing.T) {
	key, jwks := signer(t)
	v := NewVerifier(config(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(200, jwks), nil
	})})
	for _, mode := range []appconfig.AuthMode{appconfig.AuthBearer, appconfig.AuthOAuth} {
		t.Run(string(mode), func(t *testing.T) {
			c := serverConfig()
			c.AuthMode = mode
			c.CallsPerMinute = 1
			c.BearerToken = strings.Repeat("a", 64)
			h := Handler(c, nil, nil, v.Verify)
			call := func(token string, want int) {
				t.Helper()
				w := rpc(t, h, token, "tools/list", map[string]any{})
				if w.Code != want {
					t.Fatalf("got %d, want %d", w.Code, want)
				}
				if want == 429 && w.Header().Get("Retry-After") == "" {
					t.Fatal("missing retry interval")
				}
			}
			call("invalid", 401)
			token := c.BearerToken
			if mode == appconfig.AuthOAuth {
				wrongScope := claims()
				wrongScope["scope"] = "read"
				call(sign(t, key, wrongScope), 403)
				token = sign(t, key, claims())
			}
			call(token, 200)
			call("invalid", 401)
			call(token, 429)
		})
	}
}

func TestMissingHandlerConfigurationFailsClosed(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BaseURL = "https://["
	h := Handler(c, nil, nil, nil)
	for _, path := range []string{"/mcp", "/healthz"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost"+path, nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatal(path, w.Code)
		}
	}
}

func TestStreamableHTTPContract(t *testing.T) {
	key, jwks := signer(t)
	token := sign(t, key, claims())
	v := NewVerifier(config(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(200, jwks), nil })})
	s := testStore(t)
	calls := 0
	p := publisher(t, s, func(context.Context, string) (int64, error) { calls++; return 17, nil })
	h := Handler(serverConfig(), &Publications{Digests: p}, s.Ping, v.Verify)
	w := rpc(t, h, "invalid", "tools/list", map[string]any{})
	if w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), "oauth-protected-resource/mcp") {
		t.Fatal(w.Code, w.Body.String())
	}
	for path, want := range map[string]string{"/healthz": `"status":"ok"`, "/.well-known/oauth-protected-resource/mcp": config().ResourceURL} {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "https://bridge.example.com"+path, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w = rpc(t, h, token, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "local-test", "version": "1"}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "mcp-telegram") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = rpc(t, h, token, "tools/list", map[string]any{})
	var listing struct {
		Result struct {
			Tools []struct {
				Name         string
				InputSchema  struct{ Properties map[string]any }
				OutputSchema struct{ Properties map[string]any }
				Annotations  struct {
					ReadOnlyHint  bool
					OpenWorldHint *bool
				}
				Meta map[string]any `json:"_meta"`
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Result.Tools) != 4 {
		t.Fatal(w.Body.String())
	}
	for _, tool := range listing.Result.Tools {
		if tool.Name == "publish_digest" && (tool.Annotations.ReadOnlyHint || len(tool.InputSchema.Properties) != 5 || tool.InputSchema.Properties["message_thread_id"] == nil || tool.InputSchema.Properties["target_chat_id"] == nil || tool.Meta["securitySchemes"] == nil) {
			t.Fatal(w.Body.String())
		}
		if tool.Name == "publish_publication" {
			if tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint || tool.Meta["securitySchemes"] == nil {
				t.Fatal("invalid article publishing metadata", w.Body.String())
			}
			if tool.InputSchema.Properties["target_chat_id"] == nil || tool.InputSchema.Properties["message_thread_id"] == nil || tool.InputSchema.Properties["media"] == nil || tool.InputSchema.Properties["publication_id"] == nil || tool.OutputSchema.Properties["message_id"] == nil {
				t.Fatal("invalid article publishing schemas", w.Body.String())
			}
		}
		if tool.Name == "preview_publication" {
			if !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint || tool.Meta["securitySchemes"] == nil {
				t.Fatal("invalid preview metadata", w.Body.String())
			}
			if tool.InputSchema.Properties["target_chat_id"] == nil || tool.InputSchema.Properties["message_thread_id"] == nil || tool.InputSchema.Properties["media"] == nil || tool.OutputSchema.Properties["target_chat_id"] == nil || tool.OutputSchema.Properties["message_thread_id"] == nil || tool.OutputSchema.Properties["chat_id"] == nil {
				t.Fatal("invalid preview schemas", w.Body.String())
			}
		}
	}
	args := map[string]any{"name": "publish_digest", "arguments": digest()}
	for range 2 {
		w = rpc(t, h, token, "tools/call", args)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"published"`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatal("duplicate MCP send")
	}
	w = rpc(t, h, token, "tools/call", map[string]any{"name": "get_publication_status", "arguments": map[string]string{"publication_id": digest().PublicationID}})
	if !strings.Contains(w.Body.String(), `"message_id":17`) {
		t.Fatal(w.Body.String())
	}
	d := digest()
	d.Text += "changed"
	w = rpc(t, h, token, "tools/call", map[string]any{"name": "publish_digest", "arguments": d})
	if !strings.Contains(w.Body.String(), "publication_conflict") {
		t.Fatal(w.Body.String())
	}
	c := claims()
	c["scope"] = "read"
	w = rpc(t, h, sign(t, key, c), "tools/list", map[string]any{})
	if w.Code != 403 {
		t.Fatal("missing scope accepted", w.Code)
	}
	if calls != 1 {
		t.Fatal("unauthorized send")
	}
	// Unknown Content-Length (chunked HTTP) must still be bounded by the application.
	r := httptest.NewRequest("POST", config().ResourceURL, strings.NewReader(strings.Repeat("x", MaxBodyBytes+1)))
	r.ContentLength = -1
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatal("chunked limit", w.Code, w.Body.String())
	}
}

func TestPreviewPublicationOverMCP(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("a", 64)
	c.Channel = "-100987654"
	// No publisher, journal, or network client is available to this handler.
	h := Handler(c, nil, nil, nil)
	args := map[string]string{
		"announcement": "Тестируем AI-агента 🤖",
	}
	call := func(token string) *httptest.ResponseRecorder {
		t.Helper()
		return rpc(t, h, token, "tools/call", map[string]any{"name": "preview_publication", "arguments": args})
	}
	if w := call("wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("preview without valid bearer: %d", w.Code)
	}
	w := call(c.BearerToken)
	var envelope struct {
		Result struct {
			Content           []struct{ Type, Text string }
			StructuredContent map[string]any
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"chat_id":      c.Channel,
		"announcement": args["announcement"],
	}
	if w.Code != http.StatusOK || !reflect.DeepEqual(envelope.Result.StructuredContent, want) {
		t.Fatalf("unexpected preview: %d %s", w.Code, w.Body)
	}
	content := envelope.Result.Content
	var text map[string]any
	if len(content) != 1 || content[0].Type != "text" || json.Unmarshal([]byte(content[0].Text), &text) != nil || !reflect.DeepEqual(text, want) {
		t.Fatal("missing preview for text-only clients", w.Body.String())
	}
	args["chat_id"] = "-100111111"
	if w := call(c.BearerToken); !strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatal("caller-selected channel accepted", w.Body.String())
	}
	delete(args, "chat_id")
	args["announcement"] = " "
	if w := call(c.BearerToken); !strings.Contains(w.Body.String(), `"isError":true`) || !strings.Contains(w.Body.String(), "invalid_announcement") || strings.Contains(w.Body.String(), "Проверяем вызовы") {
		t.Fatal("invalid article preview", w.Body.String())
	}
}

func TestStaticBearerStreamableHTTPContract(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BaseURL = "http://127.0.0.1:8000"
	c.BearerToken = strings.Repeat("a", 64)
	s := testStore(t)
	calls := 0
	p := publisher(t, s, func(context.Context, string) (int64, error) { calls++; return 17, nil })
	// No OAuth verifier/IdP is needed even if old OAuth fields remain configured.
	h := Handler(c, &Publications{Digests: p}, s.Ping, nil)
	request := func(token, method string, params any) *httptest.ResponseRecorder {
		return rpcAt(t, h, c.BaseURL+"/mcp", token, method, params)
	}
	for _, token := range []string{"", "wrong-token"} {
		for _, method := range []string{"initialize", "tools/list", "tools/call"} {
			w := request(token, method, map[string]any{"name": "publish_digest", "arguments": digest()})
			if w.Code != http.StatusUnauthorized || strings.Contains(w.Header().Get("WWW-Authenticate"), "resource_metadata") {
				t.Fatal("unauthenticated MCP call accepted", method, w.Code)
			}
		}
	}
	if calls != 0 {
		t.Fatal("unauthorized delivery")
	}
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", c.BaseURL+path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatal("static bearer mode advertised OAuth", w.Code)
		}
	}
	w := request(c.BearerToken, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "local-test", "version": "1"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "mcp-telegram") {
		t.Fatal("initialization failed", w.Code, w.Body.String())
	}
	w = request(c.BearerToken, "tools/list", map[string]any{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "publish_digest") || !strings.Contains(w.Body.String(), "get_publication_status") || strings.Contains(w.Body.String(), "securitySchemes") {
		t.Fatal("invalid tool listing", w.Code, w.Body.String())
	}
	for range 2 {
		w = request(c.BearerToken, "tools/call", map[string]any{"name": "publish_digest", "arguments": digest()})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"published"`) {
			t.Fatal("publication failed", w.Code, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatal("duplicate delivery", calls)
	}
	w = request(c.BearerToken, "tools/call", map[string]any{"name": "get_publication_status", "arguments": map[string]string{"publication_id": digest().PublicationID}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"message_id":17`) || strings.Contains(w.Body.String(), c.BearerToken) {
		t.Fatal("invalid status response", w.Code)
	}
}
