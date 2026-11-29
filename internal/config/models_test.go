package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mcp-telegram/internal/texteditor"
)

const catalogTestKey = "sk-synthetic-catalog-key-for-tests"

func modelEnvironment() map[string]string {
	values := validEnvironment()
	values["AI_EDITING_ENABLED"] = "true"
	values["TELEGRAM_APPROVAL_REQUIRED"] = "true"
	values["TELEGRAM_REVIEWER_ID"] = "123456789"
	values["CATALOG_OPENAI_KEY"] = catalogTestKey
	return values
}

func modelJSON(t *testing.T, entries ...aiModelEntry) string {
	t.Helper()
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func testModelEntry() aiModelEntry {
	return aiModelEntry{ID: "openai-mini", Label: "OpenAI · Mini", Provider: "openai", Model: "gpt-5-mini", KeyEnv: "CATALOG_OPENAI_KEY"}
}

func requireInvalidModelConfig(t *testing.T, values map[string]string) {
	t.Helper()
	_, err := parseEnvironment(values)
	if !errors.Is(err, ErrInvalid) || err.Error() != "invalid_configuration" {
		t.Fatal("invalid model catalog accepted or validation error exposed configuration details")
	}
}

func TestModelCatalogRoutesProfilesAndResolvesSeparateKeys(t *testing.T) {
	values := modelEnvironment()
	values["CATALOG_ANTHROPIC_KEY"] = "sk-synthetic-anthropic-key-for-tests"
	values["CATALOG_REMOTE_KEY"] = "sk-synthetic-compatible-key-for-tests"
	entries := []aiModelEntry{
		testModelEntry(),
		{ID: "openai-full", Label: "OpenAI · Full", Provider: "openai", Model: "gpt-5", KeyEnv: "CATALOG_OPENAI_KEY"},
		{ID: "claude", Label: "Anthropic · Claude", Provider: "anthropic", Model: "claude-sonnet-4-5", KeyEnv: "CATALOG_ANTHROPIC_KEY"},
		{ID: "remote", Label: "Compatible · Remote", Provider: "compatible", Model: "openai/gpt-5-mini", BaseURL: "https://models.example.com/v1", KeyEnv: "CATALOG_REMOTE_KEY"},
	}
	values["AI_MODELS_JSON"] = modelJSON(t, entries...)
	values["AI_DEFAULT_MODEL"] = "claude"
	// A configured catalog takes precedence over unused legacy OpenAI settings.
	values["OPENAI_API_KEY"] = "unused-invalid-key"
	values["OPENAI_MODEL"] = "unused model"
	c, err := parseEnvironment(values)
	if err != nil || c.AIDefaultModel != "claude" || len(c.AIModels) != len(entries) {
		t.Fatal("valid provider catalog or explicit default rejected", err)
	}
	for i, entry := range entries {
		want := texteditor.Config{ID: entry.ID, Label: entry.Label, Provider: entry.Provider, Model: entry.Model, BaseURL: entry.BaseURL, APIKey: values[entry.KeyEnv]}
		if !reflect.DeepEqual(c.AIModels[i], want) {
			t.Fatalf("profile %d did not retain its provider, model, endpoint and credential mapping", i)
		}
	}
	delete(values, "AI_DEFAULT_MODEL")
	c, err = parseEnvironment(values)
	if err != nil || c.AIDefaultModel != entries[0].ID {
		t.Fatal("first catalog profile was not selected by default", err)
	}
}

func TestLocalCompatibleModelCanOmitCredential(t *testing.T) {
	for _, baseURL := range []string{"http://localhost:11434/v1", "http://127.0.0.1:1234/v1", "http://[::1]:11434/v1", "http://host.docker.internal:11434/v1"} {
		t.Run(baseURL, func(t *testing.T) {
			values := modelEnvironment()
			values["AI_MODELS_JSON"] = modelJSON(t, aiModelEntry{ID: "local", Label: "Локальная модель", Provider: "compatible", Model: "qwen3:8b", BaseURL: baseURL})
			c, err := parseEnvironment(values)
			if err != nil || len(c.AIModels) != 1 || c.AIModels[0].APIKey != "" || c.AIModels[0].BaseURL != baseURL || c.AIDefaultModel != "local" {
				t.Fatal("local compatible model without a key was rejected", err)
			}
		})
	}
}

func TestModelCatalogLimitAppliesToEnvironmentAndDirectConfiguration(t *testing.T) {
	values := modelEnvironment()
	entries := make([]aiModelEntry, 20)
	for i := range entries {
		entries[i] = testModelEntry()
		entries[i].ID = fmt.Sprintf("model-%d", i)
	}
	values["AI_MODELS_JSON"] = modelJSON(t, entries...)
	c, err := parseEnvironment(values)
	if err != nil || len(c.AIModels) != 20 {
		t.Fatal("catalog at the supported model limit was rejected", err)
	}
	extra := testModelEntry()
	extra.ID = "model-20"
	values["AI_MODELS_JSON"] = modelJSON(t, append(entries, extra)...)
	requireInvalidModelConfig(t, values)
	extraConfig := c.AIModels[0]
	extraConfig.ID = extra.ID
	c.AIModels = append(c.AIModels, extraConfig)
	if !errors.Is(c.Validate(), ErrInvalid) {
		t.Fatal("direct configuration accepted more than 20 models")
	}
}

func TestModelCatalogRejectsMalformedOrAmbiguousConfiguration(t *testing.T) {
	entry := testModelEntry()
	valid := modelJSON(t, entry)
	for _, tc := range []struct {
		name, catalog string
	}{
		{"malformed JSON", "[{"},
		{"empty list", "[]"},
		{"null list", "null"},
		{"object instead of list", `{ "id": "openai-mini" }`},
		{"null profile", "[null]"},
		{"trailing JSON", valid + " []"},
		{"unknown field", strings.TrimSuffix(valid, "}]") + `,"unexpected":true}]`},
		{"raw API key", strings.TrimSuffix(valid, "}]") + `,"api_key":"` + catalogTestKey + `"}]`},
		{"duplicate ID", modelJSON(t, entry, entry)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := modelEnvironment()
			values["AI_MODELS_JSON"] = tc.catalog
			requireInvalidModelConfig(t, values)
		})
	}
	for _, tc := range []struct {
		name  string
		alter func(*aiModelEntry)
	}{
		{"missing ID", func(e *aiModelEntry) { e.ID = "" }},
		{"unsafe ID", func(e *aiModelEntry) { e.ID = "wrong:id" }},
		{"missing label", func(e *aiModelEntry) { e.Label = "" }},
		{"unknown provider", func(e *aiModelEntry) { e.Provider = "unsupported" }},
		{"invalid model", func(e *aiModelEntry) { e.Model = "https://models.example.com" }},
		{"missing named key", func(e *aiModelEntry) { e.KeyEnv = "MISSING_CATALOG_KEY" }},
		{"raw key as variable", func(e *aiModelEntry) { e.KeyEnv = catalogTestKey }},
		{"invalid variable name", func(e *aiModelEntry) { e.KeyEnv = "${CATALOG_OPENAI_KEY}" }},
		{"missing provider credential", func(e *aiModelEntry) { e.KeyEnv = "" }},
		{"remote compatible without key", func(e *aiModelEntry) {
			e.Provider, e.BaseURL, e.KeyEnv = "compatible", "https://models.example.com/v1", ""
		}},
		{"compatible missing endpoint", func(e *aiModelEntry) { e.Provider = "compatible" }},
		{"public HTTP endpoint", func(e *aiModelEntry) {
			e.Provider, e.BaseURL = "compatible", "http://models.example.com/v1"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := modelEnvironment()
			altered := entry
			tc.alter(&altered)
			values["AI_MODELS_JSON"] = modelJSON(t, altered)
			requireInvalidModelConfig(t, values)
		})
	}
	for _, tc := range []struct{ name, key, value string }{
		{"default not found", "AI_DEFAULT_MODEL", "missing-profile"},
		{"empty named key", "CATALOG_OPENAI_KEY", ""},
		{"invalid named key", "CATALOG_OPENAI_KEY", catalogTestKey + "\r\nX-Injected: secret"},
		{"approval disabled", "TELEGRAM_APPROVAL_REQUIRED", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := modelEnvironment()
			values["AI_MODELS_JSON"] = valid
			values[tc.key] = tc.value
			requireInvalidModelConfig(t, values)
		})
	}
}

