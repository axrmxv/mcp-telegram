// Package telegram adapts the Telegram Bot API to publication delivery.
package telegram

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"

	"mcp-telegram/internal/publication"
)

type Client struct {
	client         *http.Client
	token, channel string
}

func New(client *http.Client, token, channel string) *Client {
	return &Client{client: botHTTPClient(client), token: token, channel: channel}
}

func botHTTPClient(client *http.Client) *http.Client {
	// Neither Bot API requests nor private message bodies may be redirected.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

func (t *Client) Send(ctx context.Context, text string) (int64, error) {
	return t.sendMessage(ctx, text, nil)
}

// SendAnnouncement links the final caption produced by PreviewArticle.
func (t *Client) SendAnnouncement(ctx context.Context, text, pageURL, image string) (int64, error) {
	method, payload, err := announcementPayload(text, pageURL, image)
	if err != nil {
		return 0, err
	}
	payload["chat_id"] = t.channel
	return t.send(ctx, method, payload)
}

// Used for both the private preview and the approved channel post.
func announcementPayload(text, pageURL, image string) (string, map[string]any, error) {
	label := publication.ArticleLinkLabel
	if !strings.HasSuffix(text, "\n\n"+label) || pageURL == "" {
		return "", nil, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_announcement"}
	}
	entity := messageEntity{
		Type:   "text_link",
		Offset: utf16Length(strings.TrimSuffix(text, label)),
		Length: utf16Length(label),
		URL:    pageURL,
	}
	if image != "" {
		return "sendPhoto", map[string]any{"photo": image, "caption": text, "caption_entities": []messageEntity{entity}}, nil
	}
	return "sendMessage", map[string]any{"text": text, "entities": []messageEntity{entity}, "link_preview_options": previewOptions{IsDisabled: true}}, nil
}

func utf16Length(text string) int {
	var length int
	for _, r := range text {
		length += utf16.RuneLen(r)
	}
	return length
}

func (t *Client) sendMessage(ctx context.Context, text string, entities []messageEntity) (int64, error) {
	return t.send(ctx, "sendMessage", sendMessageRequest{
		ChatID: t.channel, Text: text, Entities: entities, LinkPreviewOptions: previewOptions{IsDisabled: true},
	})
}

func (t *Client) send(ctx context.Context, method string, data any) (int64, error) {
	if t.token == "" || t.channel == "" {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_configuration"}
	}
	payload, contentType, err := encodePayload(data)
	if err != nil {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_payload"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+t.token+"/"+method, bytes.NewReader(payload))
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
	return decodeResponse(resp.StatusCode, body, t.channel)
}
