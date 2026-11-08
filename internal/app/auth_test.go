package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp-telegram/internal/config"
)

func TestBearerModeAssemblyWithoutOAuthClient(t *testing.T) {
	c := testConfig(t)
	c.AuthMode = config.AuthBearer
	c.BearerToken = strings.Repeat("a", 64)
	c.Issuer, c.JWKSURL, c.Subject = "", "", ""
	c.BaseURL = "http://127.0.0.1:8000"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// No HTTP client or publication service is used during discovery. An
	// accidental OAuth/JWKS call or tool execution must fail this test.
	h := newMCPHandler(c, nil, func(context.Context) error { return nil }, nil)
	for _, supplied := range []string{"", "wrong", c.BearerToken} {
		r := httptest.NewRequest("POST", c.ResourceURL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Authorization", "Bearer "+supplied)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		want := 401
		if supplied == c.BearerToken {
			want = 200
		}
		if w.Code != want {
			t.Fatal("incorrect authentication wiring", w.Code)
		}
	}
}
