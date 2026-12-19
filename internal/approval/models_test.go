package approval_test

import (
	"reflect"
	"testing"

	"mcp-telegram/internal/approval"
)

func modelChoice(id string, sender int64) approval.Update {
	return approval.Update{Callback: &approval.Callback{ID: "choose-model", Data: "model:" + id, From: approval.User{ID: sender}, Message: &approval.Message{ID: 911, Chat: approval.Chat{ID: reviewEditor, Type: "private"}}}}
}

func TestModelSelectionPersistsAndUsesChosenRewriter(t *testing.T) {
	f := fixture(t)
	draft := f.submit(t, reviewInput())
	first := &fakeRewriter{result: rewrittenInput()}
	second := &fakeRewriter{result: rewrittenInput()}
	options := []approval.ModelOption{{ID: "first", Label: "First provider", Rewriter: first}, {ID: "second", Label: "Second provider", Rewriter: second}}
	if err := f.service.SetModels(options, "first"); err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, instructionMessage(810, "/model", 0))
	if first.count()+second.count() != 0 {
		t.Fatal("opening menu generated text")
	}
	handle(t, f.service, modelChoice("second", reviewEditor))
	assertSameDraft(t, f.draft(t, draft.Request.PublicationID), draft)
	f.restart(t)
	if err := f.service.SetModels(options, "first"); err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, instructionMessage(811, "Сократи пост", 0))
	if first.count() != 0 || second.count() != 1 {
		t.Fatalf("provider calls = %d/%d", first.count(), second.count())
	}
	f.public.calls(t, 0)
	current := f.draft(t, draft.Request.PublicationID)
	if !reflect.DeepEqual(current.Request.ArticleInput, second.result) || current.State != "pending" {
		t.Fatal("selected model result not returned for approval")
	}
}

func TestOnlyAppointedEditorChoosesConfiguredModels(t *testing.T) {
	f := fixture(t)
	r := &fakeRewriter{result: rewrittenInput()}
	if err := f.service.SetModels([]approval.ModelOption{{ID: "allowed", Label: "Allowed", Rewriter: r}}, "allowed"); err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, modelChoice("allowed", reviewEditor+1))
	group := modelChoice("allowed", reviewEditor)
	group.Callback.Message.Chat.Type = "group"
	handle(t, f.service, group)
	handle(t, f.service, modelChoice("unknown", reviewEditor))
	saved, err := f.store.EditorModel(t.Context(), reviewEditor)
	if err != nil || saved != "" || r.count() != 0 {
		t.Fatalf("unauthorized selection persisted: %q %v", saved, err)
	}
	handle(t, f.service, modelChoice("allowed", reviewEditor))
	saved, err = f.store.EditorModel(t.Context(), reviewEditor)
	if err != nil || saved != "allowed" {
		t.Fatalf("authorized selection missing: %q %v", saved, err)
	}
}

func TestRemovedModelFallsBackWithoutChangingDraft(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	if err := f.store.SetEditorModel(t.Context(), reviewEditor, "removed"); err != nil {
		t.Fatal(err)
	}
	r := &fakeRewriter{result: rewrittenInput()}
	if err := f.service.SetModels([]approval.ModelOption{{ID: "available", Label: "Available", Rewriter: r}}, "available"); err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, instructionMessage(812, "/model", 0))
	assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
	handle(t, f.service, instructionMessage(813, "Сократи пост", 0))
	if r.count() != 1 {
		t.Fatal("default model was not used after removal")
	}
	f.public.calls(t, 0)
}
