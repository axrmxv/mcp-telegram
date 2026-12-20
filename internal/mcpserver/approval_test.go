package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	appconfig "mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
)

type reviewArticles struct {
	inputs []publication.ArticleRequest
	status publication.ArticleStatus
}

func (a *reviewArticles) PublishArticle(_ context.Context, in publication.ArticleRequest) (publication.ArticleStatus, error) {
	a.inputs = append(a.inputs, in)
	a.status = publication.ArticleStatus{PublicationID: in.PublicationID, Type: "article", Stage: "review", Status: "awaiting_approval", ChatID: "-100123456", NextAction: "approve_or_edit_in_telegram"}
	return a.status, nil
}

func (a *reviewArticles) ArticleStatus(_ context.Context, id string) (publication.ArticleStatus, error) {
	if a.status.PublicationID != id {
		return publication.ArticleStatus{}, publication.Code("publication_not_found")
	}
	return a.status, nil
}

func TestApprovalMCPContract(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("a", 64)
	c.Channel = "-100123456"
	c.ApprovalRequired = true
	s := testStore(t)
	publicSends := 0
	p := publisher(t, s, func(context.Context, string) (int64, error) { publicSends++; return 17, nil })
	articles := &reviewArticles{}
	h := Handler(c, &Publications{Digests: p, Articles: articles}, s.Ping, nil)
	input := publication.ArticleRequest{PublicationID: "review:mcp:01", ArticleInput: publication.ArticleInput{Announcement: "Exact post text."}}
	input.ImageURL = "https://example.com/image.jpg"

	w := rpc(t, h, c.BearerToken, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "review-test", "version": "1"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "submit_publication_for_review") {
		t.Fatal("server did not advertise the review workflow", w.Code, w.Body.String())
	}
	w = rpc(t, h, c.BearerToken, "tools/list", map[string]any{})
	var listing struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Properties map[string]any
					Required   []string
				}
				Annotations struct {
					ReadOnlyHint  bool
					OpenWorldHint *bool
				}
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil || len(listing.Result.Tools) != 5 {
		t.Fatal("review tool missing", err, w.Body.String())
	}
	found := false
	for _, tool := range listing.Result.Tools {
		if tool.Name == "submit_publication_for_review" || tool.Name == "publish_publication" || tool.Name == "preview_publication" {
			props := tool.InputSchema.Properties
			if props["title"] != nil || props["article_text"] != nil || props["announcement"] == nil || props["media"] == nil || props["entities"] == nil || props["target_chat_id"] == nil || props["message_thread_id"] == nil {
				t.Fatal("unexpected post schema", tool.Name, props)
			}
		}
		if tool.Name == "submit_publication_for_review" {
			found = true
			if tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint || tool.InputSchema.Properties["target_chat_id"] == nil || tool.InputSchema.Properties["message_thread_id"] == nil || tool.InputSchema.Properties["media"] == nil || tool.InputSchema.Properties["publication_id"] == nil {
				t.Fatal("review is an authenticated external write with the post schema", w.Body.String())
			}
			if tool.InputSchema.Properties["image_url"] == nil || tool.InputSchema.Properties["image_base64"] == nil || tool.InputSchema.Properties["image_file_id"] == nil || len(tool.InputSchema.Required) != 2 {
				t.Fatal("image_url must be optional", w.Body.String())
			}
		}
		if tool.Name == "preview_publication" && tool.Annotations.ReadOnlyHint != true {
			t.Fatal("local preview lost read-only annotation")
		}
	}
	if !found {
		t.Fatal("review tool missing")
	}

	w = rpc(t, h, "invalid", "tools/call", map[string]any{"name": "submit_publication_for_review", "arguments": input})
	if w.Code != http.StatusUnauthorized || len(articles.inputs) != 0 {
		t.Fatal("unauthenticated review request reached the service")
	}
	w = rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": "preview_publication", "arguments": input.ArticleInput})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), input.Announcement) || len(articles.inputs) != 0 {
		t.Fatal("preview must not send a review", w.Code, w.Body.String())
	}
	for _, name := range []string{"submit_publication_for_review", "publish_publication"} {
		old := map[string]string{"publication_id": input.PublicationID, "title": "Old title", "article_text": "Old body", "announcement": input.Announcement}
		before := len(articles.inputs)
		w = rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": name, "arguments": old})
		if !strings.Contains(w.Body.String(), `"isError":true`) || len(articles.inputs) != before {
			t.Fatal("legacy input reached delivery", w.Body.String())
		}
		w = rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": name, "arguments": input})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"awaiting_approval"`) || !strings.Contains(w.Body.String(), `"stage":"review"`) {
			t.Fatal("article command did not return approval status", name, w.Code, w.Body.String())
		}
	}
	if len(articles.inputs) != 2 || !reflect.DeepEqual(articles.inputs[0], input) || !reflect.DeepEqual(articles.inputs[1], input) {
		t.Fatal("article input changed before review", articles.inputs)
	}
	w = rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": "get_publication_status", "arguments": map[string]string{"publication_id": input.PublicationID}})
	if !strings.Contains(w.Body.String(), `"status":"awaiting_approval"`) {
		t.Fatal("MCP status did not expose the saved review", w.Body.String())
	}
	w = rpc(t, h, c.BearerToken, "tools/call", map[string]any{"name": "publish_digest", "arguments": digest()})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "telegram_approval_required_use_article_review") || publicSends != 0 {
		t.Fatal("digest bypassed approval", w.Code, w.Body.String(), publicSends)
	}
	if _, err := s.Status(t.Context(), digest().PublicationID); !errors.Is(err, publication.Code("publication_not_found")) {
		t.Fatal("blocked digest still created a journal entry", err)
	}
}

func TestApprovalSubmissionHiddenWhenDisabled(t *testing.T) {
	c := serverConfig()
	c.AuthMode = appconfig.AuthBearer
	c.BearerToken = strings.Repeat("a", 64)
	h := Handler(c, &Publications{}, func(context.Context) error { return nil }, nil)
	w := rpc(t, h, c.BearerToken, "tools/list", map[string]any{})
	var listing struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listing) != nil {
		t.Fatal("tool listing failed", w.Code, w.Body.String())
	}
	for _, tool := range listing.Result.Tools {
		if tool.Name == "submit_publication_for_review" {
			t.Fatal("disabled review still exposed a submission tool")
		}
	}
}
