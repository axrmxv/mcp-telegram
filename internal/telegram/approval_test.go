package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

const reviewEditor int64 = 123456789

func TestReviewCancelWhileAnotherSendIsInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			close(entered)
			<-release
			return reviewResponse(reviewMessage(42)), nil
		})}, testToken, reviewEditor)
		first := make(chan error, 1)
		go func() {
			_, err := bot.Send(t.Context(), "first", nil, false)
			first <- err
		}()
		<-entered
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := bot.Send(ctx, "second", nil, false)
		close(release)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("canceled send did not leave queue", err)
		}
		if err := <-first; err != nil {
			t.Fatal(err)
		}
	})
}

func reviewResponse(value any) *http.Response {
	raw, _ := json.Marshal(map[string]any{"ok": true, "result": value})
	return response(http.StatusOK, string(raw))
}
func reviewMessage(id int64) any {
	return map[string]any{"message_id": id, "chat": map[string]any{"id": reviewEditor, "type": "private"}}
}
func decodeReviewRequest(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	if r.URL.Host != "api.telegram.org" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		t.Fatal("unexpected review request")
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestReviewSendUsesDesignatedPrivateChatAndLiteralText(t *testing.T) {
	for _, mode := range []string{"buttons", "force_reply", "plain"} {
		t.Run(mode, func(t *testing.T) {
			text := "Пост <b>без форматирования</b> & emoji 🧠\r\nhttps://go.dev/"
			buttons := [][]approval.Button{{{Text: "Опубликовать", Data: "approve:abcdef"}, {Text: "Изменить пост", Data: "post:abcdef"}}}
			if mode != "buttons" {
				buttons = nil
			}
			calls := 0
			bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				body := decodeReviewRequest(t, r)
				if r.URL.Path != "/bot"+testToken+"/sendMessage" || body["chat_id"] != float64(reviewEditor) || body["text"] != text || body["parse_mode"] != nil {
					t.Fatal("changed target or content", body)
				}
				if body["link_preview_options"].(map[string]any)["is_disabled"] != true {
					t.Fatal("link previews enabled")
				}
				switch mode {
				case "buttons":
					markup := body["reply_markup"].(map[string]any)
					rows := markup["inline_keyboard"].([]any)
					row := rows[0].([]any)
					if row[0].(map[string]any)["callback_data"] != "approve:abcdef" || row[1].(map[string]any)["text"] != "Изменить пост" {
						t.Fatal("wrong editor actions")
					}
				case "force_reply":
					if body["reply_markup"].(map[string]any)["force_reply"] != true {
						t.Fatal("reply was not bound to the prompt")
					}
				case "plain":
					assertKeyboardRemoved(t, body["reply_markup"])
				}
				return reviewResponse(reviewMessage(42)), nil
			})}, testToken, reviewEditor)
			id, err := bot.Send(t.Context(), text, buttons, mode == "force_reply")
			if err != nil || id != 42 || calls != 1 {
				t.Fatal(id, err, calls)
			}
		})
	}
}

func TestReviewRejectsWrongSendReceipt(t *testing.T) {
	for _, bad := range []any{
		map[string]any{"message_id": 1, "chat": map[string]any{"id": reviewEditor + 1, "type": "private"}},
		map[string]any{"message_id": 1, "chat": map[string]any{"id": reviewEditor, "type": "channel"}},
		map[string]any{"message_id": 0, "chat": map[string]any{"id": reviewEditor, "type": "private"}},
	} {
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return reviewResponse(bad), nil })}, testToken, reviewEditor)
		if _, err := bot.Send(t.Context(), "draft", nil, false); publication.SafeError(err) != "invalid_review_recipient" {
			t.Fatal("accepted invalid receipt", err)
		}
	}
}

func TestReviewPollRequestsOnlyMessageAndCallbackUpdates(t *testing.T) {
	bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := decodeReviewRequest(t, r)
		if r.URL.Path != "/bot"+testToken+"/getUpdates" || body["offset"] != float64(918) || body["timeout"] != float64(20) || body["limit"] != float64(20) {
			t.Fatal(body)
		}
		allowed := body["allowed_updates"].([]any)
		if len(allowed) != 2 || allowed[0] != "message" || allowed[1] != "callback_query" {
			t.Fatal(allowed)
		}
		return response(200, `{"ok":true,"result":[{"update_id":918,"callback_query":{"id":"callback-id","from":{"id":123456789},"message":{"message_id":42,"chat":{"id":123456789,"type":"private"}},"data":"approve:token"}},{"update_id":919,"message":{"message_id":44,"from":{"id":123456789},"chat":{"id":123456789,"type":"private"},"reply_to_message":{"message_id":43},"document":{"file_id":"file-key","file_name":"article.txt","file_size":123}}}]}`), nil
	})}, testToken, reviewEditor)
	updates, err := bot.Poll(t.Context(), 918)
	if err != nil || len(updates) != 2 || updates[0].Callback.Data != "approve:token" || updates[1].Message.Reply.ID != 43 || updates[1].Message.Document.FileID != "file-key" {
		t.Fatal(updates, err)
	}
	if bot.client.Timeout.Seconds() <= 20 {
		t.Fatal("HTTP timeout shorter than poll")
	}
}

