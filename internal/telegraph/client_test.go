package telegraph

import (
	"context"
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
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestCreatePageDoesNotForwardFormToRedirect(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.telegra.ph" {
			t.Fatal("followed redirect")
		}
		resp := response(http.StatusPermanentRedirect, "")
		resp.Header.Set("Location", "https://other.example/page")
		return resp, nil
	})}
	_, _, err := New(client, "test-token").CreatePage(t.Context(), "Title", []byte("[]"))
	var failure *publication.SendFailure
	if !errors.As(err, &failure) || failure.Outcome != publication.PartUnknown || calls != 1 || client.CheckRedirect != nil {
		t.Fatal(err, calls)
	}
}

func TestCreatePage(t *testing.T) {
	const token = "synthetic-token"
	const title = "AI & MCP"
	const content = `[{"tag":"p","children":["Вызов + ответ"]}]`
	calls := 0
	client := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != "https://api.telegra.ph/createPage" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Fatal("unexpected Telegraph endpoint, method or content type")
		}
		if err := r.ParseForm(); err != nil || len(r.PostForm) != 3 || r.PostForm.Get("access_token") != token || r.PostForm.Get("title") != title || r.PostForm.Get("content") != content {
			t.Fatal("unexpected Telegraph form")
		}
		return response(200, `{"ok":true,"result":{"path":"AI-11-29","url":"https://telegra.ph/AI-11-29"}}`), nil
	})}, token)
	path, pageURL, err := client.CreatePage(context.Background(), title, []byte(content))
	if err != nil || path != "AI-11-29" || pageURL != "https://telegra.ph/AI-11-29" || calls != 1 {
		t.Fatal(path, pageURL, err, calls)
	}
}

func TestCreatePageClassifiesFailureWithoutLeakingUpstreamDetails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		err     error
		outcome publication.PartState
	}{
		{"invalid token", 200, `{"ok":false,"error":"ACCESS_TOKEN_INVALID"}`, nil, publication.PartFailed},
		{"flood limit", 429, `{"ok":false,"error":"FLOOD_WAIT_30"}`, nil, publication.PartFailed},
		{"dial refused", 0, "", &net.OpError{Op: "dial", Err: errors.New("synthetic-secret")}, publication.PartFailed},
		{"lost response", 0, "", errors.New("synthetic-secret"), publication.PartUnknown},
		{"server failure", 500, `{"ok":false,"error":"ACCESS_TOKEN_INVALID"}`, nil, publication.PartUnknown},
		{"unknown error", 200, `{"ok":false,"error":"synthetic-secret"}`, nil, publication.PartUnknown},
		{"missing result", 200, `{"ok":true}`, nil, publication.PartUnknown},
		{"truncated", 200, `{"ok":true,`, nil, publication.PartUnknown},
		{"oversize", 200, strings.Repeat(" ", 1<<20+1), nil, publication.PartUnknown},
		{"mismatched URL", 200, `{"ok":true,"result":{"path":"AI-11-29","url":"https://telegra.ph/Wrong-11-29"}}`, nil, publication.PartUnknown},
		{"external page", 200, `{"ok":true,"result":{"path":"AI-11-29","url":"https://invalid.example/AI-11-29"}}`, nil, publication.PartUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := New(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.err != nil {
					return nil, tc.err
				}
				return response(tc.status, tc.body), nil
			})}, "synthetic-secret")
			path, pageURL, err := client.CreatePage(context.Background(), "AI", []byte("[]"))
			var failure *publication.SendFailure
			if !errors.As(err, &failure) || failure.Outcome != tc.outcome || strings.Contains(err.Error(), "synthetic-secret") || path != "" || pageURL != "" {
				t.Fatal("incorrect failure classification", err)
			}
		})
	}
}
