package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
)

func (b *ReviewBot) PreviewTransfer(ctx context.Context, source publication.Route, id int64) error {
	var receipt struct {
		ID int64 `json:"message_id"`
	}
	if err := b.request(ctx, "copyMessage", map[string]any{"chat_id": b.editor, "from_chat_id": source.ChatID, "message_id": id, "protect_content": true}, &receipt); err != nil {
		return err
	}
	if receipt.ID <= 0 {
		return publication.Code("invalid_review_response")
	}
	return nil
}

func (b *ReviewBot) PreviewOperation(ctx context.Context, r operations.Request) error {
	if r.Action == "edit_media" {
		method := map[string]string{"photo": "sendPhoto", "video": "sendVideo", "document": "sendDocument", "audio": "sendAudio", "animation": "sendAnimation"}[r.MediaType]
		if method == "" {
			return publication.Code("invalid_operation")
		}
		_, e := b.send(ctx, method, map[string]any{"chat_id": b.editor, r.MediaType: r.FileID, "caption": r.Text})
		return e
	}
	text := r.Text
	if text == "" {
		text = "Удалить подпись"
	}
	_, e := b.Send(ctx, text, nil, false)
	return e
}

// Apply issues exactly one request per source message. In particular we use
// deleteMessage, since the batch endpoint silently skips missing messages.
func (t *Client) Apply(ctx context.Context, r operations.Request, id int64, from publication.Route, to *publication.Route) operations.Result {
	result := operations.Result{ID: id, State: "failed", Error: "invalid_operation"}
	p := map[string]any{"chat_id": from.ChatID, "message_id": id}
	var method string
	switch r.Action {
	case "edit_text":
		method = "editMessageText"
		p["text"] = r.Text
		p["link_preview_options"] = previewOptions{IsDisabled: true}
	case "edit_caption":
		method = "editMessageCaption"
		p["caption"] = r.Text
	case "edit_media":
		method = "editMessageMedia"
		p["media"] = map[string]string{"type": r.MediaType, "media": r.FileID, "caption": r.Text}
	case "copy", "forward":
		if to == nil {
			return result
		}
		method = r.Action + "Message"
		p["from_chat_id"] = from.ChatID
		p["chat_id"] = to.ChatID
		if to.MessageThreadID != 0 {
			p["message_thread_id"] = to.MessageThreadID
		}
	case "pin":
		method = "pinChatMessage"
		p["disable_notification"] = true
	case "unpin":
		method = "unpinChatMessage"
	case "delete":
		method = "deleteMessage"
	case "react":
		method = "setMessageReaction"
		reactions := []map[string]string{}
		if r.Emoji != "" {
			reactions = append(reactions, map[string]string{"type": "emoji", "emoji": r.Emoji})
		}
		p["reaction"] = reactions
	default:
		return result
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return result
	}
	req, e := http.NewRequestWithContext(ctx, "POST", t.options.apiURL()+"/bot"+t.token+"/"+method, bytes.NewReader(raw))
	if e != nil {
		return result
	}
	req.Header.Set("Content-Type", "application/json")
	result.State = "needs_review"
	result.Error = "operation_outcome_unknown"
	resp, e := t.client.Do(req)
	if e != nil {
		return result
	}
	defer resp.Body.Close()
	data, e := io.ReadAll(io.LimitReader(resp.Body, 1048577))
	if e != nil || len(data) > 1048576 {
		return result
	}
	var envelope struct {
		OK     *bool           `json:"ok"`
		Code   int             `json:"error_code"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(data, &envelope) != nil || envelope.OK == nil {
		return result
	}
	if !*envelope.OK && resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode == envelope.Code {
		result.State = "failed"
		result.Error = "telegram_rejected_" + strconv.Itoa(envelope.Code)
		return result
	}
	if !*envelope.OK || resp.StatusCode != 200 {
		return result
	}
	if r.IsEdit() || to != nil {
		var m struct {
			ID     int64 `json:"message_id"`
			Thread int64 `json:"message_thread_id"`
			Topic  bool  `json:"is_topic_message"`
			Chat   struct {
				ID   int64
				Type string
			}
		}
		if json.Unmarshal(envelope.Result, &m) != nil || m.ID <= 0 {
			return result
		}
		route := from
		if to != nil {
			route = *to
		} else if m.ID != id {
			return result
		}
		// copyMessage returns only MessageId, not a destination object.
		if r.Action != "copy" && !validRoute(route, m.Chat.ID, m.Chat.Type, m.Thread, m.Topic) {
			return result
		}
		result.Output = m.ID
	} else if string(envelope.Result) != "true" {
		return result
	}
	result.State = "succeeded"
	result.Error = ""
	return result
}
