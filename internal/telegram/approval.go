package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type ReviewBot struct {
	options  Options
	client   *http.Client
	token    string
	editor   int64
	sendGate chan struct{}
	lastSend time.Time
}

var _ approval.Bot = (*ReviewBot)(nil)

func NewReviewBot(client *http.Client, token string, editor int64, settings ...Options) *ReviewBot {
	c := botHTTPClient(client)
	c.Timeout = 35 * time.Second
	return &ReviewBot{options: botOptions(settings), client: c, token: token, editor: editor, sendGate: make(chan struct{}, 1)}
}
func (b *ReviewBot) request(ctx context.Context, method string, payload, result any) error {
	if b.editor <= 0 || b.token == "" {
		return publication.Code("invalid_review_configuration")
	}
	body, contentType, err := encodePayload(payload)
	if err != nil {
		return publication.Code("invalid_review_request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.options.apiURL()+"/bot"+b.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return publication.Code("invalid_review_request")
	}
	req.Header.Set("Content-Type", contentType)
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
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return publication.Code("invalid_review_response")
	}
	if resp.StatusCode != 200 || !envelope.OK {
		if resp.StatusCode == http.StatusBadRequest && method == "editMessageText" && strings.HasPrefix(envelope.Description, "Bad Request: message is not modified") {
			return publication.Code("review_message_unchanged")
		}
		return publication.Code("telegram_review_rejected_" + strconv.Itoa(resp.StatusCode))
	}
	if result != nil && json.Unmarshal(envelope.Result, result) != nil {
		return publication.Code("invalid_review_response")
	}
	return nil
}
func (b *ReviewBot) Send(ctx context.Context, text string, buttons [][]approval.Button, forceReply bool) (int64, error) {
	payload := map[string]any{"chat_id": b.editor, "text": text, "link_preview_options": previewOptions{IsDisabled: true}}
	if len(buttons) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": buttons}
	} else if forceReply {
		payload["reply_markup"] = map[string]any{"force_reply": true, "input_field_placeholder": "Ваш ответ боту"}
	} else {
		payload["reply_markup"] = map[string]bool{"remove_keyboard": true}
	}
	message, err := b.send(ctx, "sendMessage", payload)
	return message.ID, err
}

func (b *ReviewBot) SendPost(ctx context.Context, text, image string) (string, error) {
	method, payload := announcementPayload(text, image)
	payload["chat_id"] = b.editor
	payload["reply_markup"] = map[string]bool{"remove_keyboard": true}
	message, err := b.send(ctx, method, payload)
	if err != nil || image == "" {
		return "", err
	}
	fileID := message.LargestPhotoFileID()
	if fileID == "" {
		return "", publication.Code("invalid_review_response")
	}
	return fileID, nil
}

func (b *ReviewBot) send(ctx context.Context, method string, payload map[string]any) (approval.Message, error) {
	if err := b.waitSend(ctx); err != nil {
		return approval.Message{}, err
	}
	defer func() { <-b.sendGate }()
	var message approval.Message
	if err := b.request(ctx, method, payload, &message); err != nil {
		return approval.Message{}, err
	}
	if message.ID <= 0 || message.Chat.ID != b.editor || message.Chat.Type != "private" {
		return approval.Message{}, publication.Code("invalid_review_recipient")
	}
	return message, nil
}
func (b *ReviewBot) Edit(ctx context.Context, id int64, text string) error {
	return b.EditMenu(ctx, id, text, [][]approval.Button{})
}

func (b *ReviewBot) EditMenu(ctx context.Context, id int64, text string, buttons [][]approval.Button) error {
	if id <= 0 {
		return publication.Code("invalid_message_id")
	}
	var message approval.Message
	err := b.request(ctx, "editMessageText", map[string]any{"chat_id": b.editor, "message_id": id, "text": text, "link_preview_options": previewOptions{IsDisabled: true}, "reply_markup": map[string]any{"inline_keyboard": buttons}}, &message)
	if errors.Is(err, publication.Code("review_message_unchanged")) {
		return nil // Repeated clicks may render the same menu again.
	}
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
	commands := []map[string]string{
		{"command": "start", "description": "Начать работу с ботом"},
		{"command": "menu", "description": "Открыть меню с кнопками"},
		{"command": "pending", "description": "Черновики на согласовании"},
		{"command": "model", "description": "Выбрать модель для правок"},
		{"command": "status", "description": "Состояние бота и очередь"},
		{"command": "help", "description": "Справка по согласованию"},
		{"command": "cancel", "description": "Отменить ввод правок"},
	}
	if err := b.request(ctx, "setMyCommands", map[string]any{"commands": commands, "scope": map[string]string{"type": "default"}}, nil); err != nil {
		return err
	}
	// An older per-chat list would shadow the global command catalog.
	if err := b.request(ctx, "deleteMyCommands", map[string]any{"scope": map[string]any{"type": "chat", "chat_id": b.editor}}, nil); err != nil {
		return err
	}
	return b.request(ctx, "setChatMenuButton", map[string]any{"chat_id": b.editor, "menu_button": map[string]string{"type": "default"}}, nil)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.options.apiURL()+"/file/bot"+b.token+"/"+strings.Join(segments, "/"), nil)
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

func (b *ReviewBot) waitSend(ctx context.Context) (err error) {
	// Serialize sends so a slow request can't be overtaken by a later one.
	// A canceled caller must not wait for another request's network timeout.
	select {
	case b.sendGate <- struct{}{}:
		defer func() {
			if err != nil {
				<-b.sendGate
			}
		}()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay := time.Until(b.lastSend.Add(1100 * time.Millisecond)); delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	b.lastSend = time.Now()
	return nil
}
