package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appconfig "mcp-telegram/internal/config"
)

func TestStreamableHTTPContract(t *testing.T) {
	key, jwks := signer(t)
	token := sign(t, key, claims())
	v := NewVerifier(config(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(200, jwks), nil })})
	s := testStore(t)
	calls := 0
	p := publisher(t, s, func(context.Context, string) (int64, error) { calls++; return 17, nil })
	h := Handler(serverConfig(), p, s.Ping, v.Verify)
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
				Name        string
				InputSchema struct{ Properties map[string]any }
				Annotations struct{ ReadOnlyHint bool }
				Meta        map[string]any `json:"_meta"`
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Result.Tools) != 2 {
		t.Fatal(w.Body.String())
	}
	for _, tool := range listing.Result.Tools {
		if tool.Name == "publish_digest" && (tool.Annotations.ReadOnlyHint || len(tool.InputSchema.Properties) != 3 || tool.Meta["securitySchemes"] == nil) {
			t.Fatal(w.Body.String())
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

func TestStaticBearerStreamableHTTPContract(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BaseURL = "http://127.0.0.1:8000"
	c.BearerToken = strings.Repeat("a", 64)
	s := testStore(t)
	calls := 0
	p := publisher(t, s, func(context.Context, string) (int64, error) { calls++; return 17, nil })
	// No OAuth verifier/IdP is needed even if old OAuth fields remain configured.
	h := Handler(c, p, s.Ping, nil)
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
