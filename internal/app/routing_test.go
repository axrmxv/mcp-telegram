package app

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

func TestAdminStatusAfterRevocationAndModeChange(t *testing.T) {
	ctx := t.Context()
	cfg := testConfig(t)
	first, err := publication.ParseTargets(`[{"id":"channel:1","name":"Forum","type":"supergroup","topics":[42]}]`, "channel:1")
	if err != nil {
		t.Fatal(err)
	}
	store, err := sqlitejournal.OpenTargets(ctx, cfg.Database, first, cfg.BotToken)
	if err != nil {
		t.Fatal(err)
	}
	in := publication.ArticleRequest{PublicationID: "admin-test", ArticleInput: publication.ArticleInput{Announcement: "confidential draft", MessageThreadID: 42}}
	draft, ok, err := store.CreateReview(ctx, in, 123, strings.Repeat("a", 32))
	if err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := store.ReserveRoutedArticle(ctx, in, draft.Token, 100); err != nil {
		t.Fatal(err)
	}
	if err := store.DeliverReview(ctx, in.PublicationID, draft.Token, 85, false); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := store.DecideReview(ctx, draft.Token, 123, 85, false); !changed || err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Targets, err = publication.ParseTargets(`[{"id":"chat:2","type":"group","name":"Other"}]`, "chat:2")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Channel = cfg.Targets.DefaultChatID()
	for _, required := range []bool{false, true} {
		cfg.ApprovalRequired = required
		cfg.ReviewerID = 123
		var out bytes.Buffer
		if e := runConfigured(ctx, command{name: "status", id: in.PublicationID}, &out, cfg, ""); e != nil {
			t.Fatal(e)
		}
		var got publication.ArticleStatus
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Status != "rejected" || got.ChatID != "-1000000000001" || got.MessageThreadID != 42 || got.NextAction != "none" || strings.Contains(out.String(), in.Announcement) {
			t.Fatal(out.String(), err)
		}
	}
}
