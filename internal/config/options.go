package config

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"mcp-telegram/internal/publication"
)

var dmPattern = regexp.MustCompile("\\Auser:[1-9][0-9]{0,15}$")

type Access struct {
	TranscribeScope                                                string
	Transcribe                                                     bool
	Split                                                          bool
	ReadToken, WriteToken                                          string
	ReadScope, WriteScope, MediaScope, SensitiveScope, ManageScope string
	Subjects                                                       []string
	Media, Sensitive, Manage                                       bool
}

type Options struct {
	Access                                                Access
	Actions                                               map[string]bool
	APIBaseURL, MediaRoot                                 string
	MaxBodyBytes, ReadTimeout, UploadTimeout, InlineBytes int
	VoiceEnabled                                          bool
	VoiceEndpoint, VoiceKey, VoiceModel                   string
	VoiceMaxBytes, VoiceRetentionHours, VoiceCallsPerHour int
}

func (c Config) validToken(s string) bool {
	return len(s) >= 32 && len(s) <= 512 && bearerPattern.MatchString(s) && s != c.BotToken
}

type envFunc func(string, string) string

func (c *Config) loadOptions(env envFunc) error {
	targets := env("TELEGRAM_WRITE_TARGETS", "")
	if targets == "" && !channelPattern.MatchString(c.Channel) {
		return ErrInvalid
	}
	t, err := publication.ParseTargets(targets, c.Channel)
	if err != nil {
		return ErrInvalid
	}
	c.Targets = t
	c.Channel = t.DefaultChatID()
	c.APIBaseURL = env("TELEGRAM_API_BASE_URL", "")
	c.MediaRoot = env("TELEGRAM_LOCAL_MEDIA_ROOT", "")
	if c.MediaRoot != "" && !filepath.IsAbs(c.MediaRoot) {
		return ErrInvalid
	}
	for key, ptr := range map[string]*bool{
		"TELEGRAM_READER_ALLOW_PHONE":            &c.Reader.AllowPhone,
		"TELEGRAM_READER_ALLOW_DM":               &c.Reader.AllowDM,
		"TELEGRAM_READER_ALLOW_BOTS":             &c.Reader.AllowBots,
		"TELEGRAM_READER_ALLOW_MEMBERS":          &c.Reader.AllowMembers,
		"TELEGRAM_READER_ALLOW_SERVICE_MESSAGES": &c.Reader.AllowServiceMessages,
		"TELEGRAM_READER_ALLOW_GLOBAL_SEARCH":    &c.Reader.AllowGlobalSearch,
		"TELEGRAM_VOICE_TRANSCRIPTION_ENABLED":   &c.VoiceEnabled,
		"MCP_READ_MEDIA":                         &c.Access.Media,
		"MCP_READ_TRANSCRIBE":                    &c.Access.Transcribe,
		"MCP_READ_SENSITIVE":                     &c.Access.Sensitive,
		"MCP_WRITE_MANAGE":                       &c.Access.Manage,
	} {
		v, e := strconv.ParseBool(env(key, "false"))
		if e != nil {
			return ErrInvalid
		}
		*ptr = v
	}
	var fileBytes int
	for _, n := range []struct {
		name          string
		ptr           *int
		def, min, max int
	}{
		{"TELEGRAM_READER_RESPONSE_MAX_BYTES", &c.Reader.ResponseMaxBytes, 36864, 1024, 2 << 20},
		{"TELEGRAM_READER_MAX_FILE_BYTES", &fileBytes, 50 << 20, 1, 2000 << 20},
		{"MCP_MAX_BODY_BYTES", &c.MaxBodyBytes, 256 << 10, 1024, 16 << 20},
		{"MCP_READ_TIMEOUT_SECONDS", &c.ReadTimeout, 15, 1, 600},
		{"TELEGRAM_UPLOAD_TIMEOUT_SECONDS", &c.UploadTimeout, 120, 1, 3600},
		{"TELEGRAM_MAX_INLINE_MEDIA_BYTES", &c.InlineBytes, 128 << 10, 1, 12 << 20},
		{"TELEGRAM_VOICE_MAX_BYTES", &c.VoiceMaxBytes, 8 << 20, 1, 25 << 20},
		{"TELEGRAM_VOICE_RETENTION_HOURS", &c.VoiceRetentionHours, 0, 0, 168},
		{"TELEGRAM_VOICE_CALLS_PER_HOUR", &c.VoiceCallsPerHour, 6, 1, 100},
	} {
		v, e := strconv.Atoi(env(n.name, strconv.Itoa(n.def)))
		if e != nil || v < n.min || v > n.max {
			return ErrInvalid
		}
		*n.ptr = v
	}
	c.Reader.MaxFileBytes = int64(fileBytes)
	if c.VoiceEnabled {
		c.VoiceEndpoint = env("TELEGRAM_VOICE_ENDPOINT", "")
		c.VoiceKey = env("TELEGRAM_VOICE_API_KEY", "")
		c.VoiceModel = env("TELEGRAM_VOICE_MODEL", "")
		if !validHTTPSURL(c.VoiceEndpoint) || c.VoiceModel == "" || env("TELEGRAM_READER_SOURCES", "") == "" {
			return ErrInvalid
		}
	}
	c.Actions = map[string]bool{}
	for _, action := range strings.Split(env("TELEGRAM_WRITE_ACTIONS", "publish"), ",") {
		action = strings.TrimSpace(action)
		switch action {
		case "publish", "edit", "forward", "copy", "pin", "unpin", "react", "delete":
			if c.Actions[action] {
				return ErrInvalid
			}
			c.Actions[action] = true
		default:
			return ErrInvalid
		}
	}
	if !c.Actions["publish"] {
		return ErrInvalid
	}
	return c.loadAccess(env)
}

