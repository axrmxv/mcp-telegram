// Package sqlitejournal owns durable publication storage and its process lock.
package sqlitejournal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	_ "modernc.org/sqlite"

	"mcp-telegram/internal/publication"
)

//go:embed schema.sql
var schema string

type Store struct {
	publicationLimit int
	channel          string
	targets          *publication.Targets
	db               *sql.DB
	lock             *flock.Flock
}

var _ publication.Journal = (*Store)(nil)

func Open(ctx context.Context, path, channel string) (*Store, error) {
	return openStore(ctx, path, channel, nil, "")
}

func openStore(ctx context.Context, path, channel string, targets *publication.Targets, botID string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	l := flock.New(strings.TrimSuffix(path, filepath.Ext(path)) + ".lock")
	ok, err := l.TryLock()
	if err != nil || !ok {
		return nil, publication.Code("database_in_use")
	}
	db, err := sql.Open("sqlite", sqliteURI(path))
	if err != nil {
		_ = l.Unlock()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, lock: l, channel: channel, targets: targets}
	if err := s.initializeBound(ctx, channel, botID); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initialize(ctx context.Context, channel string) error {
	return s.initializeBound(ctx, channel, "")
}

func (s *Store) initializeBound(ctx context.Context, channel, botID string) error {
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO metadata VALUES ('channel', ?)", channel); err != nil {
		return err
	}
	var current string
	if err := s.db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='channel'").Scan(&current); err != nil {
		return err
	}
	if err := s.validateBinding(ctx, current, botID); err != nil {
		return err
	}
	if err := s.migrateReviewEdits(ctx); err != nil {
		return err
	}
	if err := s.migrateReviewPages(ctx); err != nil {
		return err
	}
	return s.migrateRoutes(ctx, current, botID)
}

// SQLite cannot change a CHECK constraint in place. Replace the old table in
// one transaction and retain only supported edit sessions.
func (s *Store) migrateReviewEdits(ctx context.Context) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var definition string
		if err := tx.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='review_edits'").Scan(&definition); err != nil {
			return err
		}
		if strings.Contains(definition, "'image'") && strings.Contains(definition, "'instruction'") && !strings.Contains(definition, "'article'") {
			return nil
		}
		_, err := tx.ExecContext(ctx, `CREATE TABLE review_edits_migrated (
		 editor INTEGER PRIMARY KEY, review_id TEXT NOT NULL REFERENCES reviews(id), token TEXT NOT NULL,
		 field TEXT NOT NULL CHECK(field IN ('post','instruction','image')),
		 prompt_id INTEGER NOT NULL CHECK(prompt_id > 0)
		);
		INSERT INTO review_edits_migrated(editor,review_id,token,field,prompt_id)
		 SELECT editor,review_id,token,field,prompt_id FROM review_edits WHERE field IN ('post','instruction','image');
		DROP TABLE review_edits;
		ALTER TABLE review_edits_migrated RENAME TO review_edits;`)
		return err
	})
}

func sqliteURI(path string) string {
	path = filepath.ToSlash(path)
	// A drive letter belongs to the URI path, never its authority (file://C:).
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{"_pragma": {"journal_mode(WAL)", "foreign_keys(1)", "synchronous(FULL)", "busy_timeout(5000)"}, "_txlock": {"immediate"}}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Store) Close() error { return errors.Join(s.db.Close(), s.lock.Unlock()) }

func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, "SELECT count(*) FROM metadata").Scan(&n)
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func event(ctx context.Context, tx *sql.Tx, pid string, number any, action string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO events VALUES (NULL,?,?,?,?)", pid, number, action, now())
	return err
}

func (s *Store) transaction(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Create(ctx context.Context, d publication.Digest, parts []string, hourlyLimit int) (bool, error) {
	created := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var text, date, target, chat string
		var thread int64
		err := tx.QueryRowContext(ctx, "SELECT text,date,target_chat_id,channel,message_thread_id FROM publications WHERE id=?", d.PublicationID).Scan(&text, &date, &target, &chat, &thread)
		if err == nil {
			if text != d.Text || date != d.PublicationDate || d.TargetChatID != target || d.MessageThreadID != thread {
				return publication.Code("publication_conflict")
			}
			return s.check(chat, thread)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var articleExists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM articles WHERE id=?) OR EXISTS(SELECT 1 FROM reviews WHERE id=?)", d.PublicationID, d.PublicationID).Scan(&articleExists); err != nil {
			return err
		}
		if articleExists {
			return publication.Code("publication_conflict")
		}
		route, err := s.resolve(d.TargetChatID, d.MessageThreadID)
		if err != nil {
			return err
		}
		if err := checkPublicationLimit(ctx, tx, hourlyLimit); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO publications(id,date,text,sha,active,created,channel,target_chat_id,message_thread_id) VALUES (?,?,?,?,1,?,?,?,?)", d.PublicationID, d.PublicationDate, d.Text, fmt.Sprintf("%x", sha256.Sum256([]byte(d.Text))), now(), route.ChatID, d.TargetChatID, route.MessageThreadID); err != nil {
			return err
		}
		for i, text := range parts {
			if _, err = tx.ExecContext(ctx, "INSERT INTO parts(publication_id,number,text,state) VALUES (?,?,?,'pending')", d.PublicationID, i+1, text); err != nil {
				return err
			}
		}
		created = true
		return event(ctx, tx, d.PublicationID, nil, "created")
	})
	return created && err == nil, err
}

