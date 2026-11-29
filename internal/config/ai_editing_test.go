package config

import (
	"errors"
	"strings"
	"testing"
)

func TestAIEditingConfiguration(t *testing.T) {
	defaults, err := parseEnvironment(validEnvironment())
	if err != nil || defaults.AIEditingEnabled || defaults.OpenAIAPIKey != "" || defaults.OpenAIModel != "gpt-5-mini" {
		t.Fatal("incorrect optional AI editing defaults")
	}
	for _, tc := range []struct {
		name, enabled, approval, key, model string
		valid                               bool
	}{
		{"enabled", "true", "true", "sk-synthetic-key-for-local-tests", "gpt-5-mini", true},
		{"snapshot", "true", "true", "sk-synthetic-key-for-local-tests", "gpt-5-mini-2025-08-07", true},
		{"disabled without key", "false", "false", "", "gpt-5-mini", true},
		{"disabled ignores unused credentials", "false", "true", "unused", "unused model", true},
		{"missing key", "true", "true", "", "gpt-5-mini", false},
		{"short key", "true", "true", "sk-short", "gpt-5-mini", false},
		{"whitespace key", "true", "true", " sk-synthetic-key-for-local-tests", "gpt-5-mini", false},
		{"header injection", "true", "true", "sk-synthetic-key-for-local-tests\r\nX-Test: bad", "gpt-5-mini", false},
		{"oversized key", "true", "true", strings.Repeat("s", 513), "gpt-5-mini", false},
		{"missing model", "true", "true", "sk-synthetic-key-for-local-tests", "", false},
		{"URL as model", "true", "true", "sk-synthetic-key-for-local-tests", "https://evil.example", false},
		{"oversized model", "true", "true", "sk-synthetic-key-for-local-tests", strings.Repeat("m", 129), false},
		{"approval required", "true", "false", "sk-synthetic-key-for-local-tests", "gpt-5-mini", false},
		{"invalid switch", "maybe", "true", "sk-synthetic-key-for-local-tests", "gpt-5-mini", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := validEnvironment()
			values["AI_EDITING_ENABLED"] = tc.enabled
			values["TELEGRAM_APPROVAL_REQUIRED"] = tc.approval
			values["TELEGRAM_REVIEWER_ID"] = "123456789"
			values["OPENAI_API_KEY"] = tc.key
			values["OPENAI_MODEL"] = tc.model
			got, err := parseEnvironment(values)
			if tc.valid {
				if err != nil || got.AIEditingEnabled != (tc.enabled == "true") || got.OpenAIAPIKey != tc.key || got.OpenAIModel != tc.model {
					t.Fatal("valid AI editing configuration rejected")
				}
			} else if !errors.Is(err, ErrInvalid) || err.Error() != "invalid_configuration" {
				t.Fatal("invalid AI editing configuration accepted or error contains details")
			}
		})
	}
}
