package sqlitejournal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func rewriteEdit(t *testing.T, s *Store, editor int64, id, token string) (publication.ArticleRequest, approval.Edit) {
	t.Helper()
	in := storeReviewRequest()
	in.PublicationID = id
	if _, _, err := s.CreateReview(t.Context(), in, editor, token); err != nil {
		t.Fatal(err)
	}
	if err := s.DeliverReview(t.Context(), id, token, 40, false); err != nil {
		t.Fatal(err)
	}
	e := approval.Edit{PublicationID: id, Token: token, Field: "instruction", PromptID: 41}
	if err := s.SaveEdit(t.Context(), editor, e); err != nil {
		t.Fatal(err)
	}
	return in, e
}

func requireRewriteState(t *testing.T, s *Store, editor, messageID int64, want string) {
	t.Helper()
	if state, err := s.RewriteState(t.Context(), editor, messageID); err != nil || state != want {
		t.Fatalf("rewrite state = %q, err = %v; want %q", state, err, want)
	}
}

func TestReviewEditMigrationPreservesActiveSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite3")
	db, err := sql.Open("sqlite", sqliteURI(path))
	if err != nil {
		t.Fatal(err)
	}
	// This is the deployed schema before instruction edits and rewrite jobs.
	oldSchema := strings.Split(schema, "CREATE TABLE IF NOT EXISTS review_rewrites")[0]
	oldSchema = strings.Replace(oldSchema, "'post','instruction','image'", "'post','article','title'", 1)
	if _, err = db.ExecContext(t.Context(), oldSchema); err != nil {
		t.Fatal(err)
	}
	old := &Store{db: db}
	in := storeReviewRequest()
	token := strings.Repeat("a", 32)
	if _, _, err = old.CreateReview(t.Context(), in, 123, token); err != nil {
		t.Fatal(err)
	}
	if err = old.DeliverReview(t.Context(), in.PublicationID, token, 40, false); err != nil {
		t.Fatal(err)
	}
	e := approval.Edit{PublicationID: in.PublicationID, Token: token, Field: "post", PromptID: 41}
	if err = old.SaveEdit(t.Context(), 123, e); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if got, err := s.GetEdit(t.Context(), 123); err != nil || got != e {
		t.Fatal("migration lost active edit", got, err)
	}
	if got, err := s.Review(t.Context(), in.PublicationID); err != nil || !reflect.DeepEqual(got.Request, in) || got.State != "pending" || got.MessageID != 40 {
		t.Fatal("migration altered review", got, err)
	}
	e.Field = "instruction"
	if err = s.SaveEdit(t.Context(), 123, e); err != nil {
		t.Fatal("migrated table rejects instruction edits", err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil || !created {
		t.Fatal("migration did not create rewrite journal", created, err)
	}
	var before, after int
	if err = s.db.QueryRowContext(t.Context(), "PRAGMA schema_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err = s.initialize(t.Context(), "-100123456"); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRowContext(t.Context(), "PRAGMA schema_version").Scan(&after); err != nil || before != after {
		t.Fatal("current schema was needlessly migrated again", before, after, err)
	}
	if got, err := s.GetEdit(t.Context(), 123); err != nil || got != e {
		t.Fatal("repeat initialization lost edit", got, err)
	}
}

func TestNewReviewSchemaNeedsNoEditMigration(t *testing.T) {
	s := testStore(t)
	var before, after int
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA schema_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateReviewEdits(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA schema_version").Scan(&after); err != nil || before != after {
		t.Fatal("new database was migrated unnecessarily", before, after, err)
	}
}

func TestRewriteAppliesOneRevisionAndPreservesMCPIdentity(t *testing.T) {
	s := testStore(t)
	in, e := rewriteEdit(t, s, 123, "rewrite:apply", strings.Repeat("a", 32))
	requireRewriteState(t, s, 123, 100, "")
	if created, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil || !created {
		t.Fatal(created, err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil || created {
		t.Fatal("duplicate instruction was accepted", created, err)
	}
	updated := in

	updated.Announcement = "Пост после правки словами 🤖"
	newToken := strings.Repeat("b", 32)
	d, err := s.ApplyRewrite(t.Context(), 123, e, 100, updated, newToken)
	original, _ := json.Marshal(in)
	if err != nil || !reflect.DeepEqual(d.Request, updated) || d.Original != string(original) || d.State != "preparing" || d.Revision != 2 || d.MessageID != 0 || d.Token != newToken {
		t.Fatal("wrong rewritten draft", d, err)
	}
	requireRewriteState(t, s, 123, 100, "applied")
	if _, err = s.GetEdit(t.Context(), 123); !errors.Is(err, publication.Code("edit_not_started")) {
		t.Fatal("rewrite did not consume edit session", err)
	}
	if _, err = s.ReviewByToken(t.Context(), e.Token); !errors.Is(err, publication.Code("publication_not_found")) {
		t.Fatal("stale approval token survived", err)
	}
	if retry, created, err := s.CreateReview(t.Context(), in, 123, strings.Repeat("c", 32)); err != nil || created || !reflect.DeepEqual(retry.Request, updated) || retry.Revision != 2 {
		t.Fatal("original MCP retry overwrote rewritten text", retry, created, err)
	}
	if _, err = s.ApplyRewrite(t.Context(), 123, e, 100, in, strings.Repeat("d", 32)); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("replayed model result changed draft", err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil || created {
		t.Fatal("completed instruction replay was not deduplicated", created, err)
	}
	if err = s.FailRewrite(t.Context(), 123, 100, "late_failure"); err != nil {
		t.Fatal(err)
	}
	requireRewriteState(t, s, 123, 100, "applied")
	var deliveries, events int
	if err = s.db.QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM articles)+(SELECT count(*) FROM publications)").Scan(&deliveries); err != nil || deliveries != 0 {
		t.Fatal("rewriting created a public delivery", deliveries, err)
	}
	if err = s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM events WHERE publication_id=? AND action='review_rewritten'", in.PublicationID).Scan(&events); err != nil || events != 1 {
		t.Fatal("rewrite event was not exactly once", events, err)
	}
}

func TestRewriteRejectsMismatchedSessionAndInvalidOutput(t *testing.T) {
	s := testStore(t)
	in, e := rewriteEdit(t, s, 123, "rewrite:guard", strings.Repeat("a", 32))
	for _, messageID := range []int64{0, -1} {
		created, err := s.BeginRewrite(t.Context(), 123, e, messageID)
		if created {
			t.Fatal("invalid message ID consumed")
		}
		checkCode(t, err, "invalid_message_id")
	}
	wrong := e
	wrong.PromptID++
	if created, err := s.BeginRewrite(t.Context(), 123, wrong, 100); created || !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("wrong prompt started a rewrite", created, err)
	}
	if created, err := s.BeginRewrite(t.Context(), 124, e, 100); created || !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("wrong editor started a rewrite", created, err)
	}
	if _, err := s.ApplyRewrite(t.Context(), 123, e, 100, in, strings.Repeat("b", 32)); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("unrecorded model work applied", err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil || !created {
		t.Fatal(created, err)
	}
	tests := []struct {
		name, token string
		editor, msg int64
		edit        approval.Edit
		request     publication.ArticleRequest
	}{
		{"other editor", strings.Repeat("b", 32), 124, 100, e, in},
		{"other message", strings.Repeat("b", 32), 123, 101, e, in},
		{"other prompt", strings.Repeat("b", 32), 123, 100, wrong, in},
		{"same token", e.Token, 123, 100, e, in},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.ApplyRewrite(t.Context(), tc.editor, tc.edit, tc.msg, tc.request, tc.token)
			checkCode(t, err, "review_changed")
		})
	}
	wrongID := in
	wrongID.PublicationID += ":other"
	if _, err := s.ApplyRewrite(t.Context(), 123, e, 100, wrongID, strings.Repeat("b", 32)); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("model changed publication ID", err)
	}
	invalid := in
	invalid.Announcement = ""
	if _, err := s.ApplyRewrite(t.Context(), 123, e, 100, invalid, strings.Repeat("b", 32)); err == nil {
		t.Fatal("invalid model output applied")
	}
	requireRewriteState(t, s, 123, 100, "running")
	if d, err := s.Review(t.Context(), in.PublicationID); err != nil || !reflect.DeepEqual(d.Request, in) || d.Revision != 1 || d.State != "pending" {
		t.Fatal("rejected rewrite mutated draft", d, err)
	}
	if got, err := s.GetEdit(t.Context(), 123); err != nil || got != e {
		t.Fatal("rejected rewrite consumed session", got, err)
	}
}

