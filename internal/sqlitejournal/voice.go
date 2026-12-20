package sqlitejournal

import (
	"context"
	"database/sql"
	"errors"
	"mcp-telegram/internal/publication"
)

// Purge at startup, even when the operator has disabled transcription.
func (s *Store) PurgeTranscripts(ctx context.Context, hours int) error {
	_, e := s.db.ExecContext(ctx, "DELETE FROM voice_transcripts WHERE expires<=? OR created<=?", now(), now()-float64(3600*hours))
	return e
}
func (s *Store) Transcript(ctx context.Context, key string, hours int) (string, error) {
	if e := s.PurgeTranscripts(ctx, hours); e != nil {
		return "", e
	}
	var text string
	err := s.db.QueryRowContext(ctx, "SELECT transcript FROM voice_transcripts WHERE cache_key=? AND expires>?", key, now()).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return text, err
}
func (s *Store) ReserveTranscription(ctx context.Context, limit int) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, "DELETE FROM voice_attempts WHERE created<=?", now()-3600); e != nil {
			return e
		}
		var n int
		if e := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM voice_attempts").Scan(&n); e != nil {
			return e
		}
		if n >= limit {
			return publication.Code("transcription_quota_exceeded")
		}
		_, e := tx.ExecContext(ctx, "INSERT INTO voice_attempts VALUES(?)", now())
		return e
	})
}
func (s *Store) SaveTranscript(ctx context.Context, key, text string, hours int) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO voice_transcripts VALUES(?,?,?,?)", key, text, now(), now()+float64(hours*3600))
	return err
}