func TestReviewMenuAndCompletionUseAssignedEditor(t *testing.T) {
	var methods []string
	bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := decodeReviewRequest(t, r)
		method := strings.TrimPrefix(r.URL.Path, "/bot"+testToken+"/")
		methods = append(methods, method)
		switch method {
		case "setMyCommands":
			if body["scope"].(map[string]any)["type"] != "default" {
				t.Fatal("commands are not global", body)
			}
			var names []string
			for _, item := range body["commands"].([]any) {
				command := item.(map[string]any)
				names = append(names, command["command"].(string))
				if command["description"] == "" {
					t.Fatal("command has no description")
				}
			}
			if strings.Join(names, ",") != "start,menu,pending,model,status,help,cancel" {
				t.Fatal("missing global commands", names)
			}
		case "deleteMyCommands":
			scope := body["scope"].(map[string]any)
			if scope["type"] != "chat" || scope["chat_id"] != float64(reviewEditor) {
				t.Fatal("menu not scoped to editor", scope)
			}
		case "setChatMenuButton":
			if body["chat_id"] != float64(reviewEditor) || body["menu_button"].(map[string]any)["type"] != "default" {
				t.Fatal(body)
			}
		case "answerCallbackQuery":
			if body["callback_query_id"] != "callback-id" || body["text"] != "Согласовано" {
				t.Fatal(body)
			}
		case "editMessageText":
			if body["chat_id"] != float64(reviewEditor) || body["message_id"] != float64(42) || body["text"] != "Опубликовано" {
				t.Fatal(body)
			}
			if len(body["reply_markup"].(map[string]any)["inline_keyboard"].([]any)) != 0 {
				t.Fatal("old decision buttons retained")
			}
			return reviewResponse(reviewMessage(42)), nil
		default:
			t.Fatal("unexpected method", method)
		}
		return reviewResponse(true), nil
	})}, testToken, reviewEditor)
	if err := bot.SetMenu(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := bot.Answer(t.Context(), "callback-id", "Согласовано"); err != nil {
		t.Fatal(err)
	}
	if err := bot.Edit(t.Context(), 42, "Опубликовано"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(methods, ",") != "setMyCommands,deleteMyCommands,setChatMenuButton,answerCallbackQuery,editMessageText" {
		t.Fatal(methods)
	}
}

func assertKeyboardRemoved(t *testing.T, value any) {
	t.Helper()
	markup, ok := value.(map[string]any)
	if !ok || markup["remove_keyboard"] != true || len(markup) != 1 {
		t.Fatal("obsolete reply keyboard was not removed", value)
	}
}

func TestPhotoReplyIsDecodedFromPolling(t *testing.T) {
	bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return response(200, `{"ok":true,"result":[{"update_id":919,"message":{"message_id":44,"from":{"id":123456789},"chat":{"id":123456789,"type":"private"},"reply_to_message":{"message_id":43},"photo":[{"file_id":"largest","width":1080,"height":720},{"file_id":"small","width":90,"height":60}]}}]}`), nil
	})}, testToken, reviewEditor)
	updates, err := bot.Poll(t.Context(), 919)
	if err != nil || len(updates) != 1 || updates[0].Message.Reply.ID != 43 || updates[0].Message.LargestPhotoFileID() != "largest" {
		t.Fatal(updates, err)
	}
}

func TestReviewTextFilePreservesUTF8AndCRLF(t *testing.T) {
	text := "Статья\r\n\r\nТекст с emoji 🧠 и <b>разметкой</b>."
	calls := 0
	bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			body := decodeReviewRequest(t, r)
			if body["file_id"] != "file-key" {
				t.Fatal(body)
			}
			return reviewResponse(map[string]any{"file_path": "documents/article.txt", "file_size": len(text) + 3}), nil
		}
		if r.Method != http.MethodGet || r.URL.Host != "api.telegram.org" || r.URL.Path != "/file/bot"+testToken+"/documents/article.txt" {
			t.Fatal("unsafe download")
		}
		return response(200, "\ufeff"+text), nil
	})}, testToken, reviewEditor)
	got, err := bot.ReadTextFile(t.Context(), approval.Document{FileID: "file-key", Name: "article.TXT", Size: int64(len(text) + 3)})
	if err != nil || got != text || calls != 2 {
		t.Fatal(got, err, calls)
	}
}

