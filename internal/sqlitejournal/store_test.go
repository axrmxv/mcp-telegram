package sqlitejournal

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestStoreLockChannelAndRateLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pub.sqlite3")
	s, err := Open(context.Background(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Open(context.Background(), path, "-100123456")
	checkCode(t, err, "database_in_use")
	d := digest()
	if _, err = s.Create(context.Background(), d, []string{d.Text}, 1); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	_, err = Open(context.Background(), path, "-100999")
	checkCode(t, err, "database_channel_mismatch")
	s, err = Open(context.Background(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	created, err := s.Create(context.Background(), d, []string{d.Text}, 1)
	if err != nil || created {
		t.Fatal(created, err)
	}
	d.PublicationID = "new"
	_, err = s.Create(context.Background(), d, []string{d.Text}, 1)
	checkCode(t, err, "publication_rate_limited")
}

func TestTerminalTransitions(t *testing.T) {
	for _, terminal := range []string{"sent", "unknown"} {
		t.Run(terminal, func(t *testing.T) {
			s := testStore(t)
			d := digest()
			_, _ = s.Create(context.Background(), d, []string{d.Text}, 100)
			_ = s.SetPart(context.Background(), d.PublicationID, 1, "sending", nil, nil)
			var id *int64
			if terminal == "sent" {
				n := int64(7)
				id = &n
			}
			if err := s.SetPart(context.Background(), d.PublicationID, 1, publication.PartState(terminal), id, nil); err != nil {
				t.Fatal(err)
			}
			checkCode(t, s.SetPart(context.Background(), d.PublicationID, 1, "sending", nil, nil), "invalid_part_transition")
		})
	}
	s := testStore(t)
	d := digest()
	_, _ = s.Create(context.Background(), d, []string{d.Text}, 100)
	_ = s.SetPart(context.Background(), d.PublicationID, 1, "sending", nil, nil)
	checkCode(t, s.SetPart(context.Background(), d.PublicationID, 1, "sent", nil, nil), "invalid_sent_result")
}

func TestPersistedJournalCompatibility(t *testing.T) {
	// Synthetic fixture produced by the original Store at commit 941e80b.
	path := filepath.Join(t.TempDir(), "legacy.sqlite3")
	fixture, err := os.ReadFile("testdata/publication-journal.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(context.Background(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	result := mustStatus(t, s, "legacy:sent", "published")
	messageID := int64(42)
	want := publication.Snapshot{
		ChatID:          "-100123456",
		PublicationID:   "legacy:sent",
		PublicationDate: "2026-10-01",
		Status:          publication.Published,
		ContentSHA256:   "9573fc34c752f6f3263bd3e3a104fd40117770153d7ade7b7f773420877ef59e",
		Parts:           []publication.Part{{Number: 1, State: publication.PartSent, MessageID: &messageID, Attempts: 1}},
	}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("legacy snapshot = %+v, want %+v", result, want)
	}
	mustStatus(t, s, "legacy:interrupted", "unknown")
	d := publication.Digest{PublicationID: "legacy:sent", PublicationDate: "2026-10-01", Text: "Старый выпуск\nhttps://go.dev/"}
	if text, err := s.PartText(context.Background(), d.PublicationID, 1); err != nil || text != d.Text {
		t.Fatalf("legacy part text = %q, err = %v", text, err)
	}
	created, err := s.Create(context.Background(), d, []string{d.Text}, 100)
	if err != nil || created {
		t.Fatal(created, err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM events WHERE action='unknown:interrupted'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

// Independent SQLite connections must also serialize the durable claim.
func TestAtomicClaim(t *testing.T) {
	s := testStore(t)
	connection, err := sql.Open("sqlite", s.dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	other := &Store{db: connection, channel: s.channel}
	var created atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		target := s
		if i%2 == 0 {
			target = other
		}
		wg.Go(func() {
			ok, err := target.Create(context.Background(), digest(), []string{digest().Text}, 100)
			if err != nil {
				t.Error(err)
			}
			if ok {
				created.Add(1)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatal(created.Load())
	}
}

func (s *Store) dbDSNForTest(t *testing.T) string {
	t.Helper()
	var sequence int
	var name, path string
	if err := s.db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	return sqliteURI(path)
}
