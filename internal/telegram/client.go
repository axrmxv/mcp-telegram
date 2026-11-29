// Package telegram adapts the Telegram Bot API to publication delivery.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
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
	return &Client{client: client, token: token, channel: channel}
}

func (t *Client) Send(ctx context.Context, text string) (int64, error) {
	return t.sendMessage(ctx, text, nil)
}

// SendAnnouncement links the final caption produced by PreviewArticle.
func (t *Client) SendAnnouncement(ctx context.Context, text, pageURL string) (int64, error) {
	label := publication.ArticleLinkLabel
	if !strings.HasSuffix(text, "\n\n"+label) || pageURL == "" {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_announcement"}
	}
	entity := messageEntity{
		Type:   "text_link",
		Offset: utf16Length(strings.TrimSuffix(text, label)),
		Length: utf16Length(label),
		URL:    pageURL,
	}
	return t.sendMessage(ctx, text, []messageEntity{entity})
}

func utf16Length(text string) int {
	var length int
	for _, r := range text {
		length += utf16.RuneLen(r)
	}
	return length
}

func (t *Client) sendMessage(ctx context.Context, text string, entities []messageEntity) (int64, error) {
	payload, err := json.Marshal(sendMessageRequest{
		ChatID: t.channel, Text: text, Entities: entities, LinkPreviewOptions: previewOptions{IsDisabled: true},
	})
	if err != nil {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_payload"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+t.token+"/sendMessage", bytes.NewReader(payload))
	if err != nil {
		return 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "invalid_telegram_configuration"}
	}
	req.Header.Set("Content-Type", "application/json")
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
