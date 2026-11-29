package telegram

import (
	"encoding/json"
	"strconv"
	"time"

	"mcp-telegram/internal/publication"
)

type sendMessageRequest struct {
	ChatID             string          `json:"chat_id"`
	Text               string          `json:"text"`
	Entities           []messageEntity `json:"entities,omitempty"`
	LinkPreviewOptions previewOptions  `json:"link_preview_options"`
}

type messageEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url"`
}

type previewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

type sendMessageResponse struct {
	OK        *bool `json:"ok"`
	ErrorCode int   `json:"error_code"`
	Result    struct {
		MessageID int64 `json:"message_id"`
		Chat      struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
	} `json:"result"`
	Parameters struct {
		RetryAfter *int `json:"retry_after"`
	} `json:"parameters"`
}

func decodeResponse(status int, body []byte, channel string) (int64, error) {
	var data sendMessageResponse
	if json.Unmarshal(body, &data) != nil || data.OK == nil {
		return 0, unknownResponse()
	}
	if status == 200 && *data.OK && data.Result.MessageID > 0 && strconv.FormatInt(data.Result.Chat.ID, 10) == channel && data.Result.Chat.Type == "channel" {
		return data.Result.MessageID, nil
	}
	if *data.OK || data.ErrorCode != status || status < 400 || status >= 500 {
		return 0, unknownResponse()
	}
	failure := &publication.SendFailure{Outcome: publication.PartFailed, Code: "telegram_rejected_" + strconv.Itoa(status)}
	if status == 429 {
		failure.Code = "telegram_rate_limited"
		if seconds := data.Parameters.RetryAfter; seconds != nil && *seconds >= 0 && *seconds <= 10 {
			delay := time.Duration(*seconds) * time.Second
			failure.RetryAfter = &delay
		}
	}
	return 0, failure
}

func unknownResponse() *publication.SendFailure {
	return &publication.SendFailure{Outcome: publication.PartUnknown, Code: "invalid_response_outcome_unknown"}
}
