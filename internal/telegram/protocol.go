package telegram

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"mcp-telegram/internal/publication"
)

type previewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

type sendMessageResponse struct {
	OK        *bool `json:"ok"`
	ErrorCode int   `json:"error_code"`
	Result    struct {
		ThreadID  int64 `json:"message_thread_id"`
		Topic     bool  `json:"is_topic_message"`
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
	return decodeRouteResponse(status, body, publication.Route{ChatID: channel, Type: "channel"})
}

func (t *Client) route(ctx context.Context) publication.Route {
	if route, ok := publication.RouteFromContext(ctx); ok {
		return route
	}
	return publication.Route{ChatID: t.channel, Type: "channel"}
}

func validRoute(route publication.Route, id int64, typ string, thread int64, topic bool) bool {
	if strconv.FormatInt(id, 10) != route.ChatID || typ != route.Type {
		return false
	}
	if route.MessageThreadID != 0 {
		return topic && route.MessageThreadID == thread
	}
	return !topic
}

func decodeRouteResponse(status int, body []byte, route publication.Route) (int64, error) {
	var data sendMessageResponse
	if json.Unmarshal(body, &data) != nil || data.OK == nil {
		return 0, unknownResponse()
	}
	if status == 200 && *data.OK && data.Result.MessageID > 0 && validRoute(route, data.Result.Chat.ID, data.Result.Chat.Type, data.Result.ThreadID, data.Result.Topic) {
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