func TestReviewTextFileRejectsInvalidInputsAndPaths(t *testing.T) {
	for _, doc := range []approval.Document{
		{FileID: "file", Name: "article.pdf"}, {FileID: "", Name: "article.txt"}, {FileID: "file", Name: "article.txt", Size: 96*1024 + 1}, {FileID: "file", Name: "article.txt", Size: -1},
	} {
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected network request"); return nil, nil })}, testToken, reviewEditor)
		if _, err := bot.ReadTextFile(t.Context(), doc); publication.SafeError(err) != "invalid_edit_file" {
			t.Fatal(err)
		}
	}
	for _, filePath := range []string{"", ".", "../secret.txt", "/absolute.txt", "documents/../secret.txt", "documents\\secret.txt", "documents//file.txt"} {
		t.Run(filePath, func(t *testing.T) {
			calls := 0
			bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return reviewResponse(map[string]any{"file_path": filePath}), nil
			})}, testToken, reviewEditor)
			_, err := bot.ReadTextFile(t.Context(), approval.Document{FileID: "key", Name: "draft.txt"})
			if publication.SafeError(err) != "invalid_edit_file" || calls != 1 {
				t.Fatal(err, calls)
			}
		})
	}
	for _, body := range []string{string([]byte{0xff, 0xfe}), strings.Repeat("x", 96*1024+1)} {
		calls := 0
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return reviewResponse(map[string]any{"file_path": "documents/file.txt"}), nil
			}
			return response(200, body), nil
		})}, testToken, reviewEditor)
		if _, err := bot.ReadTextFile(t.Context(), approval.Document{FileID: "key", Name: "draft.txt"}); publication.SafeError(err) != "invalid_edit_file" {
			t.Fatal(err)
		}
	}
}

func TestReviewNeverFollowsRedirects(t *testing.T) {
	for _, download := range []bool{false, true} {
		t.Run(fmt.Sprint(download), func(t *testing.T) {
			calls := 0
			supplied := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "api.telegram.org" {
					t.Fatal("followed redirect to another host")
				}
				if download && calls == 1 {
					return reviewResponse(map[string]any{"file_path": "documents/file.txt"}), nil
				}
				resp := response(302, `{"ok":false}`)
				resp.Header.Set("Location", "https://other.example/collect")
				return resp, nil
			})}
			bot := NewReviewBot(supplied, testToken, reviewEditor)
			var err error
			if download {
				_, err = bot.ReadTextFile(t.Context(), approval.Document{FileID: "key", Name: "draft.txt"})
			} else {
				_, err = bot.Send(t.Context(), "private draft", nil, false)
			}
			wantCalls := 1
			if download {
				wantCalls = 2
			}
			if err == nil || calls != wantCalls {
				t.Fatal(err, calls)
			}
			if supplied.CheckRedirect != nil {
				t.Fatal("mutated caller HTTP client")
			}
		})
	}
}

func TestReviewErrorsDoNotExposeSecretsOrBodies(t *testing.T) {
	for _, tc := range []struct {
		body    string
		status  int
		failure error
	}{
		{status: 403, body: `{"ok":false,"description":"private text ` + testToken + `"}`},
		{status: 200, body: `<html>` + testToken + `</html>`},
		{status: 200, body: strings.Repeat("x", 2*1024*1024+1)},
		{failure: errors.New("request URL contains " + testToken)},
	} {
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if tc.failure != nil {
				return nil, tc.failure
			}
			return response(tc.status, tc.body), nil
		})}, testToken, reviewEditor)
		_, err := bot.Send(context.Background(), "draft", nil, false)
		if err == nil || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "private text") || publication.SafeError(err) != err.Error() {
			t.Fatal("unsafe error", err)
		}
	}
	for _, editor := range []int64{0, -100123456} {
		bot := NewReviewBot(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("sent to invalid reviewer"); return nil, nil })}, testToken, editor)
		if _, err := bot.Send(t.Context(), "draft", nil, false); publication.SafeError(err) != "invalid_review_configuration" {
			t.Fatal(err)
		}
	}
}
