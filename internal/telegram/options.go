package telegram

import (
	"context"
	"io"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"mcp-telegram/internal/publication"
)

// Options are operator settings. MCP callers cannot select an API endpoint or media directory.
type Options struct {
	BaseURL        string
	UploadTimeout  time.Duration
	MediaRoot      string
	MaxInlineBytes int64
	Reader         func(context.Context, string) (io.ReadCloser, error)
}

func botOptions(settings []Options) Options {
	var o Options
	if len(settings) > 0 {
		o = settings[0]
	}
	if o.UploadTimeout <= 0 {
		o.UploadTimeout = 120 * time.Second
	}
	if o.MaxInlineBytes <= 0 {
		o.MaxInlineBytes = publication.MaxInlineImageBytes
	}
	return o
}

func ValidBaseURL(base string) bool {
	if base == "" {
		return true
	}
	u, err := url.Parse(base)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(base, "?#") {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	addr, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "http" && err == nil && (addr.IsPrivate() || addr.IsLoopback())
}

func (o Options) apiURL() string {
	if o.BaseURL == "" {
		return "https://api.telegram.org"
	}
	if !ValidBaseURL(o.BaseURL) {
		return "://invalid-api-endpoint"
	}
	return strings.TrimSuffix(o.BaseURL, "/")
}
