package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

type contentMessage struct {
	approval.Message
	ThreadID  int64             `json:"message_thread_id"`
	Topic     bool              `json:"is_topic_message"`
	Group     string            `json:"media_group_id"`
	Video     approval.Document `json:"video"`
	Animation approval.Document `json:"animation"`
	Audio     approval.Document `json:"audio"`
	Voice     approval.Document `json:"voice"`
	VideoNote approval.Document `json:"video_note"`
	Sticker   approval.Document `json:"sticker"`
}

func (m contentMessage) pin(kind string) string {
	switch kind {
	case "photo":
		return m.LargestPhotoFileID()
	case "video":
		return m.Video.FileID
	case "animation":
		return m.Animation.FileID
	case "audio":
		return m.Audio.FileID
	case "voice":
		return m.Voice.FileID
	case "video_note":
		return m.VideoNote.FileID
	case "sticker":
		return m.Sticker.FileID
	case "document":
		if m.Document != nil && m.Animation.FileID == "" {
			return m.Document.FileID
		}
	}
	return ""
}

func contentPayload(p publication.ArticlePreview, route publication.Route, items []publication.MediaItem) (string, map[string]any) {
	fields := map[string]any{"chat_id": route.ChatID}
	if route.Type != "private" {
		if route.MessageThreadID > 0 {
			fields["message_thread_id"] = route.MessageThreadID
		}
		if p.Reply != nil {
			fields["reply_parameters"] = p.Reply
		}
		if p.Silent {
			fields["disable_notification"] = true
		}
		if p.Protected {
			fields["protect_content"] = true
		}
	}
	switch {
	case p.Poll != nil:
		options := make([]map[string]string, len(p.Poll.Options))
		for i, s := range p.Poll.Options {
			options[i] = map[string]string{"text": s}
		}
		fields["question"], fields["options"], fields["allows_multiple_answers"] = p.Poll.Question, options, p.Poll.Multiple
		return "sendPoll", fields
	case p.Location != nil:
		fields["latitude"], fields["longitude"] = p.Location.Latitude, p.Location.Longitude
		return "sendLocation", fields
	case p.Venue != nil:
		fields["latitude"], fields["longitude"] = p.Venue.Latitude, p.Venue.Longitude
		fields["title"], fields["address"] = p.Venue.Title, p.Venue.Address
		return "sendVenue", fields
	case p.Contact != nil:
		fields["phone_number"], fields["first_name"], fields["last_name"] = p.Contact.Phone, p.Contact.FirstName, p.Contact.LastName
		return "sendContact", fields
	case len(items) == 0:
		fields["text"] = p.Announcement
		fields["link_preview_options"] = previewOptions{IsDisabled: !p.LinkPreview}
		if len(p.Entities) > 0 {
			fields["entities"] = p.Entities
		}
		return "sendMessage", fields
	}
	caption := func(dst map[string]any) {
		if p.Announcement != "" {
			dst["caption"] = p.Announcement
		}
		if len(p.Entities) > 0 {
			dst["caption_entities"] = p.Entities
		}
	}
	if len(items) == 1 {
		item := items[0]
		method := map[string]string{"photo": "sendPhoto", "video": "sendVideo", "document": "sendDocument", "animation": "sendAnimation", "audio": "sendAudio", "voice": "sendVoice", "video_note": "sendVideoNote", "sticker": "sendSticker"}[item.Type]
		fields[item.Type] = item.FileID
		caption(fields)
		return method, fields
	}
	media := make([]map[string]any, len(items))
	for i, m := range items {
		media[i] = map[string]any{"type": m.Type, "media": m.FileID}
	}
	caption(media[0])
	fields["media"] = media
	return "sendMediaGroup", fields
}

func decodeContent(status int, raw []byte, route publication.Route, items []publication.MediaItem) ([]int64, []string, error) {
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if status != http.StatusOK {
		_, err := decodeRouteResponse(status, raw, route)
		return nil, nil, err
	}
	if json.Unmarshal(raw, &env) != nil || !env.OK {
		return nil, nil, unknownResponse()
	}
	var messages []contentMessage
	album := len(items) > 1
	if album {
		if json.Unmarshal(env.Result, &messages) != nil {
			return nil, nil, unknownResponse()
		}
	} else {
		messages = make([]contentMessage, 1)
		if json.Unmarshal(env.Result, &messages[0]) != nil {
			return nil, nil, unknownResponse()
		}
	}
	ok := len(messages) == max(1, len(items))
	var ids []int64
	var pins []string
	var previous int64
	for i, m := range messages {
		if i >= max(1, len(items)) || m.ID <= previous || !validRoute(route, m.Chat.ID, m.Chat.Type, m.ThreadID, m.Topic) {
			ok = false
			continue
		}
		if album && (m.Group == "" || m.Group != messages[0].Group) {
			ok = false
			continue
		}
		if len(items) > 0 {
			pin := m.pin(items[i].Type)
			if !publication.ValidImageFileID(pin) {
				ok = false
				continue
			}
			pins = append(pins, pin)
		}
		previous = m.ID
		ids = append(ids, m.ID)
	}
	if !ok {
		return ids, nil, unknownResponse()
	}
	return ids, pins, nil
}

func (t *Client) sendContent(ctx context.Context, route publication.Route, p publication.ArticlePreview, pinned string) ([]int64, []string, error) {
	beforeSend := func(err error) ([]int64, []string, error) {
		return nil, nil, &publication.SendFailure{Outcome: publication.PartFailed, Code: publication.SafeError(err)}
	}
	if route.ChatID == "" || t.token == "" {
		return beforeSend(publication.Code("invalid_telegram_configuration"))
	}
	ctx, cancel := context.WithTimeout(ctx, t.options.UploadTimeout)
	defer cancel()
	items, files, err := t.options.prepareMedia(ctx, p, pinned)
	if err != nil {
		return beforeSend(err)
	}
	method, fields := contentPayload(p, route, items)
	if method == "" {
		return beforeSend(publication.Code("invalid_media_type"))
	}
	req, cleanup, err := t.options.contentRequest(ctx, t.options.apiURL()+"/bot"+t.token+"/"+method, fields, files)
	defer cleanup()
	if err != nil {
		return beforeSend(err)
	}
	client := *t.client
	if len(files) > 0 {
		client.Timeout = t.options.UploadTimeout
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, &publication.SendFailure{Outcome: publication.PartUnknown, Code: "transport_outcome_unknown"}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, nil, unknownResponse()
	}
	return decodeContent(resp.StatusCode, raw, route, items)
}

func (t *Client) SendContent(ctx context.Context, p publication.ArticlePreview, pinned string) ([]int64, error) {
	ids, _, err := t.sendContent(ctx, t.route(ctx), p, pinned)
	return ids, err
}

func (b *ReviewBot) SendReviewContent(ctx context.Context, p publication.ArticlePreview, pinned string) (string, error) {
	if b.editor <= 0 {
		return "", publication.Code("invalid_review_configuration")
	}
	if err := b.waitSend(ctx); err != nil {
		return "", err
	}
	defer func() { <-b.sendGate }()
	t := Client{client: b.client, token: b.token, options: b.options}
	route := publication.Route{ChatID: strconv.FormatInt(b.editor, 10), Type: "private"}
	_, pins, err := t.sendContent(ctx, route, p, pinned)
	if err != nil {
		return "", publication.Code("review_content_failed")
	}
	if len(pins) == 0 {
		return "", nil
	}
	if p.PhotoSource() != "" {
		return pins[0], nil
	}
	raw, err := json.Marshal(pins)
	return string(raw), err
}
