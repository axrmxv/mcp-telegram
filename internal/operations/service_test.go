package operations_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
	"mcp-telegram/internal/sqlitejournal"
)

type fake struct {
	approval.Bot
	sent   int
	text   string
	button string
	failAt int64
}

func (f *fake) Apply(_ context.Context, _ operations.Request, id int64, _ publication.Route, _ *publication.Route) operations.Result {
	f.sent++
	if id == f.failAt {
		return operations.Result{ID: id, State: "needs_review", Error: "lost_response"}
	}
	return operations.Result{ID: id, State: "succeeded"}
}
func (f *fake) Get(_ context.Context, in reader.GetInput) (reader.Message, error) {
	n := 0
	return reader.Message{ID: in.MessageID, Text: f.text, AccountID: "user:42", Views: &n}, nil
}
func (f *fake) Send(_ context.Context, text string, buttons [][]approval.Button, _ bool) (int64, error) {
	f.button = buttons[0][0].Data
	return 100, nil
}
func (f *fake) Edit(context.Context, int64, string) error                  { return nil }
func (f *fake) Answer(context.Context, string, string) error               { return nil }
func (f *fake) PreviewOperation(context.Context, operations.Request) error { return nil }

func setup(t *testing.T) (*operations.Service, *fake, *sqlitejournal.Store) {
	t.Helper()
	catalog, e := publication.ParseTargets(`[{"id":"chat:23","name":"Test","type":"group"}]`, "chat:23")
	if e != nil {
		t.Fatal(e)
	}
	ctx := t.Context()
	s, e := sqlitejournal.OpenTargets(ctx, filepath.Join(t.TempDir(), "test.db"), catalog, "33:synthetic")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	d := publication.Digest{PublicationID: "post", Text: "private", PublicationDate: "2026-03-04"}
	if _, e = s.Create(ctx, d, []string{"a", "b"}, 5); e != nil {
		t.Fatal(e)
	}
	for i := 1; i <= 2; i++ {
		if e = s.SetPart(ctx, "post", i, publication.PartSending, nil, nil); e != nil {
			t.Fatal(e)
		}
		id := int64(100 + i)
		if e = s.SetPart(ctx, "post", i, publication.PartSent, &id, nil); e != nil {
			t.Fatal(e)
		}
	}
	if e = s.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	f := &fake{}
	svc := &operations.Service{Journal: s, Targets: catalog, Client: f, Reader: f, Actions: map[string]bool{"delete": true, "pin": true, "edit": true, "copy": true}}
	return svc, f, s
}
func TestReceiptsAndPartialDeletion(t *testing.T) {
	svc, f, s := setup(t)
	ctx := t.Context()
	h, e := svc.List(ctx, operations.Filter{Target: "chat:23", Status: "published"})
	if e != nil || len(h.Items) != 1 || fmt.Sprint(h.Items[0].Messages) != "[101 102]" || strings.Contains(fmt.Sprint(h), "private") {
		t.Fatal(h, e)
	}
	stats, e := svc.Stats(ctx, "post", 101)
	if e != nil || stats.Views == nil || *stats.Views != 0 || stats.Comments != nil {
		t.Fatal(stats, e)
	}
	in := operations.Request{ID: "op", PublicationID: "post", IDs: []int64{101, 102}, Action: "delete"}
	if _, e = svc.Submit(ctx, in); e == nil {
		t.Fatal("unconfirmed deletion")
	}
	in.ConfirmDelete = []int64{102, 101}
	if _, e = svc.Submit(ctx, in); e == nil {
		t.Fatal("wrong order")
	}
	in.ConfirmDelete = in.IDs
	f.failAt = 102
	for range 2 {
		st, e := svc.Submit(ctx, in)
		if e != nil || st.State != "needs_review" || st.Results[0].State != "succeeded" || f.sent != 2 {
			t.Fatal(st, e, f.sent)
		}
		if e = s.Recover(ctx); e != nil {
			t.Fatal(e)
		}
	}
	in.IDs = []int64{101}
	in.ConfirmDelete = in.IDs
	if _, e = svc.Submit(ctx, in); !errors.Is(e, publication.Code("operation_conflict")) {
		t.Fatal(e)
	}
	in.ID = "other"
	in.IDs = []int64{103}
	in.ConfirmDelete = in.IDs
	if _, e = svc.Submit(ctx, in); e == nil || f.sent != 2 {
		t.Fatal("foreign message")
	}
	svc.Actions["delete"] = false
	if _, e = svc.Submit(ctx, in); e == nil {
		t.Fatal("action disabled")
	}
}
func TestRecheckBeforeDecision(t *testing.T) {
	for _, mode := range []string{"normal", "changed", "revoked", "reject"} {
		t.Run(mode, func(t *testing.T) {
			svc, f, _ := setup(t)
			svc.Bot = f
			svc.Editor = 44
			ctx := t.Context()
			req := operations.Request{ID: "edit", PublicationID: "post", Action: "edit_text", Text: "approved", IDs: []int64{101}}
			st, e := svc.Submit(ctx, req)
			if e != nil || st.State != "pending" || f.sent != 0 {
				t.Fatal(st, e)
			}
			cb := &approval.Callback{From: approval.User{ID: 44}, Message: &approval.Message{ID: 99, Chat: approval.Chat{ID: 44, Type: "private"}}, Data: f.button}
			if e = svc.Callback(ctx, cb); e != nil || f.sent != 0 {
				t.Fatal(e)
			}
			cb.Message.ID = 100
			cb.From.ID = 45
			if e = svc.Callback(ctx, cb); e != nil || f.sent != 0 {
				t.Fatal(e)
			}
			cb.From.ID = 44
			switch mode {
			case "changed":
				f.text = "new"
			case "revoked":
				svc.Actions["edit"] = false
			case "reject":
				cb.Data = strings.Replace(f.button, ":yes:", ":no:", 1)
			}
			for range 2 {
				if e = svc.Callback(ctx, cb); e != nil {
					t.Fatal(e)
				}
			}
			st, e = svc.Status(ctx, "edit")
			if e != nil || mode == "normal" && (f.sent != 1 || st.State != "succeeded") || mode != "normal" && (f.sent != 0 || st.State != "failed") {
				t.Fatal(st, e, f.sent)
			}
		})
	}
}
func TestRecoveryAndCAS(t *testing.T) {
	_, _, s := setup(t)
	ctx := t.Context()
	r := operations.Record{Token: "unique", Status: operations.Status{ID: "crash", State: "executing", Results: []operations.Result{{ID: 101, State: "executing"}}}}
	if e := s.SaveOperation(ctx, &r); e != nil {
		t.Fatal(e)
	}
	if e := s.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveOperation(ctx, &r); !errors.Is(e, publication.Code("operation_changed")) {
		t.Fatal(e)
	}
	got, e := s.Operation(ctx, "crash", false)
	if e != nil || got.State != "needs_review" || got.Results[0].State != "needs_review" {
		t.Fatal(got, e)
	}
	if e = operations.Reconcile(ctx, s, "crash", 102, 0, true); e == nil {
		t.Fatal("unrelated ID")
	}
	if e = operations.Reconcile(ctx, s, "crash", 101, 0, true); e != nil {
		t.Fatal(e)
	}
	if e = operations.Reconcile(ctx, s, "crash", 101, 0, false); e == nil {
		t.Fatal("changed confirmed outcome")
	}
	got, e = s.Operation(ctx, "crash", false)
	if e != nil || got.State != "succeeded" || got.Results[0].State != "succeeded" {
		t.Fatal(got, e)
	}
}
