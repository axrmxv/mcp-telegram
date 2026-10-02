package sqlitejournal

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mcp-telegram/internal/publication"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "publications.sqlite3"), "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

type senderFunc func(context.Context, string) (int64, error)

func (f senderFunc) Send(ctx context.Context, text string) (int64, error) { return f(ctx, text) }

func publisher(t *testing.T, s *Store, f senderFunc) *publication.Publisher {
	t.Helper()
	p := publication.NewPublisher(s, f, 100)
	t.Cleanup(p.Close)
	return p
}

func digest() publication.Digest {
	return publication.Digest{PublicationID: "edition:2026-10-02", PublicationDate: "2026-10-02", Text: "Дайджест\nhttps://go.dev/"}
}

func checkCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || publication.SafeError(err) != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func mustStatus(t *testing.T, s *Store, id string, want publication.State) publication.Snapshot {
	t.Helper()
	p, err := s.Status(context.Background(), id)
	if err != nil || p.Status != want {
		t.Fatalf("status = %+v, err = %v; want %s", p, err, want)
	}
	return p
}

func awaitPublished(t *testing.T, s *Store, id string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		result, err := s.Status(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status == publication.Published {
			return
		}
		select {
		case <-deadline:
			t.Fatal("accepted delivery did not finish")
		case <-ticker.C:
		}
	}
}
