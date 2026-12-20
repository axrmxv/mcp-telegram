package approval_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"mcp-telegram/internal/approval"
)

type shutdownJournal struct {
	approval.Journal
	offset int64
}

func (*shutdownJournal) ListReviews(context.Context, int64, bool) ([]approval.Draft, error) {
	return nil, nil
}

func (j *shutdownJournal) ReviewOffset(context.Context) (int64, error) { return j.offset, nil }

func (j *shutdownJournal) SaveReviewOffset(ctx context.Context, offset int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	j.offset = offset
	return nil
}

type shutdownBot struct {
	privateBot
	stop    context.CancelFunc
	delay   time.Duration
	handled int
}

func (b *shutdownBot) Answer(ctx context.Context, _, _ string) error {
	b.handled++
	b.stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(b.delay):
		return nil
	}
}

func TestShutdownDrainsOnlyActiveUpdate(t *testing.T) {
	for _, tc := range []struct {
		name           string
		delay, elapsed time.Duration
		offset         int64
	}{
		{"allow offset commit", time.Second, time.Second, 42},
		{"leave interrupted update for replay", time.Minute, 15 * time.Second, 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				journal := &shutdownJournal{offset: 41}
				bot := &shutdownBot{stop: cancel, delay: tc.delay}
				polls := 0
				bot.poll = func(context.Context, int64) ([]approval.Update, error) {
					polls++
					first := menuClick(100, "unknown")
					first.ID = 41
					second := first
					second.ID++
					return []approval.Update{first, second}, nil
				}
				start := time.Now()
				approval.New(journal, nil, bot, reviewEditor, reviewChannel).Run(ctx)
				if polls != 1 || bot.handled != 1 || journal.offset != tc.offset || time.Since(start) != tc.elapsed {
					t.Fatalf("polls=%d handled=%d offset=%d elapsed=%v", polls, bot.handled, journal.offset, time.Since(start))
				}
			})
		})
	}
}
