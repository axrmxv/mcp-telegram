package publication

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	maxAttempts    = 3
	partInterval   = 1100 * time.Millisecond
	journalTimeout = 5 * time.Second
)

// Journal is the durable contract required by the publisher. Implementations
// must atomically claim IDs and validate part transitions before committing.
type Journal interface {
	Create(context.Context, Digest, []string, int) (bool, error)
	Status(context.Context, string) (Snapshot, error)
	Pending(context.Context, string) ([]PendingPart, error)
	SetPart(context.Context, string, int, PartState, *int64, *string) error
	Stop(context.Context, string) error
	PrepareResume(context.Context, string) error
}

type Sender interface {
	Send(context.Context, string) (int64, error)
}

// Publisher owns accepted deliveries independently of individual MCP requests.
// Call Close before closing its journal or HTTP client.
type Publisher struct {
	targets  *Targets
	journal  Journal
	sender   Sender
	limit    int
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	closed   bool
	workers  sync.WaitGroup
	serial   chan struct{}
	nextPart time.Time // protected by serial, including between digests
	wait     func(context.Context, time.Duration) error
}

func NewPublisher(journal Journal, sender Sender, limit int) *Publisher {
	ctx, cancel := context.WithCancel(context.Background())
	return &Publisher{
		journal: journal, sender: sender, limit: limit,
		ctx: ctx, cancel: cancel, serial: make(chan struct{}, 1), wait: sleep,
	}
}

func (p *Publisher) SetTargets(t *Targets) { p.targets = t }

func (p *Publisher) Close() {
	p.mu.Lock()
	p.closed = true
	p.cancel()
	p.mu.Unlock()
	p.workers.Wait()
}

func (p *Publisher) Status(ctx context.Context, id string) (Snapshot, error) {
	if !ValidID(id) {
		return Snapshot{}, Code("invalid_publication_id")
	}
	return p.journal.Status(ctx, id)
}

func (p *Publisher) Publish(ctx context.Context, d Digest) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if p.targets == nil && (d.TargetChatID != "" || d.MessageThreadID != 0) {
		return Snapshot{}, Code("target_not_allowed")
	}
	if err := d.Validate(); err != nil {
		return Snapshot{}, err
	}
	parts, err := Split(d.Text)
	if err != nil {
		return Snapshot{}, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Snapshot{}, Code("service_stopping")
	}
	// A client disconnect must not cancel a successfully committed claim.
	created, err := p.journal.Create(p.ctx, d, parts, p.limit)
	if err != nil {
		p.mu.Unlock()
		return Snapshot{}, err
	}
	var done <-chan struct{}
	if created {
		done = p.start(d.PublicationID)
	}
	p.mu.Unlock()
	return p.await(ctx, d.PublicationID, done)
}

func (p *Publisher) Resume(ctx context.Context, id string) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Snapshot{}, Code("service_stopping")
	}
	if err := p.journal.PrepareResume(p.ctx, id); err != nil {
		p.mu.Unlock()
		return Snapshot{}, err
	}
	done := p.start(id)
	p.mu.Unlock()
	return p.await(ctx, id, done)
}

func (p *Publisher) await(ctx context.Context, id string, done <-chan struct{}) (Snapshot, error) {
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		}
	}
	return p.Status(ctx, id)
}

// start requires mu, preventing Add from racing Close's Wait.
func (p *Publisher) start(id string) <-chan struct{} {
	done := make(chan struct{})
	p.workers.Go(func() {
		defer close(done)
		p.deliver(id)
	})
	return done
}

func (p *Publisher) deliver(id string) {
	defer func() {
		// Shutdown cancels network I/O, but this final durable write must still run.
		ctx, cancel := context.WithTimeout(context.Background(), journalTimeout)
		defer cancel()
		if err := p.journal.Stop(ctx, id); err != nil {
			slog.Error("journal_stop_failed")
		}
	}()
	select {
	case p.serial <- struct{}{}:
		defer func() { <-p.serial }()
	case <-p.ctx.Done():
		return
	}
	ctx := p.ctx
	if p.targets != nil {
		status, err := p.journal.Status(ctx, id)
		if err != nil {
			return
		}
		route, err := p.targets.Check(status.ChatID, status.MessageThreadID)
		if err != nil {
			return
		}
		ctx = WithRoute(ctx, route)
	}
	parts, err := p.journal.Pending(p.ctx, id)
	if err != nil {
		return
	}
	for _, part := range parts {
		if delay := time.Until(p.nextPart); delay > 0 {
			if err := p.wait(p.ctx, delay); err != nil {
				return
			}
		}
		if err := p.sendPart(ctx, id, part); err != nil {
			return
		}
		p.nextPart = time.Now().Add(partInterval)
	}
}

// Shutdown cancels delivery, but a response already received still belongs in
// the journal. Keep the write bounded and release its timer before any retry.
func (p *Publisher) finishPart(id string, number int, state PartState, messageID *int64, code *string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), journalTimeout)
	defer cancel()
	return p.journal.SetPart(ctx, id, number, state, messageID, code)
}

func (p *Publisher) sendPart(ctx context.Context, id string, part PendingPart) error {
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := p.journal.SetPart(p.ctx, id, part.Number, PartSending, nil, nil); err != nil {
			return err
		}
		messageID, err := p.sender.Send(ctx, part.Text)
		if err == nil {
			return p.finishPart(id, part.Number, PartSent, &messageID, nil)
		}
		failure := classifyFailure(err)
		if err := p.finishPart(id, part.Number, failure.Outcome, nil, &failure.Code); err != nil {
			return err
		}
		if failure.Outcome != PartFailed || failure.RetryAfter == nil || *failure.RetryAfter < 0 || *failure.RetryAfter > 10*time.Second || attempt == maxAttempts-1 {
			return failure
		}
		delay := max(*failure.RetryAfter, time.Second*time.Duration(1<<attempt))
		if err := p.wait(p.ctx, delay); err != nil {
			return err
		}
	}
	return Code("attempts_exhausted")
}

func classifyFailure(err error) *SendFailure {
	var known *SendFailure
	if errors.As(err, &known) && known != nil {
		copy := *known
		if copy.Outcome != PartFailed {
			copy.Outcome = PartUnknown
		}
		return &copy
	}
	return &SendFailure{Outcome: PartUnknown, Code: "transport_outcome_unknown"}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