func (c *Config) loadAccess(env envFunc) error {
	a := &c.Access
	if c.AuthMode == AuthBearer {
		a.ReadToken = env("MCP_READ_BEARER_TOKEN", "")
		a.WriteToken = env("MCP_WRITE_BEARER_TOKEN", "")
		if a.ReadToken == "" && a.WriteToken == "" {
			return nil
		}
		a.Split = true
		if c.BearerToken != "" || a.ReadToken == a.WriteToken || (a.ReadToken != "" && !c.validToken(a.ReadToken)) || (a.WriteToken != "" && !c.validToken(a.WriteToken)) {
			return ErrInvalid
		}
		return nil
	}
	if raw := env("OAUTH_ALLOWED_SUBJECTS", ""); raw != "" {
		if c.Subject != "" {
			return ErrInvalid
		}
		for _, sub := range strings.Split(raw, ",") {
			sub = strings.TrimSpace(sub)
			if sub == "" {
				return ErrInvalid
			}
			a.Subjects = append(a.Subjects, sub)
		}
	}
	a.ReadScope = env("OAUTH_READ_SCOPE", "")
	a.WriteScope = env("OAUTH_WRITE_SCOPE", "")
	if a.ReadScope == "" && a.WriteScope == "" {
		return nil
	}
	a.Split = true
	a.MediaScope = env("OAUTH_MEDIA_SCOPE", "read:media")
	a.SensitiveScope = env("OAUTH_SENSITIVE_SCOPE", "read:sensitive")
	a.ManageScope = env("OAUTH_MANAGE_SCOPE", "write:manage")
	a.TranscribeScope = env("OAUTH_TRANSCRIBE_SCOPE", "read:transcribe")
	seen := map[string]bool{c.Scope: true}
	for _, s := range a.Scopes() {
		if !scopePattern.MatchString(s) || seen[s] {
			return ErrInvalid
		}
		seen[s] = true
	}
	return nil
}

func (a Access) Scopes() []string {
	return []string{a.ReadScope, a.WriteScope, a.MediaScope, a.SensitiveScope, a.ManageScope, a.TranscribeScope}
}