func checkPublicationLimit(ctx context.Context, tx *sql.Tx, hourlyLimit int) error {
	cutoff := now() - 3600
	var count int
	const query = `SELECT (SELECT count(*) FROM publications WHERE created>?) +
	                      (SELECT count(*) FROM articles WHERE created>?) +
                          (SELECT count(*) FROM transfer_claims WHERE created>?)`
	if err := tx.QueryRowContext(ctx, query, cutoff, cutoff, cutoff).Scan(&count); err != nil {
		return err
	}
	if count >= hourlyLimit {
		return publication.Code("publication_rate_limited")
	}
	return nil
}

func (s *Store) Status(ctx context.Context, pid string) (publication.Snapshot, error) {
	p := publication.Snapshot{PublicationID: pid, Parts: []publication.Part{}}
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var active bool
		err := tx.QueryRowContext(ctx, "SELECT date,sha,active,channel,message_thread_id FROM publications WHERE id=?", pid).Scan(&p.PublicationDate, &p.ContentSHA256, &active, &p.ChatID, &p.MessageThreadID)
		if errors.Is(err, sql.ErrNoRows) {
			return publication.Code("publication_not_found")
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT number,state,message_id,attempts,error FROM parts WHERE publication_id=? ORDER BY number", pid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var part publication.Part
			if err = rows.Scan(&part.Number, &part.State, &part.MessageID, &part.Attempts, &part.Error); err != nil {
				return err
			}
			p.Parts = append(p.Parts, part)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		p.Status = publication.StateOf(active, p.Parts)
		p.NeedsReconciliation = p.Status.NeedsReconciliation()
		return nil
	})
	return p, err
}

func (s *Store) Pending(ctx context.Context, pid string) ([]publication.PendingPart, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT number,text FROM parts WHERE publication_id=? AND state='pending' ORDER BY number", pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parts []publication.PendingPart
	for rows.Next() {
		var p publication.PendingPart
		if err = rows.Scan(&p.Number, &p.Text); err != nil {
			return nil, err
		}
		parts = append(parts, p)
	}
	return parts, rows.Err()
}

func (s *Store) PartText(ctx context.Context, pid string, number int) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, "SELECT text FROM parts WHERE publication_id=? AND number=?", pid, number).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		err = publication.Code("part_not_found")
	}
	return text, err
}

func (s *Store) SetPart(ctx context.Context, pid string, number int, state publication.PartState, messageID *int64, failure *string) error {
	if state == publication.PartSent {
		if messageID == nil || *messageID <= 0 || failure != nil {
			return publication.Code("invalid_sent_result")
		}
	} else if messageID != nil {
		return publication.Code("message_id_requires_sent_state")
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var old publication.PartState
		var active bool
		err := tx.QueryRowContext(ctx, "SELECT parts.state,publications.active FROM parts JOIN publications ON publications.id=parts.publication_id WHERE publication_id=? AND number=?", pid, number).Scan(&old, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return publication.Code("part_not_found")
		}
		if err != nil {
			return err
		}
		valid := old.CanTransitionTo(state)
		if !active || !valid {
			return publication.Code("invalid_part_transition")
		}
		increment := 0
		if state == publication.PartSending {
			increment = 1
		}
		if _, err = tx.ExecContext(ctx, "UPDATE parts SET state=?,message_id=?,error=?,attempts=attempts+? WHERE publication_id=? AND number=?", state, messageID, failure, increment, pid, number); err != nil {
			return err
		}
		action := string(state)
		if failure != nil {
			action += ":" + *failure
		}
		return event(ctx, tx, pid, number, action)
	})
}

// Stop also covers crashes/cancellation between sendMessage and saving its reply.
func (s *Store) Stop(ctx context.Context, pid string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO events SELECT NULL,publication_id,number,'unknown:interrupted',? FROM parts WHERE publication_id=? AND state='sending'", now(), pid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE parts SET state='unknown',error='interrupted' WHERE publication_id=? AND state='sending'", pid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE publications SET active=0 WHERE id=?", pid); err != nil {
			return err
		}
		return event(ctx, tx, pid, nil, "stopped")
	})
}
