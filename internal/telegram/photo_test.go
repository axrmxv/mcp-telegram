package telegram

import (
	"encoding/json"
	"net/http"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestChannelPhotoUsesCaptionEntities(t *testing.T) {
	const text = "🧠 Читать статью 🤖\n\nЧитать статью"
	const pageURL = "https://telegra.ph/Test-12-09"
	for _, photo := range []string{"https://example.com/photo.jpg", "saved-telegram-file"} {
		t.Run(photo, func(t *testing.T) {
			client := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var payload struct {
					ChatID               string `json:"chat_id"`
					Photo, Caption, Text string
					Entities             []messageEntity `json:"caption_entities"`
				}
				if json.NewDecoder(r.Body).Decode(&payload) != nil || r.URL.Path != "/bot"+testToken+"/sendPhoto" || payload.ChatID != testChannel || payload.Photo != photo || payload.Caption != text || payload.Text != "" {
					t.Fatal("invalid photo payload", payload)
				}
				if len(payload.Entities) != 1 || payload.Entities[0].Offset != 21 || payload.Entities[0].Length != 13 || payload.Entities[0].URL != pageURL {
					t.Fatal(payload.Entities)
				}
				return response(200, `{"ok":true,"result":{"message_id":88,"chat":{"id":-100123456,"type":"channel"}}}`), nil
			})}, testToken, testChannel)
			id, err := client.SendAnnouncement(t.Context(), text, pageURL, photo)
			if err != nil || id != 88 {
				t.Fatal(id, err)
			}
		})
	}
}

func TestReviewPostSharesLinkAndPhotoRendering(t *testing.T) {
	for _, image := range []string{"", "https://example.com/photo.jpg"} {
		t.Run(image, func(t *testing.T) {
			bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				payload := decodeReviewRequest(t, r)
				assertKeyboardRemoved(t, payload["reply_markup"])
				method, field, entities := "sendMessage", "text", "entities"
				if image != "" {
					method, field, entities = "sendPhoto", "caption", "caption_entities"
				}
				if r.URL.Path != "/bot"+testToken+"/"+method || payload["chat_id"] != float64(reviewEditor) || payload[field] != "Пост\n\nЧитать статью" {
					t.Fatal(payload)
				}
				link := payload[entities].([]any)[0].(map[string]any)
				if link["url"] != "https://telegra.ph/Test-12-09" || payload["parse_mode"] != nil {
					t.Fatal(payload)
				}
				result := reviewMessage(99).(map[string]any)
				if image != "" {
					if payload["photo"] != image {
						t.Fatal(payload)
					}
					result["photo"] = []map[string]any{{"file_id": "large", "width": 1080, "height": 720}, {"file_id": "small", "width": 90, "height": 60}}
				}
				return reviewResponse(result), nil
			})}, testToken, reviewEditor)
			file, err := bot.SendPost(t.Context(), "Пост\n\nЧитать статью", "https://telegra.ph/Test-12-09", image)
			if err != nil || (image != "" && file != "large") || (image == "" && file != "") {
				t.Fatal(file, err)
			}
		})
	}
}

func TestReviewPhotoRequiresPhotoReceipt(t *testing.T) {
	bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return reviewResponse(reviewMessage(99)), nil
	})}, testToken, reviewEditor)
	_, err := bot.SendPost(t.Context(), "Пост\n\nЧитать статью", "https://telegra.ph/Test-12-09", "https://example.com/image.jpg")
	if publication.SafeError(err) != "invalid_review_response" {
		t.Fatal("photo without a file receipt accepted", err)
	}
}
