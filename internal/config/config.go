// Package config reads and validates server configuration without exposing secrets.
package config

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/texteditor"

	"github.com/joho/godotenv"
)

var ErrInvalid = errors.New("invalid_configuration")

type AuthMode string

const (
	AuthOAuth  AuthMode = "oauth"
	AuthBearer AuthMode = "bearer"
)

var (
	botTokenPattern = regexp.MustCompile(`^[A-Za-z0-9:_-]{20,}$`)
	channelPattern  = regexp.MustCompile(`^-100[0-9]+$`)
	scopePattern    = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)
	bearerPattern   = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
	keyEnvPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	sourcePattern   = regexp.MustCompile(`^(chat|channel):[1-9][0-9]{0,15}$`)
)

type Config struct {
	Options
	Targets             *publication.Targets
	BotToken            string
	Channel             string
	Database            string
	BaseURL             string
	AuthMode            AuthMode
	BearerToken         string
	Issuer              string
	JWKSURL             string
	Subject             string
	Scope               string
	CallsPerMinute      int
	PublicationsPerHour int
	ApprovalRequired    bool
	ReviewerID          int64
	AIEditingEnabled    bool
	AIModels            []texteditor.Config
	AIDefaultModel      string
	OpenAIAPIKey        string
	OpenAIModel         string
	Reader              Reader
}

// An empty source set keeps both the user session and MCP tools disabled.
type Reader struct {
	AllowPhone, AllowDM, AllowBots, AllowServiceMessages, AllowGlobalSearch, AllowMembers bool
	ResponseMaxBytes                                                                      int
	MaxFileBytes                                                                          int64
	Browser                                                                               string
	Sources                                                                               SourceSet
}

type SourceSet map[string]bool

func (r Reader) ValidBrowser() bool {
	return r.Browser == "msedge" || r.Browser == "chrome" || r.Browser == "chromium"
}

func (s SourceSet) Allows(id string) bool {
	if dmPattern.MatchString(id) {
		return id != "user:777000" && s[id]
	}
	return sourcePattern.MatchString(id) && (s["*"] || s[id])
}

func (c Config) ResourceURL() string { return c.BaseURL + "/mcp" }

// Load gives the process environment precedence over .env without modifying it.
func Load() (Config, error) {
	file, err := godotenv.Read(".env")
	if err != nil && !os.IsNotExist(err) {
		return Config{}, ErrInvalid
	}
	return parse(func(key string) (string, bool) {
		if value, ok := os.LookupEnv(key); ok {
			return value, true
		}
		value, ok := file[key]
		return value, ok
	})
}

