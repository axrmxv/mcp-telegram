package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaticBearerAuthentication(t *testing.T) {
	token := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name    string
		headers []string
		query   string
		want    int
	}{
		{"valid", []string{"Bearer " + token}, "", 204},
		{"case insensitive scheme", []string{"bearer " + token}, "", 204},
		{"missing", nil, "", 401},
		{"empty", []string{"Bearer "}, "", 401},
		{"wrong", []string{"Bearer " + strings.Repeat("b", 64)}, "", 401},
		{"prefix", []string{"Bearer " + token[:32]}, "", 401},
		{"suffix", []string{"Bearer " + token + "extra"}, "", 401},
		{"basic", []string{"Basic " + token}, "", 401},
		{"extra field", []string{"Bearer " + token + " extra"}, "", 401},
		{"duplicate headers", []string{"Bearer " + token, "Bearer " + token}, "", 401},
		{"combined headers", []string{"Bearer " + token + ", Bearer " + token}, "", 401},
		{"query only", nil, "?access_token=" + token, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := requireStaticBearer(token, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusNoContent)
			}))
			r := httptest.NewRequest("POST", "http://127.0.0.1:8000/mcp"+tc.query, nil)
			for _, value := range tc.headers {
				r.Header.Add("Authorization", value)
			}
			// A cookie is not an alternative authentication channel.
			r.AddCookie(&http.Cookie{Name: "access_token", Value: token})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || (calls > 0) != (tc.want == 204) {
				t.Fatal("unexpected authentication result", w.Code, calls)
			}
			challenge := w.Header().Get("WWW-Authenticate")
			if tc.want == 401 && challenge != `Bearer realm="mcp-telegram"` {
				t.Fatal("missing static bearer challenge")
			}
			if strings.Contains(w.Body.String()+challenge, token) || strings.Contains(challenge, "resource_metadata") {
				t.Fatal("secret or OAuth metadata exposed")
			}
		})
	}
}

func TestStaticBearerRotationAndEmptyConfiguration(t *testing.T) {
	old, replacement := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, configured := range []string{old, replacement, ""} {
		h := requireStaticBearer(configured, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		for _, supplied := range []string{old, replacement, ""} {
			r := httptest.NewRequest("POST", "/mcp", nil)
			r.Header.Set("Authorization", "Bearer "+supplied)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			want := http.StatusUnauthorized
			if configured != "" && configured == supplied {
				want = http.StatusNoContent
			}
			if w.Code != want {
				t.Fatal("empty or replaced credential accepted", w.Code)
			}
		}
	}
}
