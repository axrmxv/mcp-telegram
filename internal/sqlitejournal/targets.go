package sqlitejournal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"mcp-telegram/internal/publication"
)

// Never let an older binary route every row to its single configured channel.
const routedJournal = "routed:v1"

// OpenTargets binds a journal to a bot (not to its rotating secret) and
// migrates the former single-channel journal before accepting any requests.
func OpenTargets(ctx context.Context, path string, targets *publication.Targets, token string) (*Store, error) {
	if targets == nil || token == "" {
		return nil, publication.Code("invalid_configuration")
	}
	id, _, ok := strings.Cut(token, ":")
	n, err := strconv.ParseUint(id, 10, 64)
	if !ok || err != nil || n == 0 {
		// Synthetic tokens have no bot ID. Never persist such a token as-is.
		id = fmt.Sprintf("opaque:%x", sha256.Sum256([]byte(token)))
	}
	return openStore(ctx, path, targets.DefaultChatID(), targets, id)
}

func (s *Store) validateBinding(ctx context.Context, current, botID string) error {
	if current != routedJournal {
		if s.targets == nil {
			if current != s.channel {
				return publication.Code("database_channel_mismatch")
			}
		} else if current != "" {
			if _, err := s.targets.Check(current, 0); err != nil {
				return publication.Code("database_channel_mismatch")
			}
		}
		return nil
	}
	if s.targets == nil {
		return publication.Code("database_channel_mismatch")
	}
	var expected string
	if err := s.db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='bot_id'").Scan(&expected); err != nil {
		return err
	}
	if expected != botID {
		return publication.Code("database_bot_mismatch")
	}
	return nil
}

func (s *Store) migrateRoutes(ctx context.Context, current, botID string) error {
	if current == routedJournal {
		return nil
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		// The oldest supported fixture contains only digest tables. The others
		// are created with the current schema, so inspect each column separately.
		for _, col := range []struct{ table, name, definition string }{
			{"publications", "channel", "TEXT NOT NULL DEFAULT ''"},
			{"publications", "target_chat_id", "TEXT NOT NULL DEFAULT ''"},
			{"publications", "message_thread_id", "INTEGER NOT NULL DEFAULT 0"},
			{"reviews", "channel", "TEXT NOT NULL DEFAULT ''"},
			{"reviews", "message_thread_id", "INTEGER NOT NULL DEFAULT 0"},
			{"articles", "message_thread_id", "INTEGER NOT NULL DEFAULT 0"},
		} {
			var present bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)", col.table, col.name).Scan(&present); err != nil {
				return err
			}
			if !present {
				if _, err := tx.ExecContext(ctx, "ALTER TABLE "+col.table+" ADD COLUMN "+col.name+" "+col.definition); err != nil {
					return err
				}
			}
		}
		for _, table := range []string{"publications", "reviews"} {
			if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET channel=? WHERE channel=''", current); err != nil {
				return err
			}
		}
		if s.targets == nil {
			return nil
		}
		// Reject inconsistent legacy data rather than guessing a destination.
		var mismatch bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM articles WHERE channel<>?)
    OR EXISTS(SELECT 1 FROM reviews WHERE channel<>?) OR EXISTS(SELECT 1 FROM publications WHERE channel<>?)`, current, current, current).Scan(&mismatch); err != nil {
			return err
		}
		if mismatch {
			return publication.Code("database_channel_mismatch")
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata VALUES('original_channel',?),('bot_id',?)", current, botID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE metadata SET value=? WHERE key='channel'", routedJournal)
		return err
	})
}

func (s *Store) resolve(target string, thread int64) (publication.Route, error) {
	if s.targets != nil {
		return s.targets.Resolve(target, thread)
	}
	if target != "" || thread != 0 {
		return publication.Route{}, publication.Code("target_not_allowed")
	}
	return publication.Route{ChatID: s.channel}, nil
}

func (s *Store) check(chat string, thread int64) error {
	if s.targets != nil {
		_, err := s.targets.Check(chat, thread)
		return err
	}
	if chat != s.channel || thread != 0 {
		return publication.Code("database_channel_mismatch")
	}
	return nil
}
