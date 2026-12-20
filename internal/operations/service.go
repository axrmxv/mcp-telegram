package operations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
)

func fingerprint(v any) string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *Service) allowed(r Record) error {
	if _, e := s.Targets.Check(r.Source.ChatID, r.Source.MessageThreadID); e != nil {
		return e
	}
	if r.Destination != nil {
		_, e := s.Targets.Check(r.Destination.ChatID, r.Destination.MessageThreadID)
		return e
	}
	return nil
}
func (s *Service) Status(ctx context.Context, id string) (Status, error) {
	r, e := s.Journal.Operation(ctx, id, false)
	if e != nil {
		return Status{}, e
	}
	if e = s.allowed(r); e != nil {
		return Status{}, e
	}
	return r.Status, nil
}

// Re-read the same visible messages before approving a change. Counters can
// change independently; the account, text, attachments and edit date cannot.
func (s *Service) observe(ctx context.Context, r Record) (string, error) {
	if s.Reader == nil {
		return "", publication.Code("operation_requires_reader")
	}
	var fingerprints []string
	for _, id := range r.Request.IDs {
		m, e := s.Reader.Get(ctx, reader.GetInput{SourceID: r.Source.TargetChatID, MessageID: int(id), Detail: "full"})
		if e != nil || m.ID != int(id) || m.AccountID == "" {
			return "", publication.Code("operation_source_unavailable")
		}
		m.Views = nil
		m.Forwards = nil
		m.Comments = nil
		m.Reactions = nil
		fingerprints = append(fingerprints, fingerprint([]any{m.AccountID, m}))
	}
	return fingerprint(fingerprints), nil
}

func (s *Service) Submit(ctx context.Context, in Request) (Status, error) {
	if e := in.validate(s); e != nil {
		return Status{}, e
	}
	hash := fingerprint(in)
	existing, e := s.Journal.Operation(ctx, in.ID, false)
	if e == nil {
		if existing.Hash != hash {
			return Status{}, publication.Code("operation_conflict")
		}
		return s.Status(ctx, in.ID)
	}
	if !errors.Is(e, missing) {
		return Status{}, e
	}
	receipt, e := s.receipt(ctx, in.PublicationID)
	if e != nil {
		return Status{}, e
	}
	r := Record{Status: Status{ID: in.ID, PublicationID: in.PublicationID, Action: in.Action, Source: receipt.Route}, Hash: hash, Request: in, Token: rand.Text()}
	for _, id := range in.IDs {
		if !slices.Contains(receipt.Messages, id) {
			return Status{}, denied
		}
		r.Results = append(r.Results, Result{ID: id, State: "pending"})
	}
	if in.transfer() {
		target, e := s.Targets.Resolve(in.Target, in.Thread)
		if e != nil {
			return Status{}, e
		}
		r.Destination = &target
	}
	if s.Bot != nil || in.transfer() {
		if r.Snapshot, e = s.observe(ctx, r); e != nil {
			return Status{}, e
		}
	}
	if s.Bot == nil {
		return s.execute(ctx, &r)
	}
	r.State = "sending_review"
	r.Editor = s.Editor
	if e = s.Journal.SaveOperation(ctx, &r); e != nil {
		return Status{}, e
	}
	r.Control, e = s.present(ctx, r)
	if e != nil || r.Control <= 0 {
		r.State = "needs_review"
		r.Error = "operation_review_unknown"
	} else {
		r.State = "pending"
	}
	return r.Status, save(ctx, s.Journal, &r)
}

type previewer interface {
	PreviewOperation(context.Context, Request) error
}

func (s *Service) present(ctx context.Context, r Record) (int64, error) {
	q := r.Request
	if q.transfer() {
		bot, ok := s.Bot.(interface {
			PreviewTransfer(context.Context, publication.Route, int64) error
		})
		if !ok {
			return 0, denied
		}
		if err := bot.PreviewTransfer(ctx, r.Source, q.IDs[0]); err != nil {
			return 0, err
		}
	}
	if q.IsEdit() {
		bot, ok := s.Bot.(previewer)
		if !ok {
			return 0, denied
		}
		if err := bot.PreviewOperation(ctx, q); err != nil {
			return 0, err
		}
	}
	text := fmt.Sprintf("Операция %s · %s\nПубликация %s\n%s (%s), тема %d\nСообщения %v", r.ID, q.Action, r.PublicationID, r.Source.Name, r.Source.ChatID, r.Source.MessageThreadID, q.IDs)
	if r.Destination != nil {
		text += fmt.Sprintf("\nПолучатель %s (%s), тема %d", r.Destination.Name, r.Destination.ChatID, r.Destination.MessageThreadID)
	}
	if q.Action == "react" {
		text += fmt.Sprintf("\nРеакция %q", q.Emoji)
	}
	if q.IsEdit() {
		text += "\nПрименить показанное выше изменение?"
	}
	if q.Action == "delete" {
		text += "\nУдаление необратимо."
	}
	buttons := [][]approval.Button{{{Text: "Подтвердить", Data: "op:yes:" + r.Token}, {Text: "Отклонить", Data: "op:no:" + r.Token}}}
	return s.Bot.Send(ctx, text, buttons, false)
}