func TestOneOffRewriteRechecksQueueAndExplicitSelection(t *testing.T) {
	s := testStore(t)
	in, prompt := rewriteEdit(t, s, 123, "rewrite:one", strings.Repeat("a", 32))
	oneOff := prompt
	oneOff.PromptID = 0
	if started, err := s.BeginRewrite(t.Context(), 123, oneOff, 100); started || !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("ignored explicit selection", started, err)
	}
	if err := s.CancelEdit(t.Context(), 123); err != nil {
		t.Fatal(err)
	}
	if started, err := s.BeginRewrite(t.Context(), 123, oneOff, 100); !started || err != nil {
		t.Fatal(started, err)
	}
	other := in
	other.PublicationID = "rewrite:two"
	if _, _, err := s.CreateReview(t.Context(), other, 123, strings.Repeat("b", 32)); err != nil {
		t.Fatal(err)
	}
	if started, err := s.BeginRewrite(t.Context(), 123, oneOff, 101); started || !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("ambiguous request reached model", started, err)
	}
	if _, err := s.ApplyRewrite(t.Context(), 123, oneOff, 100, in, strings.Repeat("c", 32)); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("applied implicit rewrite after queue changed", err)
	}
}

func TestRewriteCannotApplyAfterDecisionOrSessionChange(t *testing.T) {
	for _, transition := range []string{"approved", "rejected", "cancelled", "new_prompt", "new_revision"} {
		t.Run(transition, func(t *testing.T) {
			s := testStore(t)
			in, e := rewriteEdit(t, s, 123, "rewrite:stale", strings.Repeat("a", 32))
			if _, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil {
				t.Fatal(err)
			}
			switch transition {
			case "approved", "rejected":
				if _, changed, err := s.DecideReview(t.Context(), e.Token, 123, 40, transition == "approved"); err != nil || !changed {
					t.Fatal(changed, err)
				}
			case "cancelled":
				if err := s.CancelEdit(t.Context(), 123); err != nil {
					t.Fatal(err)
				}
			case "new_prompt":
				newEdit := e
				newEdit.PromptID++
				if err := s.SaveEdit(t.Context(), 123, newEdit); err != nil {
					t.Fatal(err)
				}
			case "new_revision":
				changed := in
				changed.Announcement = "Ручная правка редактора"
				if _, err := s.ReplaceReview(t.Context(), 123, e, changed, strings.Repeat("b", 32)); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.Review(t.Context(), in.PublicationID)
			if err != nil {
				t.Fatal(err)
			}
			changed := in
			changed.Announcement = "Поздний ответ модели"
			if _, err := s.ApplyRewrite(t.Context(), 123, e, 100, changed, strings.Repeat("c", 32)); !errors.Is(err, publication.Code("review_changed")) {
				t.Fatal("late rewrite applied", err)
			}
			after, err := s.Review(t.Context(), in.PublicationID)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatal("late rewrite changed revision or decision", before, after, err)
			}
			if created, err := s.BeginRewrite(t.Context(), 123, e, 101); created || !errors.Is(err, publication.Code("review_changed")) {
				t.Fatal("stale session started new model work", created, err)
			}
		})
	}
}

