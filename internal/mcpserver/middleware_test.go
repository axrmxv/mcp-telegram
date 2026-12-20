package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestLimits(t *testing.T) {
	c := serverConfig()
	c.CallsPerMinute = 2
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	h := requestLimits(c, limitCalls(c.CallsPerMinute, next))
	for _, bad := range []struct{ host, origin string }{{"evil.example", ""}, {"bridge.example.com", "https://evil.example"}} {
		r := httptest.NewRequest("POST", "https://"+bad.host+"/mcp", nil)
		r.Header.Set("Origin", bad.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	for i := range 3 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", c.BaseURL+"/mcp", nil))
		want := 200
		if i == 2 {
			want = 429
		}
		if w.Code != want {
			t.Fatal(w.Code)
		}
	}
	h = requestLimits(serverConfig(), next)
	r := httptest.NewRequest("POST", c.BaseURL+"/mcp", strings.NewReader(strings.Repeat("x", MaxBodyBytes+1)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
}

func TestWireUnicodePreservesOrRejects(t *testing.T) {
	for _, data := range []string{`{"text":"😀"}`, `{"text":"\ud83d\ude00"}`, `{"text":"literal \\ud800"}`, `{"text":"\ufffd"}`} {
		if !validJSONUnicode([]byte(data)) {
			t.Fatal("rejected valid text", data)
		}
	}
	for _, data := range []string{`{"text":"\ud800"}`, `{"text":"\udc00"}`, `{"text":"\ud800\u0061"}`, "{\"text\":\"\xff\"}"} {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(data))
		w := httptest.NewRecorder()
		strictBody(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("invalid text reached MCP decoder") })).ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
}
