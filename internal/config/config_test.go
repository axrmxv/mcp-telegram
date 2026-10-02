package config

import (
	"errors"
	"os"
	"path/filepath"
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

func TestValidation(t *testing.T) {
	valid, err := parseEnvironment(validEnvironment())
	if err != nil || valid.PublicationsPerHour != 6 || valid.CallsPerMinute != 60 {
		t.Fatal(valid.CallsPerMinute, err)
	}
	for field, value := range map[string]string{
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
