// Package telegram adapts the Telegram Bot API to publication delivery.
package telegram

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"mcp-telegram/internal/publication"
)

type Client struct {
	options        Options
	client         *http.Client
	token, channel string
}

func New(client *http.Client, token, channel string, settings ...Options) *Client {
	return &Client{options: botOptions(settings), client: botHTTPClient(client), token: token, channel: channel}
}

func botHTTPClient(client *http.Client) *http.Client {
	// Neither Bot API requests nor private message bodies may be redirected.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

func (t *Client) Send(ctx context.Context, text string) (int64, error) {
	return t.SendAnnouncement(ctx, text, "")
}

func (t *Client) SendAnnouncement(ctx context.Context, text, image string) (int64, error) {
	method, payload := announcementPayload(text, image)
	route := t.route(ctx)
	payload["chat_id"] = route.ChatID
	if route.MessageThreadID != 0 {
		payload["message_thread_id"] = route.MessageThreadID
	}
	return t.send(ctx, method, payload)
}

// The private preview and the channel use the same plain text or photo caption.
func announcementPayload(text, image string) (string, map[string]any) {
	if image != "" {
		return "sendPhoto", map[string]any{"photo": image, "caption": text}
	}
	return "sendMessage", map[string]any{"text": text, "link_preview_options": previewOptions{IsDisabled: true}}
}

func (t *Client) send(ctx context.Context, method string, data any) (int64, error) {
	route := t.route(ctx)
	if t.token == "" || route.ChatID == "" {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_configuration"}
	}
	payload, contentType, err := encodePayload(data)
	if err != nil {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_payload"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.options.apiURL()+"/bot"+t.token+"/"+method, bytes.NewReader(payload))
	if err != nil {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_configuration"}
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := t.client.Do(req)
	if err != nil {
		// Only a failed dial proves no request reached Telegram. Never expose the URL.
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			delay := time.Second
			return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "connection_not_established", RetryAfter: &delay}
		}
		return 0, &publication.SendFailure{Outcome: publication.PartUnknown, Code: "transport_outcome_unknown"}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return 0, &publication.SendFailure{Outcome: publication.PartUnknown, Code: "upstream_outcome_unknown"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024+1))
	if err != nil || len(body) > 1024*1024 {
		return 0, unknownResponse()
	}
	return decodeRouteResponse(resp.StatusCode, body, route)
}
