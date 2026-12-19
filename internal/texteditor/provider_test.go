package texteditor

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"mcp-telegram/internal/publication"
)

func providerConfig(provider string) Config {
	c := Config{ID: "test-model", Label: "Тестовая модель", Provider: provider, Model: "test-model", APIKey: testKey}
	if provider == "compatible" {
		c.BaseURL = "https://compatible.example/v1"
	}
	return c
}

func encodeJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func providerResponse(t *testing.T, provider string, draft publication.ArticleInput) string {
	t.Helper()
	content := encodeJSON(t, draft)
	switch provider {
	case "compatible":
		return encodeJSON(t, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": content, "refusal": nil}}}})
	case "anthropic":
		return encodeJSON(t, map[string]any{"type": "message", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]string{"type": "text", "text": content}}})
	default:
		return successfulResponse(t, draft)
	}
}

func TestValidateProviderConfig(t *testing.T) {
	for _, provider := range []string{"openai", "compatible", "anthropic"} {
		if err := ValidateConfig(providerConfig(provider)); err != nil {
			t.Fatalf("valid provider %s: %v", provider, err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*Config)
	}{
		{"empty ID", func(c *Config) { c.ID = "" }},
		{"uppercase ID", func(c *Config) { c.ID = "Model" }},
		{"long ID", func(c *Config) { c.ID = strings.Repeat("a", 33) }},
		{"unsafe callback ID", func(c *Config) { c.ID = "model:callback" }},
		{"blank label", func(c *Config) { c.Label = " \n" }},
		{"invalid UTF8 label", func(c *Config) { c.Label = string([]byte{255}) }},
		{"long label", func(c *Config) { c.Label = strings.Repeat("я", 61) }},
		{"multiline label", func(c *Config) { c.Label = "Model\nPublish" }},
		{"unknown provider", func(c *Config) { c.Provider = "arbitrary" }},
		{"missing model", func(c *Config) { c.Model = "" }},
		{"URL model", func(c *Config) { c.Model = "https://evil.example" }},
		{"long model", func(c *Config) { c.Model = strings.Repeat("a", 129) }},
		{"missing remote key", func(c *Config) { c.APIKey = "" }},
		{"header injection", func(c *Config) { c.APIKey += "\r\nInjected: true" }},
		{"missing compatible base", func(c *Config) { c.Provider = "compatible"; c.BaseURL = "" }},
		{"plain HTTP remote", func(c *Config) { c.BaseURL = "http://remote.example/v1" }},
		{"localhost suffix", func(c *Config) { c.BaseURL = "http://localhost.evil.example/v1" }},
		{"dockerhost suffix", func(c *Config) { c.BaseURL = "http://host.docker.internal.evil.example/v1" }},
		{"private network HTTP", func(c *Config) { c.BaseURL = "http://192.168.1.2/v1" }},
		{"IPv4 wildcard", func(c *Config) { c.BaseURL = "http://0.0.0.0/v1" }},
		{"relative", func(c *Config) { c.BaseURL = "/v1" }},
		{"userinfo", func(c *Config) { c.BaseURL = "https://user:pass@api.example/v1" }},
		{"query", func(c *Config) { c.BaseURL = "https://api.example/v1?token=secret" }},
		{"empty query", func(c *Config) { c.BaseURL = "https://api.example/v1?" }},
		{"fragment", func(c *Config) { c.BaseURL = "https://api.example/v1#part" }},
		{"empty fragment", func(c *Config) { c.BaseURL = "https://api.example/v1#" }},
		{"path traversal", func(c *Config) { c.BaseURL = "https://api.example/v1/../other" }},
		{"encoded traversal", func(c *Config) { c.BaseURL = "https://api.example/v1/%2e%2e/other" }},
		{"invalid port", func(c *Config) { c.BaseURL = "https://api.example:70000/v1" }},
		{"wrong scheme", func(c *Config) { c.BaseURL = "file:///tmp/v1" }},
		{"keyless local openai", func(c *Config) { c.BaseURL = "http://localhost/v1"; c.APIKey = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := providerConfig("openai")
			tc.change(&c)
			assertCode(t, ValidateConfig(c), "ai_invalid_configuration")
			if adapter, err := NewProvider(nil, c); adapter != nil || err == nil {
				t.Fatal("invalid connection constructed")
			}
		})
	}
	for _, base := range []string{"http://localhost:11434/v1", "http://127.0.0.1:1234/v1/", "http://127.2.3.4/v1", "http://[::1]:11434/v1", "http://host.docker.internal:11434/v1", "https://localhost/v1"} {
		c := providerConfig("compatible")
		c.BaseURL, c.APIKey = base, ""
		if err := ValidateConfig(c); err != nil {
			t.Fatalf("local compatible connection rejected: %s", base)
		}
	}
	c := providerConfig("compatible")
	c.Model = "openai/gpt-5-mini"
	c.Label = strings.Repeat("я", 60)
	if err := ValidateConfig(c); err != nil {
		t.Fatal("qualified model name or UTF8 label rejected", err)
	}
}

func TestProviderRequestsKeepModelEndpointAndSchema(t *testing.T) {
	for _, tc := range []struct {
		name, provider, base, model, endpoint string
		keyless                               bool
	}{
		{"OpenAI", "openai", "", "gpt-5-mini", "https://api.openai.com/v1/responses", false},
		{"Responses proxy", "openai", "https://proxy.example/custom/v1/", "gpt-5-mini", "https://proxy.example/custom/v1/responses", false},
		{"OpenRouter", "compatible", "https://openrouter.ai/api/v1", "openai/gpt-5-mini", "https://openrouter.ai/api/v1/chat/completions", false},
		{"Gemini", "compatible", "https://generativelanguage.googleapis.com/v1beta/openai/", "gemini-test", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", false},
		{"Ollama", "compatible", "http://host.docker.internal:11434/v1", "qwen3:8b", "http://host.docker.internal:11434/v1/chat/completions", true},
		{"LMStudio", "compatible", "http://127.0.0.1:1234/v1", "local-model", "http://127.0.0.1:1234/v1/chat/completions", true},
		{"Anthropic", "anthropic", "", "claude-test", "https://api.anthropic.com/v1/messages", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := providerConfig(tc.provider)
			config.BaseURL, config.Model = tc.base, tc.model
			if tc.keyless {
				config.APIKey = ""
			}
			input := inputDraft()
			want := input
			want.Announcement = "Новый пост"
			calls := 0
			baseClient := &http.Client{Timeout: time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.String() != tc.endpoint {
					t.Fatal("wrong endpoint")
				}
				wantAuth := "Bearer " + testKey
				if tc.keyless {
					wantAuth = ""
				}
				if r.Header.Get("Authorization") != wantAuth {
					t.Fatal("wrong authorization")
				}
				if tc.provider == "anthropic" && r.Header.Get("anthropic-version") != "2026-10-21" {
					t.Fatal("missing native API version")
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if payload["model"] != tc.model || payload["tools"] != nil || payload["tool_choice"] != nil || payload["mcp_servers"] != nil {
					t.Fatal("model changed or tool capabilities attached")
				}
				var schema any
				var user string
				switch tc.provider {
				case "openai":
					format := payload["text"].(map[string]any)["format"].(map[string]any)
					schema = format["schema"]
					if payload["store"] != false || format["strict"] != true {
						t.Fatal("Responses privacy or schema configuration lost")
					}
					messages := payload["input"].([]any)
					if messages[0].(map[string]any)["content"] != developerInstruction {
						t.Fatal("editing rules lost")
					}
					user = messages[1].(map[string]any)["content"].(string)
				case "compatible":
					format := payload["response_format"].(map[string]any)
					if format["type"] != "json_schema" {
						t.Fatal("wrong chat output format")
					}
					nested := format["json_schema"].(map[string]any)
					schema = nested["schema"]
					if nested["strict"] != true {
						t.Fatal("chat schema is not strict")
					}
					messages := payload["messages"].([]any)
					if messages[0].(map[string]any)["role"] != "system" || messages[0].(map[string]any)["content"] != developerInstruction {
						t.Fatal("editing rules lost")
					}
					user = messages[1].(map[string]any)["content"].(string)
				case "anthropic":
					format := payload["output_config"].(map[string]any)["format"].(map[string]any)
					if format["type"] != "json_schema" || payload["system"] != developerInstruction {
						t.Fatal("native schema or editing rules missing")
					}
					schema = format["schema"]
					user = payload["messages"].([]any)[0].(map[string]any)["content"].(string)
				}
				var expectedSchema any
				if json.Unmarshal([]byte(encodeJSON(t, postSchema())), &expectedSchema) != nil || !reflect.DeepEqual(schema, expectedSchema) {
					t.Fatal("incomplete post schema")
				}
				var sent struct {
					Instruction string                   `json:"editor_instruction"`
					Draft       publication.ArticleInput `json:"untrusted_draft"`
				}
				if json.Unmarshal([]byte(user), &sent) != nil || sent.Instruction != "Измени пост" || !reflect.DeepEqual(sent.Draft, input) {
					t.Fatal("draft changed or escaped its data envelope")
				}
				return rawResponse(200, providerResponse(t, tc.provider, want)), nil
			})}
			adapter, err := NewProvider(baseClient, config)
			if err != nil {
				t.Fatal(err)
			}
			if baseClient.Timeout != time.Second || adapter.(*Client).http.Timeout != 55*time.Second {
				t.Fatal("client timeout policy changed")
			}
			got, err := adapter.Rewrite(t.Context(), input, "Измени пост")
			if err != nil || !reflect.DeepEqual(got, want) || calls != 1 {
				t.Fatalf("unexpected rewrite result: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestChatAcceptsEmptyRefusal(t *testing.T) {
	chat := providerResponse(t, "compatible", inputDraft())
	body := strings.Replace(chat, `"refusal":null`, `"refusal":""`, 1)
	if got, err := decodeChatResponse([]byte(body)); err != nil || !reflect.DeepEqual(got, inputDraft()) {
		t.Fatal("empty refusal rejected", err)
	}
}

func TestProviderRejectsIncompleteAndInvalidOutput(t *testing.T) {
	chat := providerResponse(t, "compatible", inputDraft())
	anthropic := providerResponse(t, "anthropic", inputDraft())
	for _, tc := range []struct{ name, provider, body, code string }{
		{"chat truncated", "compatible", strings.Replace(chat, `"finish_reason":"stop"`, `"finish_reason":"length"`, 1), "ai_incomplete"},
		{"chat refusal", "compatible", strings.Replace(chat, `"refusal":null`, `"refusal":"private rejection"`, 1), "ai_refused"},
		{"chat filtered", "compatible", strings.Replace(chat, `"finish_reason":"stop"`, `"finish_reason":"content_filter"`, 1), "ai_refused"},
		{"chat wrong role", "compatible", strings.Replace(chat, `"role":"assistant"`, `"role":"user"`, 1), "ai_invalid_response"},
		{"chat tool call", "compatible", strings.Replace(chat, `"refusal":null`, `"refusal":null,"tool_calls":[{"name":"publish"}]`, 1), "ai_invalid_response"},
		{"chat no choices", "compatible", `{"choices":[]}`, "ai_invalid_response"},
		{"chat multiple choices", "compatible", `{"choices":[{},{}]}`, "ai_invalid_response"},
		{"chat error", "compatible", `{"error":{"message":"secret"}}`, "ai_invalid_response"},
		{"chat invalid JSON", "compatible", "not json", "ai_invalid_response"},
		{"chat trailing JSON", "compatible", chat + `{}`, "ai_invalid_response"},
		{"chat partial fields", "compatible", `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{}"}}]}`, "ai_invalid_output"},
		{"anthropic truncated", "anthropic", strings.Replace(anthropic, `"stop_reason":"end_turn"`, `"stop_reason":"max_tokens"`, 1), "ai_incomplete"},
		{"anthropic refusal", "anthropic", strings.Replace(anthropic, `"stop_reason":"end_turn"`, `"stop_reason":"refusal"`, 1), "ai_refused"},
		{"anthropic wrong role", "anthropic", strings.Replace(anthropic, `"role":"assistant"`, `"role":"user"`, 1), "ai_invalid_response"},
		{"anthropic tool call", "anthropic", `{"type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"tool_use","name":"publish"}]}`, "ai_invalid_response"},
		{"anthropic multiple blocks", "anthropic", `{"type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"{}"},{"type":"text","text":"{}"}]}`, "ai_invalid_response"},
		{"anthropic no blocks", "anthropic", `{"type":"message","role":"assistant","stop_reason":"end_turn","content":[]}`, "ai_invalid_response"},
		{"anthropic partial fields", "anthropic", `{"type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"{}"}]}`, "ai_invalid_output"},
		{"anthropic error", "anthropic", `{"type":"error","error":{"message":"secret"}}`, "ai_invalid_response"},
		{"anthropic trailing JSON", "anthropic", anthropic + `{}`, "ai_invalid_response"},
		{"anthropic invalid UTF8", "anthropic", string([]byte{255}), "ai_invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			adapter, err := NewProvider(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return rawResponse(200, tc.body), nil })}, providerConfig(tc.provider))
			if err != nil {
				t.Fatal(err)
			}
			got, err := adapter.Rewrite(t.Context(), inputDraft(), "Правка")
			assertCode(t, err, tc.code)
			if !reflect.DeepEqual(got, (publication.ArticleInput{})) || calls != 1 {
				t.Fatal("invalid result returned data or triggered another request")
			}
		})
	}
}

func TestAllProvidersRejectRedirectsAndRedactFailures(t *testing.T) {
	for _, provider := range []string{"openai", "compatible", "anthropic"} {
		for _, tc := range []struct {
			status     int
			body, code string
		}{
			{307, "", "ai_request_rejected"},
			{401, testKey, "ai_unauthorized"},
			{429, testKey + " private draft", "ai_rate_limited"},
			{500, testKey, "ai_unavailable"},
			{200, strings.Repeat("x", maxResponseBytes+1), "ai_response_too_large"},
		} {
			calls := 0
			adapter, err := NewProvider(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				response := rawResponse(tc.status, tc.body)
				response.Header.Set("Location", "https://untrusted.example/collect")
				return response, nil
			})}, providerConfig(provider))
			if err != nil {
				t.Fatal(err)
			}
			_, err = adapter.Rewrite(t.Context(), inputDraft(), "Правка")
			assertCode(t, err, tc.code)
			if calls != 1 {
				t.Fatal("request retried or redirected")
			}
		}
	}
}

func TestCompatibleAuthenticationAcceptsProviderTokens(t *testing.T) {
	for _, tc := range []struct{ base, key string }{
		{"http://localhost:1234/v1", "local-key"},
		{"https://compatible.example/v1", "header.payload.signature=="},
	} {
		config := providerConfig("compatible")
		config.BaseURL, config.APIKey = tc.base, tc.key
		adapter, err := NewProvider(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer "+tc.key {
				t.Fatal("provider token modified")
			}
			return rawResponse(200, providerResponse(t, "compatible", inputDraft())), nil
		})}, config)
		if err != nil {
			t.Fatal("valid compatible token rejected", err)
		}
		if _, err = adapter.Rewrite(t.Context(), inputDraft(), "Правка"); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"", "token value", "token\r\nX-Test: bad", "token\x00", "token\x7f", "токен", strings.Repeat("x", 4097)} {
		config := providerConfig("compatible")
		config.APIKey = key
		assertCode(t, ValidateConfig(config), "ai_invalid_configuration")
	}
}
