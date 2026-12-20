package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
)

func TestOperationAPI(t *testing.T) {
	from := publication.Route{ChatID: "-23", Type: "group"}
	to := publication.Route{ChatID: "-1000000000044", Type: "supergroup", MessageThreadID: 5}
	for _, tc := range []struct {
		action, method, response, status string
		code                             int
	}{
		{"delete", "deleteMessage", "true", "succeeded", 200},
		{"pin", "pinChatMessage", "true", "succeeded", 200},
		{"unpin", "unpinChatMessage", "false", "needs_review", 200},
		{"react", "setMessageReaction", "true", "succeeded", 200},
		{"edit_text", "editMessageText", `{"chat":{"id":-23,"type":"group"},"message_id":123}`, "succeeded", 200},
		{"edit_caption", "editMessageCaption", `{"chat":{"id":-23,"type":"group"},"message_id":124}`, "needs_review", 200},
		{"edit_media", "editMessageMedia", "true", "needs_review", 200},
		{"copy", "copyMessage", `{"message_id":45}`, "succeeded", 200},
		{"forward", "forwardMessage", `{"chat":{"id":-1000000000044,"type":"supergroup"},"message_id":44,"message_thread_id":4}`, "needs_review", 200},
		{"forward", "forwardMessage", `{"chat":{"id":-1000000000044,"type":"supergroup"},"message_id":44,"message_thread_id":5}`, "needs_review", 200},
		{"forward", "forwardMessage", `{"chat":{"id":-1000000000044,"type":"supergroup"},"message_id":44,"is_topic_message":true,"message_thread_id":5}`, "succeeded", 200},
		{"pin", "pinChatMessage", "null", "failed", 403},
		{"delete", "deleteMessage", "null", "needs_review", 500},
	} {
		t.Run(tc.method, func(t *testing.T) {
			var target *publication.Route
			if tc.action == "copy" || tc.action == "forward" {
				target = &to
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if r.Method != "POST" || r.URL.Path != "/bottest/"+tc.method || json.NewDecoder(r.Body).Decode(&body) != nil || body["message_id"] != float64(123) {
					t.Error("wrong request")
				}
				if target != nil && (body["chat_id"] != to.ChatID || body["from_chat_id"] != from.ChatID || body["message_thread_id"] != float64(5)) {
					t.Error("wrong transfer route")
				}
				w.WriteHeader(tc.code)
				fmt.Fprintf(w, `{"ok":%t,"error_code":%d,"result":%s}`, tc.code == 200, tc.code, tc.response)
			}))
			defer api.Close()
			c := New(api.Client(), "test", "", Options{BaseURL: api.URL})
			result := c.Apply(t.Context(), operations.Request{Action: tc.action}, 123, from, target)
			if result.State != tc.status {
				t.Fatal(result)
			}
		})
	}
}