func TestDisabledAIEditingDoesNotRequireUsableCatalog(t *testing.T) {
	for _, catalog := range []string{"[{", modelJSON(t, testModelEntry())} {
		values := validEnvironment()
		values["AI_EDITING_ENABLED"] = "false"
		values["AI_MODELS_JSON"] = catalog
		values["AI_DEFAULT_MODEL"] = "unused-model"
		if _, err := parseEnvironment(values); err != nil {
			t.Fatal("unused AI settings prevented manual review mode", err)
		}
	}
}

func TestModelCatalogLegacyFallbackAndDirectValidation(t *testing.T) {
	values := modelEnvironment()
	values["OPENAI_API_KEY"] = catalogTestKey
	values["OPENAI_MODEL"] = "gpt-5-mini"
	c, err := parseEnvironment(values)
	want := texteditor.Config{ID: "openai-default", Label: "OpenAI · gpt-5-mini", Provider: "openai", Model: "gpt-5-mini", APIKey: catalogTestKey}
	if err != nil || c.AIDefaultModel != "openai-default" || !reflect.DeepEqual(c.AIModels, []texteditor.Config{want}) {
		t.Fatal("legacy OpenAI environment did not produce the default model profile", err)
	}
	values["AI_DEFAULT_MODEL"] = "missing-profile"
	requireInvalidModelConfig(t, values)
	// Callers that construct Config directly still use the legacy fields when
	// no catalog is provided, and invalid explicit catalogs never fall back.
	c.AIModels, c.AIDefaultModel = nil, ""
	if err = c.Validate(); err != nil {
		t.Fatal("legacy direct configuration rejected", err)
	}
	c.AIModels = []texteditor.Config{{ID: "broken"}}
	if !errors.Is(c.Validate(), ErrInvalid) {
		t.Fatal("invalid explicit catalog fell back to a valid legacy key")
	}
	c.AIModels = []texteditor.Config{want, want}
	if !errors.Is(c.Validate(), ErrInvalid) {
		t.Fatal("direct configuration accepted duplicate model IDs")
	}
}

