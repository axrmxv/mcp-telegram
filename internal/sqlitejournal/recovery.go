package sqlitejournal

import (
	"context"
	"database/sql"
	"errors"

	"mcp-telegram/internal/publication"
)

func (s *Store) Recover(ctx context.Context) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE message_ops SET state='needs_review',revision=revision+1 WHERE state IN ('executing','sending_review')"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE reviews SET state='delivery_unknown',control_message_id=0 WHERE state='preparing'"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE review_rewrites SET state='interrupted',error='interrupted' WHERE state='running'"); err != nil {
			return err
		}
		queries := []string{"INSERT INTO events SELECT NULL,id,NULL,'interrupted',? FROM publications WHERE active=1", "INSERT INTO events SELECT NULL,publication_id,number,'unknown:interrupted',? FROM parts WHERE state='sending'"}
		for _, query := range queries {
			if _, err := tx.ExecContext(ctx, query, now()); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE parts SET state='unknown',error='interrupted' WHERE state='sending'"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE publications SET active=0 WHERE active=1"); err != nil {
			return err
		}
		return recoverArticles(ctx, tx)
	})
}

func (s *Store) Reconcile(ctx context.Context, pid string, number int, messageID *int64) error {
	if messageID != nil && *messageID <= 0 {
		return publication.Code("invalid_message_id")
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		state, action := "pending", "operator_confirmed_absent"
		if messageID != nil {
			state, action = "sent", "operator_confirmed_sent"
		}
		result, err := tx.ExecContext(ctx, "UPDATE parts SET state=?,message_id=?,error=NULL WHERE publication_id=? AND number=? AND state='unknown' AND EXISTS (SELECT 1 FROM publications WHERE id=? AND active=0)", state, messageID, pid, number, pid)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return publication.Code("only_unknown_part_can_be_reconciled")
		}
		return event(ctx, tx, pid, number, action)
	})
}

func (s *Store) PrepareResume(ctx context.Context, pid string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var active bool
		var chat string
		var thread int64
		err := tx.QueryRowContext(ctx, "SELECT active,channel,message_thread_id FROM publications WHERE id=?", pid).Scan(&active, &chat, &thread)
		if errors.Is(err, sql.ErrNoRows) || active {
			return publication.Code("publication_missing_or_active")
		}
		if err != nil {
			return err
		}
		if err := s.check(chat, thread); err != nil {
			return err
		}
		var unresolved int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM parts WHERE publication_id=? AND state IN ('unknown','sending')", pid).Scan(&unresolved); err != nil {
			return err
		}
		if unresolved > 0 {
			return publication.Code("reconcile_unknown_first")
		}
		if _, err = tx.ExecContext(ctx, "UPDATE parts SET state='pending',error=NULL WHERE publication_id=? AND state='failed'", pid); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE publications SET active=1 WHERE id=?", pid); err != nil {
			return err
		}
		return event(ctx, tx, pid, nil, "operator_resume")
	})
}
