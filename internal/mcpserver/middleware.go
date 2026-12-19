package mcpserver

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"
)

const MaxBodyBytes = 262144

// Go JSON decoders replace invalid Unicode with U+FFFD. Reject it before decoding
// so accepted digest text is never silently changed. JSON syntax is checked by MCP.
func validJSONUnicode(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if i >= len(data) || data[i] != 'u' {
			continue
		}
		if i+4 >= len(data) {
			return false
		}
		value, err := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if value >= 0xdc00 && value <= 0xdfff {
			return false
		}
		if value >= 0xd800 && value <= 0xdbff {
			if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func strictBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			var oversized *http.MaxBytesError
			if errors.As(err, &oversized) {
				http.Error(w, "request_too_large", 413)
			} else {
				http.Error(w, "invalid_request_body", 400)
			}
			return
		}
		if !validJSONUnicode(data) {
			http.Error(w, "invalid_unicode", 400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		next.ServeHTTP(w, r)
	})
}

func requestLimits(c Config, next http.Handler) http.Handler {
	limit := int64(c.BodyBytes)
	if limit <= 0 {
		limit = MaxBodyBytes
	}
	u, err := url.Parse(c.BaseURL)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err != nil || u.Host == "" {
			http.Error(w, "invalid_configuration", http.StatusServiceUnavailable)
			return
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if r.Host != u.Host && host != "localhost" && host != "127.0.0.1" {
			http.Error(w, "invalid_host", 403)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != c.BaseURL {
			http.Error(w, "invalid_origin", 403)
			return
		}
		if r.ContentLength > limit {
			http.Error(w, "request_too_large", 413)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// Count only requests that passed both authentication and scope checks.
func limitCalls(perMinute int, next http.Handler) http.Handler {
	var mu sync.Mutex
	var calls []time.Time
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		now := time.Now()
		for len(calls) > 0 && now.Sub(calls[0]) >= time.Minute {
			calls = calls[1:]
		}
		allowed := len(calls) < perMinute
		if allowed {
			calls = append(calls, now)
		}
		mu.Unlock()
		if !allowed {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "rate_limited", 429)
			return
		}
		next.ServeHTTP(w, r)
	})
}
