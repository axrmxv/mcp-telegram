package sqlitejournal

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-telegram/internal/publication"
)

func TestIdempotencyAndConflict(t *testing.T) {
	s := testStore(t)
	var calls atomic.Int32
	p := publisher(t, s, func(context.Context, string) (int64, error) { calls.Add(1); return 17, nil })
	d := digest()
	first, err := p.Publish(context.Background(), d)
	if err != nil || first.Status != "published" {
		t.Fatal(first, err)
	}
	second, err := p.Publish(context.Background(), d)
	if err != nil || second.ContentSHA256 != first.ContentSHA256 || calls.Load() != 1 {
		t.Fatal(second, err, calls.Load())
	}
	d.Text += " changed"
	_, err = p.Publish(context.Background(), d)
	checkCode(t, err, "publication_conflict")
	d = digest()
	d.PublicationDate = "2026-10-03"
	_, err = p.Publish(context.Background(), d)
	checkCode(t, err, "publication_conflict")
}

func TestConcurrentCallsAndCancellation(t *testing.T) {
	s := testStore(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	p := publisher(t, s, func(context.Context, string) (int64, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return 17, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := p.Publish(ctx, digest()); done <- err }()
	<-entered
	cancel()
	if !errors.Is(<-done, context.Canceled) {
		t.Fatal("caller should cancel")
	}
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			result, err := p.Publish(context.Background(), digest())
			if err != nil || result.Status != "publishing" {
				t.Errorf("duplicate: %v %v", result, err)
			}
		})
	}
	wg.Wait()
	close(release)
	awaitPublished(t, s, digest().PublicationID)
	mustStatus(t, s, digest().PublicationID, "published")
	if calls.Load() != 1 {
		t.Fatal("duplicate send")
	}
}

func TestDeliveryOutcomesAndBoundedRetries(t *testing.T) {
	delay := time.Duration(0)
	cases := []struct {
		name    string
		failure error
		want    publication.State
		calls   int
	}{
		{"unknown", &publication.SendFailure{Outcome: "unknown", Code: "timeout"}, "unknown", 1},
		{"unknown_with_hint", &publication.SendFailure{Outcome: "unknown", Code: "timeout", RetryAfter: &delay}, "unknown", 1},
		{"unclassified", errors.New("sensitive URL"), "unknown", 1},
		{"rejected", &publication.SendFailure{Outcome: "failed", Code: "telegram_rejected_403"}, "failed", 1},
		{"safe_retry", &publication.SendFailure{Outcome: "failed", Code: "connection_not_established", RetryAfter: &delay}, "failed", 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			calls := 0
			p := publisher(t, s, func(context.Context, string) (int64, error) { calls++; return 0, tc.failure })
			result, err := p.Publish(context.Background(), digest())
			if err != nil || result.Status != tc.want || calls != tc.calls {
				t.Fatal(result, err, calls)
			}
			if strings.Contains(*result.Parts[0].Error, "sensitive") {
				t.Fatal("leaked raw error")
			}
			_, _ = p.Publish(context.Background(), digest())
			if calls != tc.calls {
				t.Fatal("repeated failed edition")
			}
		})
	}
}

func TestPartialResumeSkipsSentParts(t *testing.T) {
	s := testStore(t)
	var sent []string
	fail := true
	p := publisher(t, s, func(_ context.Context, text string) (int64, error) {
		sent = append(sent, text)
		if len(sent) == 2 && fail {
			return 0, &publication.SendFailure{Outcome: "failed", Code: "telegram_rejected_403"}
		}
		return int64(10 + len(sent)), nil
	})
	d := digest()
	d.Text = strings.Repeat("a", 3500) + "\n\n" + strings.Repeat("b", 1000)
	result, err := p.Publish(context.Background(), d)
	if err != nil || result.Status != "partial" {
		t.Fatal(result, err)
	}
	firstID := *result.Parts[0].MessageID
	fail = false
	result, err = p.Resume(context.Background(), d.PublicationID)
	if err != nil || result.Status != "published" || len(sent) != 3 || sent[2] != sent[1] || *result.Parts[0].MessageID != firstID {
		t.Fatal(result, err)
	}
}

