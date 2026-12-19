package mcpserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/reader"
	"net/http"
	"slices"
	"strings"
)

// Cache one immutable tool catalog per effective set of permissions, never per token.
type permissions struct{ read, media, sensitive, write, manage, transcribe bool }
type accessKey struct{}

func rights(ctx context.Context) permissions {
	p, _ := ctx.Value(accessKey{}).(permissions)
	return p
}
func restricted(r TelegramReader, p permissions) TelegramReader {
	if s, ok := r.(*reader.Service); ok {
		return s.Restricted(p.media, p.sensitive)
	}
	return r
}
func (c Config) security(scopes ...string) mcp.Meta {
	if c.AuthMode != appconfig.AuthOAuth {
		return nil
	}
	if !c.Access.Split {
		scopes = []string{c.Scope}
	}
	return mcp.Meta{"securitySchemes": []any{map[string]any{"type": "oauth2", "scopes": scopes}}}
}
func (c Config) withAccess(next http.Handler) http.Handler {
	a := c.Access
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := permissions{true, true, true, true, true, true}
		if a.Split {
			if c.AuthMode == appconfig.AuthBearer {
				var raw string
				if h := r.Header.Values("Authorization"); len(h) == 1 {
					if f := strings.Fields(h[0]); len(f) == 2 && strings.EqualFold(f[0], "Bearer") {
						raw = f[1]
					}
				}
				actual := sha256.Sum256([]byte(raw))
				match := func(key string) bool {
					want := sha256.Sum256([]byte(key))
					return subtle.ConstantTimeCompare(want[:], actual[:]) == 1 && key != ""
				}
				read, write := match(a.ReadToken), match(a.WriteToken)
				if read == write {
					w.Header().Set("WWW-Authenticate", `Bearer realm="mcp-telegram"`)
					w.Header().Set("Cache-Control", "no-store")
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				p = permissions{read, read && a.Media, read && a.Sensitive, write, write && a.Manage, read && a.Transcribe}
			} else {
				info := auth.TokenInfoFromContext(r.Context())
				has := func(scope string) bool { return info != nil && scope != "" && slices.Contains(info.Scopes, scope) }
				read, write := has(a.ReadScope), has(a.WriteScope)
				if !read && !write {
					http.Error(w, "insufficient_scope", http.StatusForbidden)
					return
				}
				p = permissions{read, read && has(a.MediaScope), read && has(a.SensitiveScope), write, write && has(a.ManageScope), read && has(a.TranscribeScope)}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accessKey{}, p)))
	})
}