func (s *Service) Callback(ctx context.Context, c *approval.Callback) error {
	if c == nil || c.From.ID != s.Editor || c.From.IsBot || c.Message == nil || c.Message.Chat.Type != "private" || c.Message.Chat.ID != s.Editor || c.Message.ID <= 0 {
		return nil
	}
	parts := strings.Split(c.Data, ":")
	if len(parts) != 3 || parts[0] != "op" || (parts[1] != "yes" && parts[1] != "no") {
		return nil
	}
	r, e := s.Journal.Operation(ctx, parts[2], true)
	if e != nil && !errors.Is(e, missing) {
		return e
	}
	if e != nil || r.Editor != s.Editor || r.State != "pending" || r.Control != c.Message.ID {
		return s.Bot.Answer(ctx, c.ID, "Решение недоступно")
	}
	_ = s.Bot.Answer(ctx, c.ID, "Проверяю операцию")
	r.Decision = "rejected"
	r.State = "failed"
	r.Error = "rejected"
	if parts[1] == "yes" {
		r.Decision = "approved"
		r.Error = ""
		if e = r.Request.validate(s); e == nil {
			e = s.allowed(r)
		}
		if e == nil {
			var fingerprint string
			fingerprint, e = s.observe(ctx, r)
			if e == nil && fingerprint != r.Snapshot {
				e = publication.Code("operation_source_changed")
			}
		}
		if e == nil {
			_, e = s.execute(ctx, &r)
		} else {
			r.Error = publication.SafeError(e)
			e = save(ctx, s.Journal, &r)
		}
	} else {
		e = save(ctx, s.Journal, &r)
	}
	if errors.Is(e, publication.Code("operation_changed")) {
		return nil
	}
	if e != nil {
		return e
	}
	return s.Bot.Edit(ctx, r.Control, strings.TrimSpace("Операция "+r.ID+" · "+r.State+" "+r.Error))
}
func save(ctx context.Context, j Journal, r *Record) error {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return j.SaveOperation(bounded, r)
}
func (s *Service) execute(ctx context.Context, r *Record) (Status, error) {
	for i, v := range r.Results {
		if e := ctx.Err(); e != nil {
			if i > 0 {
				r.State = "failed"
				r.Error = "batch_incomplete"
				return r.Status, save(ctx, s.Journal, r)
			}
			return r.Status, e
		}
		r.State = "executing"
		r.Results[i].State = "executing"
		if e := s.Journal.SaveOperation(ctx, r); e != nil {
			return Status{}, e
		}
		res := s.Client.Apply(ctx, r.Request, v.ID, r.Source, r.Destination)
		r.Results[i] = res
		if res.State != "succeeded" {
			r.State = res.State
			r.Error = res.Error
		} else if i == len(r.Results)-1 {
			r.State = "succeeded"
		}
		if e := save(ctx, s.Journal, r); e != nil {
			return Status{}, e
		}
		if r.State != "executing" {
			break
		}
	}
	return r.Status, nil
}

type Stats struct {
	Observed  string            `json:"observed_at"`
	Views     *int              `json:"views"`
	Forwards  *int              `json:"forwards"`
	Comments  *int              `json:"comments"`
	Reactions []reader.Reaction `json:"reactions"`
}

func (s *Service) Stats(ctx context.Context, pid string, id int64) (Stats, error) {
	r, e := s.receipt(ctx, pid)
	if e != nil {
		return Stats{}, e
	}
	if s.Reader == nil || !slices.Contains(r.Messages, id) {
		return Stats{}, denied
	}
	m, e := s.Reader.Get(ctx, reader.GetInput{SourceID: r.Route.TargetChatID, MessageID: int(id), Detail: "full"})
	if e != nil {
		return Stats{}, e
	}
	if int64(m.ID) != id {
		return Stats{}, denied
	}
	return Stats{time.Now().UTC().Format(time.RFC3339), m.Views, m.Forwards, m.Comments, m.Reactions}, nil
}
