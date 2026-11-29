// Package mcpserver exposes the authenticated MCP transport and health endpoint.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
)

type Config struct {
	AuthMode         appconfig.AuthMode
	BearerToken      string
	BaseURL          string
	Issuer           string
	Scope            string
	Channel          string
	CallsPerMinute   int
	ApprovalRequired bool
}

type DigestPublications interface {
	Publish(context.Context, publication.Digest) (publication.Snapshot, error)
	Status(context.Context, string) (publication.Snapshot, error)
}

type ArticlePublications interface {
	PublishArticle(context.Context, publication.ArticleRequest) (publication.ArticleStatus, error)
	ArticleStatus(context.Context, string) (publication.ArticleStatus, error)
}

// Publications only exposes operations available to the authenticated MCP client.
type Publications struct {
	Digests  DigestPublications
	Articles ArticlePublications
}

func Handler(c Config, publications *Publications, health func(context.Context) error, verifier auth.TokenVerifier) http.Handler {
	// SDK log messages may contain protocol payloads. Only application-owned safe
	// messages are logged; secrets and digest text never enter transport logs.
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	instructions := "Preview supplied articles and Telegram posts, then publish after editor confirmation. Keep the same publication ID and exact inputs on retries. Use real URLs. Unknown delivery requires operator reconciliation."
	if c.ApprovalRequired {
		instructions = "Preview supplied Telegraph articles and Telegram posts, then call submit_publication_for_review. The appointed editor reviews, edits, approves or rejects in the Telegram bot. Only their approval publishes. publish_publication also submits for review; publish_digest is disabled. Keep the same publication ID and original inputs on retries; never overwrite editor changes. Check get_publication_status. Never bypass needs_review with a new ID."
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "mcp-telegram", Version: "0.6.0"}, &mcp.ServerOptions{
		Logger:       quiet,
		Instructions: instructions,
	})
	var security mcp.Meta
	if c.AuthMode == appconfig.AuthOAuth {
		security = mcp.Meta{"securitySchemes": []any{map[string]any{"type": "oauth2", "scopes": []string{c.Scope}}}}
	}
	registerTools(server, publications, c.Channel, security, c.ApprovalRequired)
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, Logger: quiet,
	})
	const metadataPath = "/.well-known/oauth-protected-resource/mcp"
	mux := http.NewServeMux()
	var protected http.Handler
	switch c.AuthMode {
	case appconfig.AuthBearer:
		protected = requireStaticBearer(c.BearerToken, strictBody(transport))
	case appconfig.AuthOAuth:
		protected = auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: c.BaseURL + metadataPath,
			Scopes:              []string{c.Scope},
		})(strictBody(transport))
		mux.Handle(metadataPath, auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:               c.BaseURL + "/mcp",
			AuthorizationServers:   []string{c.Issuer},
			ScopesSupported:        []string{c.Scope},
			BearerMethodsSupported: []string{"header"},
		}))
	default:
		// Defense in depth for callers that bypass config.Load: never serve MCP
		// without an explicitly selected authentication mode.
		protected = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "invalid_configuration", http.StatusServiceUnavailable)
		})
	}
	mux.Handle("/mcp", limits(c, protected))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if health(r.Context()) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"status":"unavailable"}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	return mux
}

func registerTools(server *mcp.Server, publications *Publications, channel string, security mcp.Meta, approvalRequired bool) {
	yes, no := true, false
	mcp.AddTool(server, &mcp.Tool{
		Name: "publish_digest",
		Description: "Send supplied ready plain text and real URLs to the configured Telegram channel. " +
			"Externally visible write. Reuse exact ID, date and text on retries. Never use a new ID to bypass unknown/partial.",
		Meta:        security,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &yes, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, d publication.Digest) (*mcp.CallToolResult, any, error) {
		if approvalRequired {
			return toolResult(nil, publication.Code("telegram_approval_required_use_article_review"))
		}
		result, err := publications.Digests.Publish(ctx, d)
		return toolResult(result, err)
	})
	articleDescription := "After editor confirmation, publish a Telegraph article and send its Telegram post to the configured channel. Pass exact previewed inputs and a stable publication_id. Check status after interruption. Never bypass needs_review with a new ID."
	if approvalRequired {
		articleDescription = "Submit the article and Telegram post to the appointed Telegram reviewer. Creates no public page or channel post before their button approval. They may edit or reject. Reuse the same publication ID and original inputs on retries; editor changes are preserved."
	}
	publishArticle := func(ctx context.Context, _ *mcp.CallToolRequest, in publication.ArticleRequest) (*mcp.CallToolResult, publication.ArticleStatus, error) {
		result, err := publications.Articles.PublishArticle(ctx, in)
		if err != nil {
			return nil, publication.ArticleStatus{}, errors.New(publication.SafeError(err))
		}
		return nil, result, nil
	}
	if approvalRequired {
		mcp.AddTool(server, &mcp.Tool{Name: "submit_publication_for_review", Description: articleDescription, Meta: security,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &yes, IdempotentHint: true, OpenWorldHint: &yes}}, publishArticle)
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "publish_publication",
		Description: articleDescription,
		Meta:        security,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &yes, IdempotentHint: true, OpenWorldHint: &yes},
	}, publishArticle)
	type statusInput struct {
		PublicationID string `json:"publication_id"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_publication_status",
		Description: "Read digest parts or article stage, known delivery results and next action. Never sends messages.",
		Meta:        security,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in statusInput) (*mcp.CallToolResult, any, error) {
		result, err := publications.Digests.Status(ctx, in.PublicationID)
		if errors.Is(err, publication.Code("publication_not_found")) {
			article, err := publications.Articles.ArticleStatus(ctx, in.PublicationID)
			return toolResult(article, err)
		}
		return toolResult(result, err)
	})
	type previewResult struct {
		publication.ArticlePreview
		ChatID string `json:"chat_id" jsonschema:"Configured Telegram channel ID"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "preview_publication",
		Description: "Preview a finished plain-text Telegraph article and its Telegram post. Returns the target channel and visible post including the link label. Creates no page or message. For bot review use submit_publication_for_review when available.",
		Meta:        security,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in publication.ArticleInput) (*mcp.CallToolResult, previewResult, error) {
		preview, err := publication.PreviewArticle(in)
		if err != nil {
			return nil, previewResult{}, errors.New(publication.SafeError(err))
		}
		return nil, previewResult{ArticlePreview: preview, ChatID: channel}, nil
	})
}

func toolResult(result any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return toolError(err), nil, nil
	}
	data, err := json.Marshal(result)
	if err != nil {
		return toolError(err), nil, nil
	}
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(data)}},
		StructuredContent: result,
	}, nil, nil
}

func toolError(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: publication.SafeError(err)}}}
}
