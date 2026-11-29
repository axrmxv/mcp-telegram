package sqlitejournal

import (
	"context"
	"database/sql"
	"errors"

	"mcp-telegram/internal/publication"
)

// EditorModel returns a configured catalog ID, or empty when the default applies.
func (s *Store) EditorModel(ctx context.Context, editor int64) (string, error) {
	if editor <= 0 {
		return "", publication.Code("invalid_editor")
	}
	var modelID string
	err := s.db.QueryRowContext(ctx, "SELECT model_id FROM editor_models WHERE editor=?", editor).Scan(&modelID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return modelID, err
}

// SetEditorModel changes only the editor's preference, never a pending draft.
func (s *Store) SetEditorModel(ctx context.Context, editor int64, modelID string) error {
	if editor <= 0 {
		return publication.Code("invalid_editor")
	}
	if !validEditorModelID(modelID) {
		return publication.Code("invalid_model_id")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO editor_models(editor,model_id) VALUES(?,?)
	 ON CONFLICT(editor) DO UPDATE SET model_id=excluded.model_id`, editor, modelID)
	return err
}

func validEditorModelID(id string) bool {
	if len(id) == 0 || len(id) > 32 {
		return false
	}
	for i, c := range []byte(id) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		if i == 0 || (c != '_' && c != '-') {
			return false
		}
	}
	return true
}
