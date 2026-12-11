package telegram

import (
	"net/http"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func TestEditMenuUsesInlineKeyboardInTheSamePrivateMessage(t *testing.T) {
	bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := decodeReviewRequest(t, r)
		if r.URL.Path != "/bot"+testToken+"/editMessageText" || body["chat_id"] != float64(reviewEditor) || body["message_id"] != float64(42) || body["text"] != "Меню" {
			t.Fatal(body)
		}
		markup := body["reply_markup"].(map[string]any)
		if len(markup) != 1 || markup["keyboard"] != nil || markup["remove_keyboard"] != nil {
			t.Fatal("mixed reply and inline keyboards", markup)
		}
		button := markup["inline_keyboard"].([]any)[0].([]any)[0].(map[string]any)
		if button["callback_data"] != "menu:pending" {
			t.Fatal(button)
		}
		return reviewResponse(reviewMessage(42)), nil
	})}, testToken, reviewEditor)
	if err := bot.EditMenu(t.Context(), 42, "Меню", [][]approval.Button{{{Text: approval.MenuPending, Data: "menu:pending"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestEditMenuOnlyIgnoresUnchangedMessage(t *testing.T) {
	for _, unchanged := range []bool{false, true} {
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if unchanged {
				return response(400, `{"ok":false,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same"}`), nil
			}
			return response(400, `{"ok":false,"description":"Bad Request: message to edit not found"}`), nil
		})}, testToken, reviewEditor)
		err := bot.EditMenu(t.Context(), 42, "Меню", [][]approval.Button{{{Text: "Меню", Data: "menu:home"}}})
		if unchanged && err != nil || !unchanged && publication.SafeError(err) != "telegram_review_rejected_400" {
			t.Fatal("menu edit swallowed an unrelated error or rejected a repeated click", err)
		}
	}
}
