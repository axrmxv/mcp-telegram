// Package mcpserver exposes the authenticated MCP transport and health endpoint.
package mcpserver

import (
	"context"
	"encoding/json"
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
	AuthMode       appconfig.AuthMode
	BearerToken    string
	BaseURL        string
	Issuer         string
	Scope          string
	CallsPerMinute int
}

// Publications is deliberately narrower than the publisher's administration API.
type Publications interface {
	Publish(context.Context, publication.Digest) (publication.Snapshot, error)
	Status(context.Context, string) (publication.Snapshot, error)
}

func Handler(c Config, publications Publications, health func(context.Context) error, verifier auth.TokenVerifier) http.Handler {
	// SDK log messages may contain protocol payloads. Only application-owned safe
	// messages are logged; secrets and digest text never enter transport logs.
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := mcp.NewServer(&mcp.Implementation{Name: "mcp-telegram", Version: "0.3.0"}, &mcp.ServerOptions{
		Logger: quiet,
		Instructions: "Publish supplied finished digests to one configured channel. " +
			"Use real URLs. Never regenerate or guess links. Unknown delivery requires operator reconciliation.",
	})
	var security mcp.Meta
	if c.AuthMode == appconfig.AuthOAuth {
		security = mcp.Meta{"securitySchemes": []any{map[string]any{"type": "oauth2", "scopes": []string{c.Scope}}}}
	}
	registerTools(server, publications, security)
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

func registerTools(server *mcp.Server, publications Publications, security mcp.Meta) {
	yes, no := true, false
	mcp.AddTool(server, &mcp.Tool{
		Name: "publish_digest",
		Description: "Send supplied ready plain text and real URLs to the configured Telegram channel. " +
			"Externally visible write. Reuse exact ID, date and text on retries. Never use a new ID to bypass unknown/partial.",
		Meta:        security,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &yes, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, d publication.Digest) (*mcp.CallToolResult, any, error) {
		result, err := publications.Publish(ctx, d)
		return toolResult(result, err)
	})
	type statusInput struct {
		PublicationID string `json:"publication_id"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_publication_status",
		Description: "Read publication/part states, message IDs and safe errors. Never sends messages.",
		Meta:        security,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in statusInput) (*mcp.CallToolResult, any, error) {
		result, err := publications.Status(ctx, in.PublicationID)
		return toolResult(result, err)
	})
}

func toolResult(result publication.Snapshot, err error) (*mcp.CallToolResult, any, error) {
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
