package config

import (
	"strings"
	"testing"
)

func TestExpandedOptions(t *testing.T) {
	env := validEnvironment()
	env["TELEGRAM_WRITE_TARGETS"] = `[{"id":"chat:5","name":"Board","type":"group"}]`
	delete(env, "TELEGRAM_CHANNEL_ID")
	env["AUTH_MODE"] = "bearer"
	env["MCP_READ_BEARER_TOKEN"] = strings.Repeat("a", 32)
	env["MCP_WRITE_BEARER_TOKEN"] = strings.Repeat("b", 32)
	env["TELEGRAM_READER_SOURCES"] = "user:10,chat:23"
	env["TELEGRAM_READER_ALLOW_DM"] = "true"
	c, e := parseEnvironment(env)
	if e != nil || !c.Access.Split || !c.Reader.Sources.Allows("user:10") || c.Reader.Sources.Allows("user:777000") || c.Reader.AllowPhone || !c.Actions["publish"] || c.Actions["edit"] || c.VoiceEnabled || c.MaxBodyBytes != 262144 {
		t.Fatal(e)
	}
	for key, value := range map[string]string{"MCP_BEARER_TOKEN": strings.Repeat("c", 32), "MCP_WRITE_BEARER_TOKEN": env["MCP_READ_BEARER_TOKEN"], "TELEGRAM_READER_SOURCES": "user:777000", "TELEGRAM_CHANNEL_ID": "chat:6", "TELEGRAM_WRITE_ACTIONS": "publish,unknown", "TELEGRAM_VOICE_TRANSCRIPTION_ENABLED": "true", "MCP_READ_TIMEOUT_SECONDS": "0", "TELEGRAM_READER_ALLOW_DM": "false"} {
		old, ok := env[key]
		env[key] = value
		if _, e = parseEnvironment(env); e == nil {
			t.Error(key)
		}
		if ok {
			env[key] = old
		} else {
			delete(env, key)
		}
	}
}
func TestSplitOAuthConfig(t *testing.T) {
	env := validEnvironment()
	env["OAUTH_READ_SCOPE"] = "read"
	env["OAUTH_WRITE_SCOPE"] = "write"
	env["OAUTH_ALLOWED_SUBJECTS"] = "operator,reader"
	if _, e := parseEnvironment(env); e == nil {
		t.Fatal("ambiguous subjects")
	}
	delete(env, "OAUTH_ALLOWED_SUBJECT")
	c, e := parseEnvironment(env)
	if e != nil || !c.Access.Split || len(c.Access.Subjects) != 2 {
		t.Fatal(e)
	}
	env["OAUTH_MEDIA_SCOPE"] = "write"
	if _, e = parseEnvironment(env); e == nil {
		t.Fatal("overlapping scopes")
	}
}
