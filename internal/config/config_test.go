package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validEnvironment() map[string]string {
	return map[string]string{
		"TELEGRAM_BOT_TOKEN":    "synthetic-token-for-local-tests",
		"TELEGRAM_CHANNEL_ID":   "-100123456",
		"PUBLIC_BASE_URL":       "https://bridge.example.com",
		"OAUTH_ISSUER":          "https://idp.example.com/",
		"OAUTH_JWKS_URL":        "https://idp.example.com/jwks",
		"OAUTH_ALLOWED_SUBJECT": "owner",
	}
}

func parseEnvironment(values map[string]string) (Config, error) {
	return parse(func(key string) (string, bool) { value, ok := values[key]; return value, ok })
}

func TestOptionalTelegraphToken(t *testing.T) {
	values := validEnvironment()
	for _, token := range []string{"", "synthetic-telegraph-access-token"} {
		values["TELEGRAPH_ACCESS_TOKEN"] = token
		c, err := parseEnvironment(values)
		if err != nil || c.TelegraphToken != token {
			t.Fatal("incorrect Telegraph configuration")
		}
	}
}

func TestTokensAndEmptyURLFragments(t *testing.T) {
	values := validEnvironment()
	values["TELEGRAM_BOT_TOKEN"] = "123456789:abcDEF_123456789-test"
	if _, err := parseEnvironment(values); err != nil {
		t.Fatal("valid token rejected")
	}
	for _, field := range []string{"TELEGRAM_BOT_TOKEN", "TELEGRAPH_ACCESS_TOKEN"} {
		t.Run(field, func(t *testing.T) {
			bad := []string{"REPLACE_WITH_BOT_TOKEN", "REPLACE_WITH_TELEGRAPH_ACCESS_TOKEN", "synthetic-token-for-test ", "synthetic-token-for\ntest"}
			if field == "TELEGRAM_BOT_TOKEN" {
				for _, sep := range []string{"?", "#", "/", "%2F", "\\"} {
					bad = append(bad, "synthetic-token-for"+sep+"tests")
				}
			}
			for i, value := range bad {
				values := validEnvironment()
				values[field] = value
				if _, err := parseEnvironment(values); err != ErrInvalid {
					t.Fatal("invalid token accepted or unsafe error", i)
				}
			}
		})
	}
	for _, field := range []string{"PUBLIC_BASE_URL", "OAUTH_ISSUER", "OAUTH_JWKS_URL"} {
		values := validEnvironment()
		values[field] += "#"
		if _, err := parseEnvironment(values); err != ErrInvalid {
			t.Fatal("empty fragment accepted", field)
		}
	}
}

func TestValidation(t *testing.T) {
	valid, err := parseEnvironment(validEnvironment())
	if err != nil || valid.AuthMode != AuthOAuth || valid.PublicationsPerHour != 6 || valid.CallsPerMinute != 60 {
		t.Fatal(valid.CallsPerMinute, err)
	}
	for field, value := range map[string]string{
		"AUTH_MODE":             "none",
		"TELEGRAM_CHANNEL_ID":   "@arbitrary",
		"PUBLIC_BASE_URL":       "https://bridge.example.com/mcp",
		"OAUTH_ISSUER":          "https://user:secret@idp.example.com",
		"OAUTH_JWKS_URL":        "http://idp.example.com/jwks",
		"OAUTH_ALLOWED_SUBJECT": "",
		"OAUTH_SCOPE":           "write read",
		"CALLS_PER_MINUTE":      "0",
		"PUBLICATIONS_PER_HOUR": "not-a-number",
	} {
		t.Run(field, func(t *testing.T) {
			values := validEnvironment()
			values[field] = value
			_, err := parseEnvironment(values)
			if !errors.Is(err, ErrInvalid) || err.Error() != "invalid_configuration" {
				t.Fatal("unsafe or missing validation error")
			}
		})
	}
}

func TestLoadDoesNotMutateEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for key, value := range validEnvironment() {
		t.Setenv(key, value)
	}
	t.Setenv("AUTH_MODE", "oauth")
	t.Setenv("CALLS_PER_MINUTE", "7")
	// An explicitly present empty value must not be replaced by .env.
	t.Setenv("OAUTH_ALLOWED_SUBJECT", "")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("CALLS_PER_MINUTE=9\nOAUTH_ALLOWED_SUBJECT=file-owner\nMCP_TEST_FILE_ONLY=value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); !errors.Is(err, ErrInvalid) {
		t.Fatal("empty process value lost precedence")
	}
	t.Setenv("OAUTH_ALLOWED_SUBJECT", "owner")
	c, err := Load()
	if err != nil || c.CallsPerMinute != 7 {
		t.Fatal(c.CallsPerMinute, err)
	}
	if _, ok := os.LookupEnv("MCP_TEST_FILE_ONLY"); ok {
		t.Fatal(".env mutated process environment")
	}
}

func TestBearerConfiguration(t *testing.T) {
	base := func() map[string]string {
		return map[string]string{
			"AUTH_MODE": "bearer", "MCP_BEARER_TOKEN": strings.Repeat("a", 64),
			"TELEGRAM_BOT_TOKEN": "synthetic-telegram-bot-token-for-tests", "TELEGRAM_CHANNEL_ID": "-100123456",
			"PUBLIC_BASE_URL": "http://127.0.0.1:8000",
		}
	}
	for _, origin := range []string{"http://127.0.0.1:8000", "http://localhost:18000", "http://[::1]:8000", "https://bridge.example.com"} {
		t.Run(origin, func(t *testing.T) {
			values := base()
			values["PUBLIC_BASE_URL"] = origin
			// OAuth settings are not consulted in bearer mode.
			values["OAUTH_ISSUER"] = "unused"
			values["OAUTH_SCOPE"] = "unused scope"
			c, err := parseEnvironment(values)
			if err != nil || c.AuthMode != AuthBearer || c.BaseURL != origin {
				t.Fatal("valid bearer configuration rejected", err)
			}
		})
	}
	for _, tc := range []struct{ name, field, value string }{
		{"empty token", "MCP_BEARER_TOKEN", ""},
		{"short token", "MCP_BEARER_TOKEN", strings.Repeat("a", 31)},
		{"long token", "MCP_BEARER_TOKEN", strings.Repeat("a", 513)},
		{"whitespace", "MCP_BEARER_TOKEN", strings.Repeat("a", 32) + " "},
		{"control character", "MCP_BEARER_TOKEN", strings.Repeat("a", 32) + "\n"},
		{"non ASCII", "MCP_BEARER_TOKEN", strings.Repeat("я", 32)},
		{"bot token reused", "MCP_BEARER_TOKEN", "synthetic-telegram-bot-token-for-tests"},
		{"public HTTP", "PUBLIC_BASE_URL", "http://bridge.example.com"},
		{"LAN HTTP", "PUBLIC_BASE_URL", "http://192.168.1.10:8000"},
		{"loopback lookalike", "PUBLIC_BASE_URL", "http://localhost.example.com"},
		{"userinfo", "PUBLIC_BASE_URL", "http://user:password@localhost:8000"},
		{"path", "PUBLIC_BASE_URL", "http://localhost:8000/mcp"},
		{"query", "PUBLIC_BASE_URL", "http://localhost:8000?token=value"},
		{"fragment", "PUBLIC_BASE_URL", "http://localhost:8000#fragment"},
		{"invalid mode", "AUTH_MODE", "static"},
		{"empty mode", "AUTH_MODE", ""},
		{"no OAuth fallback", "AUTH_MODE", "oauth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := base()
			values[tc.field] = tc.value
			if _, err := parseEnvironment(values); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	values := validEnvironment()
	values["MCP_BEARER_TOKEN"] = strings.Repeat("a", 64)
	values["OAUTH_ALLOWED_SUBJECT"] = ""
	if _, err := parseEnvironment(values); !errors.Is(err, ErrInvalid) {
		t.Fatal("static token silently enabled fallback from OAuth")
	}
}
