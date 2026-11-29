package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type ReviewBot struct {
	client   *http.Client
	token    string
	editor   int64
	mu       sync.Mutex
	lastSend time.Time
}

var _ approval.Bot = (*ReviewBot)(nil)

func NewReviewBot(client *http.Client, token string, editor int64) *ReviewBot {
	c := *client
	c.Timeout = 35 * time.Second
	// Bot tokens are part of Telegram URLs. Never follow redirects, even when a
	// caller supplies a permissive HTTP client.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ReviewBot{client: &c, token: token, editor: editor}
}
func (b *ReviewBot) request(ctx context.Context, method string, payload, result any) error {
	if b.editor <= 0 || b.token == "" {
		return publication.Code("invalid_review_configuration")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return publication.Code("invalid_review_request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+b.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return publication.Code("invalid_review_request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return publication.Code("telegram_review_transport_error")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024+1))
	if err != nil || len(raw) > 2*1024*1024 {
		return publication.Code("invalid_review_response")
	}
	var envelope struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return publication.Code("invalid_review_response")
	}
	if resp.StatusCode != 200 || !envelope.OK {
		return publication.Code("telegram_review_rejected_" + strconv.Itoa(resp.StatusCode))
	}
	if result != nil && json.Unmarshal(envelope.Result, result) != nil {
		return publication.Code("invalid_review_response")
	}
	return nil
}
func (b *ReviewBot) Send(ctx context.Context, text string, buttons [][]approval.Button, forceReply bool) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if delay := time.Until(b.lastSend.Add(1100 * time.Millisecond)); delay > 0 {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(delay):
		}
	}
	b.lastSend = time.Now()
	payload := map[string]any{"chat_id": b.editor, "text": text, "link_preview_options": previewOptions{IsDisabled: true}}
	if len(buttons) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": buttons}
	} else if forceReply {
		payload["reply_markup"] = map[string]any{"force_reply": true, "input_field_placeholder": "Ваш ответ боту"}
	}
	var message approval.Message
	if err := b.request(ctx, "sendMessage", payload, &message); err != nil {
		return 0, err
	}
	if message.ID <= 0 || message.Chat.ID != b.editor || message.Chat.Type != "private" {
		return 0, publication.Code("invalid_review_recipient")
	}
	return message.ID, nil
}
func (b *ReviewBot) Edit(ctx context.Context, id int64, text string) error {
	if id <= 0 {
		return publication.Code("invalid_message_id")
	}
	var message approval.Message
	err := b.request(ctx, "editMessageText", map[string]any{"chat_id": b.editor, "message_id": id, "text": text, "link_preview_options": previewOptions{IsDisabled: true}, "reply_markup": map[string]any{"inline_keyboard": [][]approval.Button{}}}, &message)
	if err != nil {
		return err
	}
	if message.ID != id || message.Chat.ID != b.editor || message.Chat.Type != "private" {
		return publication.Code("invalid_review_recipient")
	}
	return nil
}
func (b *ReviewBot) Answer(ctx context.Context, id, text string) error {
	return b.request(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}
func (b *ReviewBot) Poll(ctx context.Context, offset int64) ([]approval.Update, error) {
	var updates []approval.Update
	err := b.request(ctx, "getUpdates", map[string]any{"offset": offset, "limit": 20, "timeout": 20, "allowed_updates": []string{"message", "callback_query"}}, &updates)
	return updates, err
}
func (b *ReviewBot) SetMenu(ctx context.Context) error {
	commands := []map[string]string{{"command": "start", "description": "Открыть меню согласований"}, {"command": "pending", "description": "Черновики на согласовании"}, {"command": "model", "description": "Выбрать модель для правок"}, {"command": "status", "description": "Состояние бота и очередь"}, {"command": "cancel", "description": "Отменить ввод правок"}, {"command": "help", "description": "Как согласовать и изменить публикацию"}}
	if err := b.request(ctx, "setMyCommands", map[string]any{"commands": commands, "scope": map[string]any{"type": "chat", "chat_id": b.editor}}, nil); err != nil {
		return err
	}
	return b.request(ctx, "setChatMenuButton", map[string]any{"chat_id": b.editor, "menu_button": map[string]string{"type": "commands"}}, nil)
}
func (b *ReviewBot) ReadTextFile(ctx context.Context, doc approval.Document) (string, error) {
	const maxSize = 96 * 1024
	if doc.FileID == "" || doc.Size < 0 || doc.Size > maxSize || strings.ToLower(path.Ext(doc.Name)) != ".txt" {
		return "", publication.Code("invalid_edit_file")
	}
	var file struct {
		Path string `json:"file_path"`
		Size int64  `json:"file_size"`
	}
	if err := b.request(ctx, "getFile", map[string]string{"file_id": doc.FileID}, &file); err != nil {
		return "", err
	}
	if file.Path == "" || file.Path == "." || file.Size < 0 || file.Size > maxSize || path.Clean(file.Path) != file.Path || strings.HasPrefix(file.Path, "/") || strings.Contains(file.Path, "\\") || strings.Contains(file.Path, "..") {
		return "", publication.Code("invalid_edit_file")
	}
	segments := strings.Split(file.Path, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.telegram.org/file/bot"+b.token+"/"+strings.Join(segments, "/"), nil)
	if err != nil {
		return "", publication.Code("invalid_edit_file")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return "", publication.Code("edit_file_download_failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", publication.Code("edit_file_download_failed")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || len(raw) > maxSize || !utf8.Valid(raw) {
		return "", publication.Code("invalid_edit_file")
	}
	return strings.TrimPrefix(string(raw), "\ufeff"), nil
}
