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

var (
	channelPattern = regexp.MustCompile(`^-100[0-9]+$`)
	scopePattern   = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)
)

type Config struct {
	BotToken            string
	Channel             string
	Database            string
	BaseURL             string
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
		BotToken: env("TELEGRAM_BOT_TOKEN", ""),
		Channel:  env("TELEGRAM_CHANNEL_ID", ""),
		Database: env("DATABASE_PATH", "data/publications.sqlite3"),
		BaseURL:  strings.TrimSuffix(env("PUBLIC_BASE_URL", ""), "/"),
		Issuer:   env("OAUTH_ISSUER", ""),
		JWKSURL:  env("OAUTH_JWKS_URL", ""),
		Subject:  env("OAUTH_ALLOWED_SUBJECT", ""),
		Scope:    env("OAUTH_SCOPE", "digest:publish"),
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
	if len(c.BotToken) < 20 || !channelPattern.MatchString(c.Channel) || c.Database == "" || c.Subject == "" || !scopePattern.MatchString(c.Scope) {
		return ErrInvalid
	}
	if c.CallsPerMinute < 1 || c.CallsPerMinute > 600 || c.PublicationsPerHour < 1 || c.PublicationsPerHour > 100 {
		return ErrInvalid
	}
	for _, value := range []string{c.BaseURL, c.Issuer, c.JWKSURL} {
		if !validHTTPSURL(value) {
			return ErrInvalid
		}
	}
	u, _ := url.Parse(c.BaseURL) // Already validated above.
	if u.Path != "" {
		return ErrInvalid
	}
	return nil
}

func validHTTPSURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}
