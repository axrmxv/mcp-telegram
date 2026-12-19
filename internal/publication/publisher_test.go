package publication

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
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
			if err := p.sendPart(t.Context(), "test", PendingPart{Number: 1, Text: "text"}); err == nil {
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

type timingJournal struct{ journalStub }

func (*timingJournal) Pending(context.Context, string) ([]PendingPart, error) {
	return []PendingPart{{Number: 1, Text: "post"}}, nil
}

func (*timingJournal) Stop(context.Context, string) error { return nil }

type timedSender struct{ times []time.Time }

func (s *timedSender) Send(context.Context, string) (int64, error) {
	s.times = append(s.times, time.Now())
	return int64(len(s.times)), nil
}

func TestDigestIntervalIsPaidBeforeNextSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &timedSender{}
		p := NewPublisher(&timingJournal{}, sender, 6)
		defer p.Close()
		start := time.Now()
		p.deliver("first")
		if time.Since(start) != 0 {
			t.Fatal("delayed completion after last part")
		}
		time.Sleep(100 * time.Millisecond)
		p.deliver("second")
		if len(sender.times) != 2 || sender.times[1].Sub(sender.times[0]) != partInterval || time.Since(start) != partInterval {
			t.Fatal("unexpected inter-digest delay", sender.times)
		}
	})
}
