// Package config reads and validates server configuration without exposing secrets.
package config

import (
	"errors"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

var ErrInvalid = errors.New("invalid_configuration")

type AuthMode string

const (
	AuthOAuth  AuthMode = "oauth"
	AuthBearer AuthMode = "bearer"
)

var (
	channelPattern = regexp.MustCompile(`^-100[0-9]+$`)
	scopePattern   = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)
	bearerPattern  = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

type Config struct {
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
		BotToken:    env("TELEGRAM_BOT_TOKEN", ""),
		Channel:     env("TELEGRAM_CHANNEL_ID", ""),
		Database:    env("DATABASE_PATH", "data/publications.sqlite3"),
		BaseURL:     strings.TrimSuffix(env("PUBLIC_BASE_URL", ""), "/"),
		AuthMode:    AuthMode(env("AUTH_MODE", string(AuthOAuth))),
		BearerToken: env("MCP_BEARER_TOKEN", ""),
		Issuer:      env("OAUTH_ISSUER", ""),
		JWKSURL:     env("OAUTH_JWKS_URL", ""),
		Subject:     env("OAUTH_ALLOWED_SUBJECT", ""),
		Scope:       env("OAUTH_SCOPE", "digest:publish"),
	}
	var err error
	c.CallsPerMinute, err = strconv.Atoi(env("CALLS_PER_MINUTE", "60"))
	if err != nil {
		return Config{}, ErrInvalid
	}
	c.PublicationsPerHour, err = strconv.Atoi(env("PUBLICATIONS_PER_HOUR", "6"))
	if err != nil {
		return Config{}, ErrInvalid
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	if len(c.BotToken) < 20 || !channelPattern.MatchString(c.Channel) || c.Database == "" {
		return ErrInvalid
	}
	if c.CallsPerMinute < 1 || c.CallsPerMinute > 600 || c.PublicationsPerHour < 1 || c.PublicationsPerHour > 100 {
		return ErrInvalid
	}
	switch c.AuthMode {
	case AuthOAuth:
		if c.Subject == "" || !scopePattern.MatchString(c.Scope) || !validHTTPSURL(c.Issuer) || !validHTTPSURL(c.JWKSURL) {
			return ErrInvalid
		}
	case AuthBearer:
		// Require a separately generated secret, never the Telegram bot token.
		if len(c.BearerToken) < 32 || len(c.BearerToken) > 512 || !bearerPattern.MatchString(c.BearerToken) || c.BearerToken == c.BotToken {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" || u.Opaque != "" {
		return ErrInvalid
	}
	localHTTP := c.AuthMode == AuthBearer && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
	if u.Scheme != "https" && !localHTTP {
		return ErrInvalid
	}
	return nil
}

func validHTTPSURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}