func TestCrashRecoveryAndReconciliation(t *testing.T) {
	for _, present := range []bool{true, false} {
		t.Run(map[bool]string{true: "found", false: "absent"}[present], func(t *testing.T) {
			s := testStore(t)
			d := digest()
			_, err := s.Create(context.Background(), d, []string{d.Text}, 100)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.SetPart(context.Background(), d.PublicationID, 1, "sending", nil, nil); err != nil {
				t.Fatal(err)
			}
			// Simulates Telegram accepting the request and process death before saving the ID.
			if err = s.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			mustStatus(t, s, d.PublicationID, "unknown")
			checkCode(t, s.PrepareResume(context.Background(), d.PublicationID), "reconcile_unknown_first")
			calls := 0
			p := publisher(t, s, func(context.Context, string) (int64, error) { calls++; return 22, nil })
			_, _ = p.Publish(context.Background(), d)
			if calls != 0 {
				t.Fatal("unknown retried")
			}
			var id *int64
			if present {
				n := int64(21)
				id = &n
			}
			if err = s.Reconcile(context.Background(), d.PublicationID, 1, id); err != nil {
				t.Fatal(err)
			}
			result, err := p.Resume(context.Background(), d.PublicationID)
			if err != nil || result.Status != "published" {
				t.Fatal(result, err)
			}
			if present && calls != 0 || !present && calls != 1 {
				t.Fatal(calls)
			}
		})
	}
}

func TestShutdownAndClosedPublisher(t *testing.T) {
	s := testStore(t)
	entered := make(chan struct{})
	p := publisher(t, s, func(ctx context.Context, _ string) (int64, error) { close(entered); <-ctx.Done(); return 0, ctx.Err() })
	done := make(chan struct{})
	go func() { _, _ = p.Publish(context.Background(), digest()); close(done) }()
	<-entered
	p.Close()
	<-done
	mustStatus(t, s, digest().PublicationID, "unknown")
	d := digest()
	d.PublicationID = "new"
	_, err := p.Publish(context.Background(), d)
	checkCode(t, err, "service_stopping")
	_, err = s.Status(context.Background(), "new")
	checkCode(t, err, "publication_not_found")
}

func TestShutdownRecordsSendOutcome(t *testing.T) {
	for _, tc := range []struct {
		name   string
		id     int64
		err    error
		status publication.State
		state  publication.PartState
		code   string
	}{
		{"confirmed", 17, nil, publication.Published, publication.PartSent, ""},
		{"rejected", 0, &publication.SendFailure{Outcome: publication.PartFailed, Code: "telegram_rejected_403"}, publication.Failed, publication.PartFailed, "telegram_rejected_403"},
		{"uncertain", 0, context.Canceled, publication.Unknown, publication.PartUnknown, "transport_outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			entered := make(chan struct{})
			p := publisher(t, s, func(ctx context.Context, _ string) (int64, error) {
				close(entered)
				<-ctx.Done()
				return tc.id, tc.err
			})
			done := make(chan error, 1)
			go func() { _, err := p.Publish(t.Context(), digest()); done <- err }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatal("delivery did not start", err)
			}
			p.Close()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			part := mustStatus(t, s, digest().PublicationID, tc.status).Parts[0]
			if part.State != tc.state || part.Attempts != 1 {
				t.Fatal(part)
			}
			if tc.id != 0 {
				if part.MessageID == nil || *part.MessageID != tc.id || part.Error != nil {
					t.Fatal("missing send receipt", part)
				}
			} else if part.MessageID != nil || part.Error == nil || *part.Error != tc.code {
				t.Fatal("missing failure reason", part)
			}
		})
	}
}

func TestJournalFailureAfterSend(t *testing.T) {
	s := testStore(t)
	p := publisher(t, s, func(context.Context, string) (int64, error) {
		_, err := s.db.Exec(`CREATE TRIGGER reject_saved_result BEFORE UPDATE ON parts WHEN NEW.state='sent' BEGIN SELECT RAISE(ABORT,'simulated disk failure'); END`)
		if err != nil {
			t.Error(err)
			return 0, err
		}
		return 17, nil
	})
	result, err := p.Publish(context.Background(), digest())
	if err != nil || result.Status != "unknown" || result.Parts[0].MessageID != nil {
		t.Fatal(result, err)
	}
}
