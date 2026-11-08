package mcpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// requireStaticBearer accepts one Authorization header only. Hashing before
// comparison keeps the comparison length fixed; neither secret is logged.
func requireStaticBearer(token string, next http.Handler) http.Handler {
	expected := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		var candidate string
		validHeader := false
		if len(values) == 1 {
			fields := strings.Fields(values[0])
			if len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") {
				candidate, validHeader = fields[1], true
			}
		}
		actual := sha256.Sum256([]byte(candidate))
		matches := subtle.ConstantTimeCompare(expected[:], actual[:])
		if token == "" || !validHeader || matches != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp-telegram"`)
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
