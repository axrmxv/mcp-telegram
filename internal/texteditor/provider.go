package texteditor

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

// Config is supplied by the administrator, never by a Telegram message or a model.
// BaseURL identifies a trusted service to which draft text and this APIKey may be sent.
type Config struct {
	ID, Label, Provider, Model, APIKey, BaseURL string
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validModel(model string) bool {
	return modelPattern.MatchString(model) && !strings.Contains(model, "://")
}

func validKey(provider, key string) bool {
	if provider != "compatible" {
		return keyPattern.MatchString(key)
	}
	if len(key) == 0 || len(key) > 4096 {
		return false
	}
	for _, b := range []byte(key) {
		if b < 33 || b > 126 {
			return false
		}
	}
	return true
}

// ValidateConfig validates offline. It does not contact or discover remote services.
func ValidateConfig(c Config) error {
	invalid := publication.Code("ai_invalid_configuration")
	if !idPattern.MatchString(c.ID) || !utf8.ValidString(c.Label) || strings.TrimSpace(c.Label) == "" || utf8.RuneCountInString(c.Label) > 60 || !validModel(c.Model) {
		return invalid
	}
	for _, r := range c.Label {
		if unicode.IsControl(r) {
			return invalid
		}
	}
	switch c.Provider {
	case "openai", "compatible", "anthropic":
	default:
		return invalid
	}
	base := providerBase(c)
	u, err := url.Parse(base)
	if err != nil || len(base) > 2048 || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "#") || u.Opaque != "" || u.RawPath != "" || strings.ContainsAny(u.Host, "%\\") {
		return invalid
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) {
		return invalid
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return invalid
		}
	}
	if u.Path != "" && u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return invalid
	}
	if !(c.Provider == "compatible" && localHost(u.Hostname()) && c.APIKey == "") && !validKey(c.Provider, c.APIKey) {
		return invalid
	}
	return nil
}

func providerBase(c Config) string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	switch c.Provider {
	case "openai":
		return "https://api.openai.com/v1"
	case "anthropic":
		return "https://api.anthropic.com/v1"
	default:
		return ""
	}
}

func localHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, "host.docker.internal") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewProvider constructs one immutable model connection; it never selects a fallback.
func NewProvider(client *http.Client, c Config) (approval.Rewriter, error) {
	if err := ValidateConfig(c); err != nil {
		return nil, err
	}
	adapter := New(client, c.APIKey, c.Model)
	adapter.provider = c.Provider
	adapter.keyOptional = c.Provider == "compatible" && c.APIKey == ""
	suffix := "/responses"
	switch c.Provider {
	case "compatible":
		suffix = "/chat/completions"
	case "anthropic":
		suffix = "/messages"
	}
	adapter.endpoint = strings.TrimRight(providerBase(c), "/") + suffix
	return adapter, nil
}

func articleSchema() map[string]any {
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"title", "article_text", "announcement"},
		"properties": map[string]any{
			"title":        map[string]string{"type": "string"},
			"article_text": map[string]string{"type": "string"},
			"announcement": map[string]string{"type": "string"},
		},
	}
}

func (c *Client) payload(user string) map[string]any {
	schema := articleSchema()
	switch c.provider {
	case "compatible":
		return map[string]any{
			"model": c.model, "max_tokens": 32768, "stream": false,
			"messages": []map[string]string{
				{"role": "system", "content": developerInstruction},
				{"role": "user", "content": user},
			},
			"response_format": map[string]any{
				"type": "json_schema", "json_schema": map[string]any{
					"name": "edited_publication", "strict": true, "schema": schema,
				},
			},
		}
	case "anthropic":
		return map[string]any{
			"model": c.model, "max_tokens": 32768, "stream": false,
			"system":        developerInstruction,
			"messages":      []map[string]string{{"role": "user", "content": user}},
			"output_config": map[string]any{"format": map[string]any{"type": "json_schema", "schema": schema}},
		}
	default:
		return map[string]any{
			"model": c.model, "store": false, "max_output_tokens": 32768,
			"input": []map[string]string{
				{"role": "developer", "content": developerInstruction},
				{"role": "user", "content": user},
			},
			"text": map[string]any{"format": map[string]any{
				"type": "json_schema", "name": "edited_publication", "strict": true, "schema": schema,
			}},
		}
	}
}

func decodeChatResponse(data []byte) (publication.ArticleInput, error) {
	var response struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Role, Content string
				Refusal       json.RawMessage   `json:"refusal"`
				Tools         []json.RawMessage `json:"tool_calls"`
				Function      json.RawMessage   `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &response) != nil || !nullOrAbsent(response.Error) || len(response.Choices) != 1 {
		return publication.ArticleInput{}, publication.Code("ai_invalid_response")
	}
	choice := response.Choices[0]
	if !nullOrAbsent(choice.Message.Refusal) || choice.Finish == "content_filter" {
		return publication.ArticleInput{}, publication.Code("ai_refused")
	}
	if choice.Message.Role != "assistant" || len(choice.Message.Tools) != 0 || !nullOrAbsent(choice.Message.Function) {
		return publication.ArticleInput{}, publication.Code("ai_invalid_response")
	}
	if choice.Finish != "stop" {
		return publication.ArticleInput{}, publication.Code("ai_incomplete")
	}
	return validateEdited(choice.Message.Content)
}

func decodeAnthropicResponse(data []byte) (publication.ArticleInput, error) {
	var response struct {
		Type, Role string
		Stop       string                        `json:"stop_reason"`
		Error      json.RawMessage               `json:"error"`
		Content    []struct{ Type, Text string } `json:"content"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &response) != nil || !nullOrAbsent(response.Error) || response.Type != "message" || response.Role != "assistant" {
		return publication.ArticleInput{}, publication.Code("ai_invalid_response")
	}
	if response.Stop == "refusal" {
		return publication.ArticleInput{}, publication.Code("ai_refused")
	}
	if response.Stop != "end_turn" {
		return publication.ArticleInput{}, publication.Code("ai_incomplete")
	}
	if len(response.Content) != 1 || response.Content[0].Type != "text" {
		return publication.ArticleInput{}, publication.Code("ai_invalid_response")
	}
	return validateEdited(response.Content[0].Text)
}
