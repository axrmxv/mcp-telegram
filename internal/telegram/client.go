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
	"time"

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
	payload, err := json.Marshal(sendMessageRequest{ChatID: t.channel, Text: text, LinkPreviewOptions: previewOptions{IsDisabled: true}})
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