func parse(lookup func(string) (string, bool)) (Config, error) {
	env := func(key, fallback string) string {
		if value, ok := lookup(key); ok {
			return value
		}
		return fallback
	}
	c := Config{
		BotToken:     env("TELEGRAM_BOT_TOKEN", ""),
		Channel:      env("TELEGRAM_CHANNEL_ID", ""),
		Database:     env("DATABASE_PATH", "data/publications.sqlite3"),
		BaseURL:      strings.TrimSuffix(env("PUBLIC_BASE_URL", ""), "/"),
		AuthMode:     AuthMode(env("AUTH_MODE", string(AuthOAuth))),
		BearerToken:  env("MCP_BEARER_TOKEN", ""),
		Issuer:       env("OAUTH_ISSUER", ""),
		JWKSURL:      env("OAUTH_JWKS_URL", ""),
		Subject:      env("OAUTH_ALLOWED_SUBJECT", ""),
		Scope:        env("OAUTH_SCOPE", "digest:publish"),
		OpenAIAPIKey: env("OPENAI_API_KEY", ""),
		OpenAIModel:  env("OPENAI_MODEL", "gpt-5-mini"),
	}
	var err error
	if err = c.loadOptions(env); err != nil {
		return Config{}, ErrInvalid
	}
	if raw := env("TELEGRAM_READER_SOURCES", ""); raw != "" {
		c.Reader.Browser = env("TELEGRAM_WEB_BROWSER", "msedge")
		c.Reader.Sources = make(SourceSet)
		for _, id := range strings.Split(raw, ",") {
			c.Reader.Sources[strings.TrimSpace(id)] = true
		}
	}
	c.AIEditingEnabled, err = strconv.ParseBool(env("AI_EDITING_ENABLED", "false"))
	if err != nil {
		return Config{}, ErrInvalid
	}
	c.ApprovalRequired, err = strconv.ParseBool(env("TELEGRAM_APPROVAL_REQUIRED", "false"))
	if err != nil {
		return Config{}, ErrInvalid
	}
	if reviewer := env("TELEGRAM_REVIEWER_ID", ""); reviewer != "" {
		c.ReviewerID, err = strconv.ParseInt(reviewer, 10, 64)
		if err != nil || c.ReviewerID <= 0 {
			return Config{}, ErrInvalid
		}
	}
	c.CallsPerMinute, err = strconv.Atoi(env("CALLS_PER_MINUTE", "60"))
	if err != nil {
		return Config{}, ErrInvalid
	}
	c.PublicationsPerHour, err = strconv.Atoi(env("PUBLICATIONS_PER_HOUR", "6"))
	if err != nil {
		return Config{}, ErrInvalid
	}
	if c.AIEditingEnabled {
		if err = c.loadAIModels(env("AI_MODELS_JSON", ""), env("AI_DEFAULT_MODEL", ""), lookup); err != nil {
			return Config{}, ErrInvalid
		}
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	if len(c.Reader.Sources) > 0 {
		if !c.Reader.ValidBrowser() {
			return ErrInvalid
		}
		for id := range c.Reader.Sources {
			if c.Reader.AllowDM && dmPattern.MatchString(id) && id != "user:777000" {
				continue
			}
			if id == "*" && len(c.Reader.Sources) == 1 {
				continue
			}
			if !sourcePattern.MatchString(id) {
				return ErrInvalid
			}
		}
	}
	if c.AIEditingEnabled {
		if !c.ApprovalRequired || c.validateAIModels() != nil {
			return ErrInvalid
		}
	}
	if c.ApprovalRequired && c.ReviewerID <= 0 {
		return ErrInvalid
	}
	if !botTokenPattern.MatchString(c.BotToken) || strings.HasPrefix(c.BotToken, "REPLACE_WITH_") {
		return ErrInvalid
	}
	if (c.Targets == nil && !channelPattern.MatchString(c.Channel)) || c.Database == "" {
		return ErrInvalid
	}
	if c.CallsPerMinute < 1 || c.CallsPerMinute > 600 || c.PublicationsPerHour < 1 || c.PublicationsPerHour > 100 {
		return ErrInvalid
	}
	switch c.AuthMode {
	case AuthOAuth:
		if (c.Subject == "" && len(c.Access.Subjects) == 0) || !scopePattern.MatchString(c.Scope) || !validHTTPSURL(c.Issuer) || !validHTTPSURL(c.JWKSURL) {
			return ErrInvalid
		}
	case AuthBearer:
		// Require a separately generated secret, never the Telegram bot token.
		if !c.Access.Split && !c.validToken(c.BearerToken) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(c.BaseURL, "#") || u.Path != "" || u.Opaque != "" {
		return ErrInvalid
	}
	localHTTP := c.AuthMode == AuthBearer && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
	if u.Scheme != "https" && !localHTTP {
		return ErrInvalid
	}
	return nil
}

// Catalog entries name credential variables; secret values are never stored in
// the catalog JSON or returned in validation errors.
type aiModelEntry struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	BaseURL  string `json:"base_url"`
	KeyEnv   string `json:"key_env"`
}

func (c *Config) loadAIModels(raw, defaultID string, lookup func(string) (string, bool)) error {
	if strings.TrimSpace(raw) == "" {
		c.AIModels = []texteditor.Config{c.legacyAIModel()}
	} else {
		var entries []aiModelEntry
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&entries); err != nil || len(entries) == 0 || len(entries) > 20 {
			return ErrInvalid
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return ErrInvalid
		}
		c.AIModels = make([]texteditor.Config, 0, len(entries))
		for _, entry := range entries {
			var key string
			if entry.KeyEnv != "" {
				if !keyEnvPattern.MatchString(entry.KeyEnv) {
					return ErrInvalid
				}
				var found bool
				key, found = lookup(entry.KeyEnv)
				if !found || key == "" {
					return ErrInvalid
				}
			}
			c.AIModels = append(c.AIModels, texteditor.Config{
				ID: entry.ID, Label: entry.Label, Provider: entry.Provider,
				Model: entry.Model, APIKey: key, BaseURL: entry.BaseURL,
			})
		}
	}
	c.AIDefaultModel = defaultID
	if c.AIDefaultModel == "" {
		c.AIDefaultModel = c.AIModels[0].ID
	}
	return c.validateAIModels()
}

func (c Config) legacyAIModel() texteditor.Config {
	return texteditor.Config{ID: "openai-default", Label: "OpenAI · " + c.OpenAIModel, Provider: "openai", Model: c.OpenAIModel, APIKey: c.OpenAIAPIKey}
}

func (c Config) validateAIModels() error {
	models := c.AIModels
	if len(models) > 20 {
		return ErrInvalid
	}
	if len(models) == 0 {
		// Directly constructed configurations retain the original OpenAI fields.
		models = []texteditor.Config{c.legacyAIModel()}
	}
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		if seen[model.ID] || texteditor.ValidateConfig(model) != nil {
			return ErrInvalid
		}
		seen[model.ID] = true
	}
	if c.AIDefaultModel != "" && !seen[c.AIDefaultModel] {
		return ErrInvalid
	}
	return nil
}

func validHTTPSURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && !strings.Contains(value, "#")
}