func TestModelCredentialLookupUsesProcessPrecedenceWithoutMutation(t *testing.T) {
	t.Chdir(t.TempDir())
	for key, value := range modelEnvironment() {
		t.Setenv(key, value)
	}
	t.Setenv("AUTH_MODE", "oauth")
	t.Setenv("AI_MODELS_JSON", modelJSON(t, testModelEntry()))
	t.Setenv("AI_DEFAULT_MODEL", "")
	fileKey := "sk-synthetic-key-from-dotenv-only"
	if err := os.WriteFile(filepath.Join(".", ".env"), []byte("CATALOG_OPENAI_KEY="+fileKey+"\nMCP_CATALOG_FILE_ONLY=not-exported\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil || len(c.AIModels) != 1 || c.AIModels[0].APIKey != catalogTestKey {
		t.Fatal("named process credential lost precedence over dotenv", err)
	}
	if _, found := os.LookupEnv("MCP_CATALOG_FILE_ONLY"); found {
		t.Fatal("reading model credentials modified process environment")
	}
	t.Setenv("CATALOG_OPENAI_KEY", "")
	if _, err = Load(); !errors.Is(err, ErrInvalid) || err.Error() != "invalid_configuration" {
		t.Fatal("explicit empty process credential was replaced by a dotenv secret")
	}
}
