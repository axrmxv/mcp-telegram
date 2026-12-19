// Package telegraph creates Telegraph pages from validated article content.
package telegraph

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"mcp-telegram/internal/publication"
)

type Client struct {
	httpClient *http.Client
	token      string
}

func New(client *http.Client, token string) *Client {
	// A 307/308 redirect would replay the form, including its access token.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{httpClient: &c, token: token}
}

func (c *Client) CreatePage(ctx context.Context, title string, content []byte) (string, string, error) {
	return c.writePage(ctx, "", title, content)
}

func (c *Client) EditPage(ctx context.Context, path, title string, content []byte) (string, string, error) {
	if !publication.ValidArticlePage(path, "https://telegra.ph/"+path) {
		return "", "", &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegraph_path"}
	}
	return c.writePage(ctx, path, title, content)
}

func (c *Client) writePage(ctx context.Context, path, title string, content []byte) (string, string, error) {
	if c.token == "" {
		return "", "", &publication.SendFailure{Outcome: publication.PartFailed, Code: "telegraph_not_configured"}
	}
	form := url.Values{"access_token": {c.token}, "title": {title}, "content": {string(content)}}
	method := "createPage"
	if path != "" {
		method = "editPage"
		form.Set("path", path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegra.ph/"+method, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegraph_request"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return "", "", &publication.SendFailure{Outcome: publication.PartFailed, Code: "telegraph_connection_not_established"}
		}
		return "", "", unknownOutcome()
	}
	defer resp.Body.Close()

	// A truncated reply, server error or redirect can follow a successful write.
	if resp.StatusCode != http.StatusOK && (resp.StatusCode < 400 || resp.StatusCode >= 500) {
		return "", "", unknownOutcome()
	}
	const maxResponse = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return "", "", unknownOutcome()
	}
	var reply struct {
		OK     *bool  `json:"ok"`
		Error  string `json:"error"`
		Result *struct {
			Path string `json:"path"`
			URL  string `json:"url"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &reply) != nil || reply.OK == nil {
		return "", "", unknownOutcome()
	}
	if !*reply.OK && reply.Result == nil && definiteRejection(reply.Error) {
		return "", "", &publication.SendFailure{Outcome: publication.PartFailed, Code: "telegraph_rejected"}
	}
	if resp.StatusCode == http.StatusOK && *reply.OK && reply.Error == "" && reply.Result != nil && publication.ValidArticlePage(reply.Result.Path, reply.Result.URL) && (path == "" || path == reply.Result.Path) {
		return reply.Result.Path, reply.Result.URL, nil
	}
	return "", "", unknownOutcome()
}

// Only known authorization, validation and rate-limit errors prove rejection.
// Unknown upstream strings may contain sensitive details and are never returned.
func definiteRejection(code string) bool {
	switch code {
	case "ACCESS_TOKEN_INVALID", "ACCESS_TOKEN_REQUIRED", "TITLE_REQUIRED", "TITLE_TOO_LONG",
		"CONTENT_REQUIRED", "CONTENT_TOO_BIG", "CONTENT_FORMAT_INVALID", "PAGE_NOT_FOUND", "PAGE_ACCESS_DENIED", "PATH_REQUIRED":
		return true
	}
	wait, ok := strings.CutPrefix(code, "FLOOD_WAIT_")
	return ok && wait != "" && strings.Trim(wait, "0123456789") == ""
}

func unknownOutcome() *publication.SendFailure {
	return &publication.SendFailure{Outcome: publication.PartUnknown, Code: "telegraph_outcome_unknown"}
}
