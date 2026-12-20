package sqlitejournal

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEditorModelsPersistAcrossRestartAndRemainIsolated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.sqlite3")
	s, err := Open(t.Context(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if got, err := s.EditorModel(t.Context(), 123); err != nil || got != "" {
		t.Fatal("new editor should use default model", got, err)
	}
	for editor, id := range map[int64]string{123: "openai-fast", 456: "anthropic_careful"} {
		if err := s.SetEditorModel(t.Context(), editor, id); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.SetEditorModel(t.Context(), 123, "gemini-2"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	for editor, want := range map[int64]string{123: "gemini-2", 456: "anthropic_careful", 789: ""} {
		if got, err := s.EditorModel(t.Context(), editor); err != nil || got != want {
			t.Fatal("restart lost or mixed editor preferences", editor, got, want, err)
		}
	}
}

func TestEditorModelValidatesCatalogIDsAndEditor(t *testing.T) {
	s := testStore(t)
	for _, id := range []string{"a", "0", "a_b-c9", strings.Repeat("a", 32)} {
		if err := s.SetEditorModel(t.Context(), 123, id); err != nil {
			t.Fatal("valid catalog ID rejected", id, err)
		}
		if got, err := s.EditorModel(t.Context(), 123); err != nil || got != id {
			t.Fatal(got, id, err)
		}
	}
	const initial = "selected"
	if err := s.SetEditorModel(t.Context(), 123, initial); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "UPPER", "_starts", "-starts", "model.name", "provider/model", "model:variant", "space here", "leading ", "текст", "a\n", "a\x00b", strings.Repeat("a", 33), "');DROP TABLE editor_models;--"} {
		checkCode(t, s.SetEditorModel(t.Context(), 123, id), "invalid_model_id")
		if got, err := s.EditorModel(t.Context(), 123); err != nil || got != initial {
			t.Fatal("invalid model overwrote selection", got, err)
		}
	}
	for _, editor := range []int64{0, -1, -100123456} {
		checkCode(t, s.SetEditorModel(t.Context(), editor, "valid"), "invalid_editor")
		got, err := s.EditorModel(t.Context(), editor)
		checkCode(t, err, "invalid_editor")
		if got != "" {
			t.Fatal("invalid editor obtained preference", got)
		}
	}
	var rows int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM editor_models").Scan(&rows); err != nil || rows != 1 {
		t.Fatal("invalid preferences created rows", rows, err)
	}
}

func TestSelectingModelDoesNotAlterReviewOrStartRewrite(t *testing.T) {
	for _, approve := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "approved"}[approve], func(t *testing.T) {
			s := testStore(t)
			in, edit := rewriteEdit(t, s, 123, "models:review", strings.Repeat("a", 32))
			if approve {
				if _, _, err := s.DecideReview(t.Context(), edit.Token, 123, 40, true); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.Review(t.Context(), in.PublicationID)
			if err != nil {
				t.Fatal(err)
			}
			var eventsBefore, eventsAfter, sideEffects int
			if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM events").Scan(&eventsBefore); err != nil {
				t.Fatal(err)
			}
			if err = s.SetEditorModel(t.Context(), 123, "other-provider"); err != nil {
				t.Fatal(err)
			}
			after, err := s.Review(t.Context(), in.PublicationID)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatal("model selection changed draft or decision", before, after, err)
			}
			if !approve {
				if got, err := s.GetEdit(t.Context(), 123); err != nil || got != edit {
					t.Fatal("model selection changed active edit", got, err)
				}
			}
			if err = s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM events").Scan(&eventsAfter); err != nil || eventsAfter != eventsBefore {
				t.Fatal("model selection created publication events", eventsBefore, eventsAfter, err)
			}
			if err = s.db.QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM review_rewrites)+(SELECT count(*) FROM articles)+(SELECT count(*) FROM publications)").Scan(&sideEffects); err != nil || sideEffects != 0 {
				t.Fatal("model selection scheduled rewrite or publication", sideEffects, err)
			}
		})
	}
}

func TestEditorModelsTableIsAddedToExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "before-models.sqlite3")
	s, err := Open(t.Context(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	in, edit := rewriteEdit(t, s, 123, "models:upgrade", strings.Repeat("a", 32))
	if _, err = s.db.ExecContext(t.Context(), "DROP TABLE editor_models"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetEditorModel(t.Context(), 123, "first-model"); err != nil {
		t.Fatal("upgrade did not add model preferences", err)
	}
	if got, err := s.GetEdit(t.Context(), 123); err != nil || got != edit {
		t.Fatal("upgrade changed edit session", got, err)
	}
	if draft, err := s.Review(t.Context(), in.PublicationID); err != nil || !reflect.DeepEqual(draft.Request, in) || draft.Revision != 1 || draft.State != "pending" {
		t.Fatal("upgrade changed pending draft", draft, err)
	}
}
