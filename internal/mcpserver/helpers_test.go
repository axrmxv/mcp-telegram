package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

func signer(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "test", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	return key, string(data)
}

func claims() jwt.MapClaims {
	c := config()
	return jwt.MapClaims{"iss": c.Issuer, "aud": c.ResourceURL, "sub": c.Subject, "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(), "scope": "digest:publish"}
}

func sign(t *testing.T, key *rsa.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "test"
	raw, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func rpc(t *testing.T, h http.Handler, token, method string, params any) *httptest.ResponseRecorder {
	t.Helper()
	return rpcAt(t, h, "https://bridge.example.com/mcp", token, method, params)
}

func rpcAt(t *testing.T, h http.Handler, target, token, method string, params any) *httptest.ResponseRecorder {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	r := httptest.NewRequest("POST", target, strings.NewReader(string(data)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-06-18")
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func config() AuthConfig {
	return AuthConfig{Issuer: "https://idp.example.com/", JWKSURL: "https://idp.example.com/jwks", ResourceURL: "https://bridge.example.com/mcp", Subject: "owner"}
}

func serverConfig() Config {
	return Config{AuthMode: appconfig.AuthOAuth, BaseURL: "https://bridge.example.com", Issuer: config().Issuer, Scope: "digest:publish", CallsPerMinute: 600}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

type senderFunc func(context.Context, string) (int64, error)

func (f senderFunc) Send(ctx context.Context, text string) (int64, error) { return f(ctx, text) }

func digest() publication.Digest {
	return publication.Digest{PublicationID: "edition:2026-10-02", PublicationDate: "2026-10-02", Text: "Дайджест\nhttps://go.dev/"}
}

func testStore(t *testing.T) *sqlitejournal.Store {
	t.Helper()
	s, err := sqlitejournal.Open(context.Background(), filepath.Join(t.TempDir(), "publications.sqlite3"), "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func publisher(t *testing.T, s *sqlitejournal.Store, f senderFunc) *publication.Publisher {
	t.Helper()
	p := publication.NewPublisher(s, f, 100)
	t.Cleanup(p.Close)
	return p
}
