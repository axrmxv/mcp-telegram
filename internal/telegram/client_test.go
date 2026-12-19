package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"mcp-telegram/internal/publication"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

const testToken = "synthetic-token-for-local-tests"
const testChannel = "-100123456"

func TestSendRequiresConfigurationAndDoesNotFollowRedirects(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.telegram.org" {
			t.Fatal("followed redirect")
		}
		resp := response(http.StatusTemporaryRedirect, "")
		resp.Header.Set("Location", "https://other.example/send")
		return resp, nil
	})}
	for _, c := range []*Client{New(client, "", testChannel), New(client, testToken, "")} {
		_, err := c.Send(t.Context(), "post")
		var failure *publication.SendFailure
		if !errors.As(err, &failure) || failure.Outcome != publication.PartFailed || calls != 0 {
			t.Fatal(err, calls)
		}
	}
	_, err := New(client, testToken, testChannel).Send(t.Context(), "post")
	var failure *publication.SendFailure
	if !errors.As(err, &failure) || failure.Outcome != publication.PartUnknown || calls != 1 || client.CheckRedirect != nil {
		t.Fatal(err, calls)
	}
}

func TestAnnouncementLinksOnlyFinalCaptionInUTF16(t *testing.T) {
	const pageURL = "https://telegra.ph/AI-Agents-11-29"
	// The first part has 2 + 1 + 13 + 1 + 2 + 2 UTF-16 units.
	const text = "🧠 Читать статью 🤖\n\nЧитать статью"
	calls := 0
	client := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var payload sendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if r.Method != "POST" || r.URL.Path != "/bot"+testToken+"/sendMessage" || payload.ChatID != testChannel || payload.Text != text || len(payload.Entities) != 1 {
			t.Fatal("unexpected announcement request")
		}
		if e := payload.Entities[0]; e.Type != "text_link" || e.Offset != 21 || e.Length != 13 || e.URL != pageURL {
			t.Fatalf("incorrect link entity: %+v", e)
		}
		return response(200, `{"ok":true,"result":{"message_id":18,"chat":{"id":-100123456,"type":"channel"}}}`), nil
	})}, testToken, testChannel)
	id, err := client.SendAnnouncement(context.Background(), text, pageURL, "")
	if id != 18 || err != nil || calls != 1 {
		t.Fatal(id, err, calls)
	}
}

func TestTelegramPayload(t *testing.T) {
	text := "<b>literal</b> & https://go.dev/?a=1&b=2\r\n😀"
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.telegram.org" || r.Method != "POST" || r.Header.Get("Idempotency-Key") != "" {
			t.Fatal("wrong request")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload["text"] != text || payload["chat_id"] != testChannel || payload["parse_mode"] != nil || len(payload) != 3 {
			t.Fatal(payload)
		}
		if payload["link_preview_options"].(map[string]any)["is_disabled"] != true {
			t.Fatal(payload)
		}
		return response(200, `{"ok":true,"result":{"message_id":17,"chat":{"id":-100123456,"type":"channel"}}}`), nil
	})}
	id, err := New(client, testToken, testChannel).Send(context.Background(), text)
	if err != nil || id != 17 {
		t.Fatal(id, err)
	}
}

func TestTelegramFailureClassification(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		err     error
		outcome string
		retry   bool
	}{
		{"dial", 0, "", &net.OpError{Op: "dial", Err: errors.New("token in URL")}, "failed", true},
		{"timeout", 0, "", context.DeadlineExceeded, "unknown", false},
		{"server", 503, `{"ok":false,"error_code":503}`, nil, "unknown", false},
		{"forbidden", 403, `{"ok":false,"error_code":403}`, nil, "failed", false},
		{"rate", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`, nil, "failed", true},
		{"long_wait", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":99}}`, nil, "failed", false},
		{"mismatched_code", 403, `{"ok":false,"error_code":400}`, nil, "unknown", false},
		{"redirect", 302, `{}`, nil, "unknown", false},
		{"malformed", 200, `<html>`, nil, "unknown", false},
		{"null", 200, `null`, nil, "unknown", false},
		{"missing_id", 200, `{"ok":true,"result":{}}`, nil, "unknown", false},
		{"wrong_chat", 200, `{"ok":true,"result":{"message_id":17,"chat":{"id":-100999,"type":"channel"}}}`, nil, "unknown", false},
		{"wrong_type", 200, `{"ok":true,"result":{"message_id":17,"chat":{"id":-100123456,"type":"group"}}}`, nil, "unknown", false},
		{"oversized", 200, strings.Repeat("x", 1024*1024+1), nil, "unknown", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.err != nil {
					return nil, tc.err
				}
				return response(tc.status, tc.body), nil
			})}
			_, err := New(client, testToken, testChannel).Send(context.Background(), "test")
			var failure *publication.SendFailure
			if !errors.As(err, &failure) || string(failure.Outcome) != tc.outcome || (failure.RetryAfter != nil) != tc.retry {
				t.Fatal(err)
			}
			if strings.Contains(err.Error(), "token") {
				t.Fatal("raw error leaked")
			}
		})
	}
}
