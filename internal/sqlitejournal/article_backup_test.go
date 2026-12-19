package sqlitejournal

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestColdBackupRestoresArticleReceipt(t *testing.T) {
	ctx := t.Context()
	const id = "locus-ai:pilot:backup"
	source, backup, restoredDir := t.TempDir(), t.TempDir(), t.TempDir()
	const filename = "publications.sqlite3"
	store, err := Open(ctx, filepath.Join(source, filename), articleTestChannel)
	if err != nil {
		t.Fatal(err)
	}
	before := func() publication.ArticleStatus {
		defer func() {
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		}()
		claimTestArticle(t, store, reserveTestArticle(t, store, id))
		if err := store.FinishArticleStage(ctx, id, publication.PageStage, articlePageConfirmed()); err != nil {
			t.Fatal(err)
		}
		claimTestArticle(t, store, getArticle(t, store, id))
		if err := store.FinishArticleStage(ctx, id, publication.AnnouncementStage, publication.ArticleOutcome{
			State: publication.ArticlePublished, MessageID: 42,
		}); err != nil {
			t.Fatal(err)
		}
		return getArticle(t, store, id)
	}()
	// Cold snapshots include every journal sidecar left after the last connection closes.
	if err := os.CopyFS(backup, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(restoredDir, os.DirFS(backup)); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(ctx, filepath.Join(restoredDir, filename), articleTestChannel)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err := restored.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if replay := reserveTestArticle(t, restored, id); !reflect.DeepEqual(replay, before) || replay.Status != publication.ArticlePublished || replay.MessageID != 42 {
		t.Fatalf("restored receipt = %+v, original = %+v", replay, before)
	}
}
