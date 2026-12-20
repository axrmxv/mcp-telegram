package mcpserver

import (
	"strings"
	"testing"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
)

func TestAttachmentPolicyBeforePreviewAndReserve(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("x", 64)
	c.MaxInlineBytes = 3
	c.ApprovalRequired = true
	articles := &reviewArticles{}
	h := Handler(c, &Publications{Articles: articles}, nil, nil)
	for _, tc := range []struct {
		m    publication.MediaItem
		want string
	}{
		{publication.MediaItem{Type: "document", Base64: "YWJjZA=="}, "media_too_large"},
		{publication.MediaItem{Type: "document", ResourceURI: "telegram-media://attachment/chat:1/1/document:1", SHA256: strings.Repeat("a", 64)}, "reader_media_not_allowed"},
	} {
		for _, tool := range []string{"preview_publication", "publish_publication", "submit_publication_for_review"} {
			args := map[string]any{"announcement": "", "media": []publication.MediaItem{tc.m}}
			if tool != "preview_publication" {
				args["publication_id"] = "gate"
			}
			w := rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": tool, "arguments": args})
			if !strings.Contains(w.Body.String(), tc.want) || len(articles.inputs) != 0 {
				t.Fatal(tool, w.Body.String())
			}
		}
	}
}
