package publication

import (
	"context"
	"errors"
	"testing"
	"time"
)

// journalStub implements only the behavior this test exercises. Any unintended
// read/claim/stop operation fails immediately through the embedded nil interface.
type journalStub struct {
	Journal
	states []PartState
}

func (s *journalStub) SetPart(_ context.Context, _ string, _ int, state PartState, _ *int64, _ *string) error {
	s.states = append(s.states, state)
	return nil
}

type failingSender struct {
	failure error
	calls   int
}

func (s *failingSender) Send(context.Context, string) (int64, error) { s.calls++; return 0, s.failure }

func TestRetryRequiresSafeBoundedDelay(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     PartState
		delay     time.Duration
		wantCalls int
	}{
		{"safe", PartFailed, time.Second, 3},
		{"unknown", PartUnknown, time.Second, 1},
		{"too_long", PartFailed, 11 * time.Second, 1},
		{"negative", PartFailed, -time.Second, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal := &journalStub{}
			sender := &failingSender{failure: &SendFailure{Outcome: tc.state, Code: "test_failure", RetryAfter: &tc.delay}}
			p := NewPublisher(journal, sender, 6)
			defer p.Close()
			var delays []time.Duration
			p.wait = func(_ context.Context, delay time.Duration) error { delays = append(delays, delay); return nil }
			if err := p.sendPart("test", PendingPart{Number: 1, Text: "text"}); err == nil {
				t.Fatal("failure lost")
			}
			if sender.calls != tc.wantCalls || len(journal.states) != 2*tc.wantCalls || len(delays) != tc.wantCalls-1 {
				t.Fatal(sender.calls, journal.states, delays)
			}
		})
	}
}

func TestCanceledCallerDoesNotClaimNewPublication(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := NewPublisher(&journalStub{}, &failingSender{}, 6)
	defer p.Close()
	if _, err := p.Publish(ctx, digest()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