func TestRewriteRecoveryDoesNotRepeatModelWork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewrite.sqlite3")
	s, err := Open(t.Context(), path, "-100123456")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	in, e := rewriteEdit(t, s, 123, "rewrite:restart", strings.Repeat("a", 32))
	for _, id := range []int64{100, 101} {
		if _, err = s.BeginRewrite(t.Context(), 123, e, id); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.FailRewrite(t.Context(), 123, 101, "model_unavailable"); err != nil {
		t.Fatal(err)
	}
	other, otherEdit := rewriteEdit(t, s, 124, "rewrite:completed", strings.Repeat("b", 32))
	if _, err = s.BeginRewrite(t.Context(), 124, otherEdit, 100); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ApplyRewrite(t.Context(), 124, otherEdit, 100, other, strings.Repeat("c", 32)); err != nil {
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
	requireRewriteState(t, s, 123, 100, "interrupted")
	requireRewriteState(t, s, 123, 101, "failed")
	requireRewriteState(t, s, 124, 100, "applied")
	if got, err := s.GetEdit(t.Context(), 123); err != nil || got != e {
		t.Fatal("restart lost pending instruction prompt", got, err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil || created {
		t.Fatal("restart repeated an interrupted model request", created, err)
	}
	if _, err = s.ApplyRewrite(t.Context(), 123, e, 100, in, strings.Repeat("d", 32)); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("interrupted model result applied after restart", err)
	}
	if err = s.FailRewrite(t.Context(), 123, 100, "late_failure"); err != nil {
		t.Fatal(err)
	}
	requireRewriteState(t, s, 123, 100, "interrupted")
	if created, err := s.BeginRewrite(t.Context(), 123, e, 102); err != nil || !created {
		t.Fatal("new explicit instruction blocked after restart", created, err)
	}
}

func TestRewriteRateLimitCountsFailuresAndIsPerEditor(t *testing.T) {
	s := testStore(t)
	_, e := rewriteEdit(t, s, 123, "rewrite:limit", strings.Repeat("a", 32))
	for i := int64(1); i <= 20; i++ {
		if created, err := s.BeginRewrite(t.Context(), 123, e, i); err != nil || !created {
			t.Fatal(i, created, err)
		}
		if err := s.FailRewrite(t.Context(), 123, i, "rewrite_failed"); err != nil {
			t.Fatal(err)
		}
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 21); created || !errors.Is(err, publication.Code("rewrite_rate_limited")) {
		t.Fatal("21st hourly request allowed", created, err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 20); err != nil || created {
		t.Fatal("deduplicated request consumed quota", created, err)
	}
	_, other := rewriteEdit(t, s, 124, "rewrite:other-editor", strings.Repeat("b", 32))
	if created, err := s.BeginRewrite(t.Context(), 124, other, 1); err != nil || !created {
		t.Fatal("another editor inherited quota", created, err)
	}
	if _, err := s.db.ExecContext(t.Context(), "UPDATE review_rewrites SET created=? WHERE editor=123 AND message_id=1", now()-3601); err != nil {
		t.Fatal(err)
	}
	if created, err := s.BeginRewrite(t.Context(), 123, e, 21); err != nil || !created {
		t.Fatal("old request did not expire from hourly quota", created, err)
	}
}

func TestRewriteFailureStoresOnlySafeCodeAndIsTerminal(t *testing.T) {
	s := testStore(t)
	in, e := rewriteEdit(t, s, 123, "rewrite:failure", strings.Repeat("a", 32))
	if _, err := s.BeginRewrite(t.Context(), 123, e, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.FailRewrite(t.Context(), 123, 100, "provider returned secret: draft text"); err != nil {
		t.Fatal(err)
	}
	requireRewriteState(t, s, 123, 100, "failed")
	var code string
	if err := s.db.QueryRowContext(t.Context(), "SELECT error FROM review_rewrites WHERE editor=123 AND message_id=100").Scan(&code); err != nil || code != "rewrite_failed" {
		t.Fatal("unsafe provider error persisted", code, err)
	}
	if _, err := s.ApplyRewrite(t.Context(), 123, e, 100, in, strings.Repeat("b", 32)); !errors.Is(err, publication.Code("review_changed")) {
		t.Fatal("failed model request applied", err)
	}
	if err := s.FailRewrite(t.Context(), 123, 100, "other_failure"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(t.Context(), "SELECT error FROM review_rewrites WHERE editor=123 AND message_id=100").Scan(&code); err != nil || code != "rewrite_failed" {
		t.Fatal("terminal failure was overwritten", code, err)
	}
}

func TestRewriteConcurrentDuplicateStartsOnce(t *testing.T) {
	s := testStore(t)
	_, e := rewriteEdit(t, s, 123, "rewrite:concurrent", strings.Repeat("a", 32))
	const workers = 12
	results := make(chan bool, workers)
	errors := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			created, err := s.BeginRewrite(t.Context(), 123, e, 100)
			results <- created
			errors <- err
		})
	}
	wg.Wait()
	close(results)
	close(errors)
	count := 0
	for created := range results {
		if created {
			count++
		}
	}
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != 1 {
		t.Fatalf("concurrent instruction consumed %d times", count)
	}
}
