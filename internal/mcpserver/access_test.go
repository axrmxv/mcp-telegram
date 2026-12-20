package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
)

func TestIsolatedToolCatalogs(t *testing.T) {
	for _, mode := range []appconfig.AuthMode{appconfig.AuthBearer, appconfig.AuthOAuth} {
		t.Run(string(mode), func(t *testing.T) {
			c := serverConfig()
			c.AuthMode = mode
			c.Access = appconfig.Access{Split: true, ReadToken: "read", WriteToken: "write", ReadScope: "read", WriteScope: "write", MediaScope: "media", SensitiveScope: "sensitive", ManageScope: "manage"}
			verify := func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
				if token == "invalid" {
					return nil, auth.ErrInvalidToken
				}
				return &auth.TokenInfo{UserID: "one", Expiration: time.Now().Add(time.Hour), Scopes: strings.Split(token, "+")}, nil
			}
			src := reader.NewService(fakeReader{}, appconfig.Reader{Sources: appconfig.SourceSet{"chat:1": true}, AllowPhone: true})
			tgts, _ := publication.ParseTargets("", "-100123")
			ops := &operations.Service{Actions: map[string]bool{"edit": true}, Targets: tgts, Journal: testStore(t)}
			h := Handler(c, &Publications{Reader: src, Targets: tgts, Operations: ops}, nil, verify)
			for _, method := range []string{"initialize", "tools/list"} {
				if r := rpc(t, h, "invalid", method, nil); r.Code != 401 {
					t.Fatal(r.Code)
				}
			}
			for _, token := range []string{"read", "write", "read"} {
				body := rpc(t, h, token, "tools/list", nil).Body.String()
				for name, want := range map[string]bool{"list_telegram_sources": token == "read", "list_telegram_targets": token == "write", "publish_publication": token == "write", "download_telegram_attachment": false, "edit_telegram_message": false} {
					if strings.Contains(body, `"name":"`+name+`"`) != want {
						t.Fatalf("tool %s token %s", name, token)
					}
				}
			}
			for token, tool := range map[string]string{"read": "publish_publication", "write": "list_telegram_sources"} {
				r := rpc(t, h, token, "tools/call", map[string]any{"name": tool, "arguments": map[string]any{}})
				if !strings.Contains(r.Body.String(), `"error"`) {
					t.Fatal(r.Body.String())
				}
			}
			if mode == appconfig.AuthOAuth {
				if r := rpc(t, h, "old", "tools/list", nil); r.Code != 403 {
					t.Fatal(r.Code)
				}
				body := rpc(t, h, "read+media+write+manage", "tools/list", nil).Body.String()
				if !strings.Contains(body, "edit_telegram_message") || !strings.Contains(body, "download_telegram_attachment") {
					t.Fatal("combined scopes")
				}
				// Token permissions must also survive the SDK request context.
				r := rpc(t, h, "write+manage", "tools/call", map[string]any{"name": "get_publication_status", "arguments": map[string]any{"operation_id": "absent"}})
				if !strings.Contains(r.Body.String(), "operation_not_found") {
					t.Fatal(r.Body.String())
				}
			}
		})
	}
}
