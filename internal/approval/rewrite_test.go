package approval_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

type rewriteCall struct {
	input       publication.ArticleInput
	instruction string
}

type fakeRewriter struct {
	mu     sync.Mutex
	calls  []rewriteCall
	result publication.ArticleInput
	err    error
	work   func(context.Context) error
}

func (r *fakeRewriter) Rewrite(ctx context.Context, in publication.ArticleInput, instruction string) (publication.ArticleInput, error) {
	r.mu.Lock()
	r.calls = append(r.calls, rewriteCall{in, instruction})
	result, err, work := r.result, r.err, r.work
	r.mu.Unlock()
	if work != nil {
		if err := work(ctx); err != nil {
			return publication.ArticleInput{}, err
		}
	}
	return result, err
}

func (r *fakeRewriter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *fakeRewriter) assertCall(t *testing.T, index int, in publication.ArticleInput, instruction string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if index >= len(r.calls) || r.calls[index].input != in || r.calls[index].instruction != instruction {
		t.Fatalf("model call %d does not contain the current draft and exact instruction: %+v", index, r.calls)
	}
}

func rewrittenInput() publication.ArticleInput {
	return publication.ArticleInput{
		Title:        "Как редактор управляет MCP-сервером",
		ArticleText:  "Редактор получает готовую статью и отдельный пост.\n\nОн может попросить изменить тон, сохранив факты и ссылки: https://example.com/source.",
		Announcement: "Готовим статью и самостоятельный пост через MCP 🤖\nСначала проверка редактором, затем публикация.",
	}
}

func instructionMessage(id int64, text string, replyID int64) approval.Update {
	u := editorMessage(text, replyID)
	u.ID = id
	u.Message.ID = id
	if replyID == 0 {
		u.Message.Reply = nil
	}
	return u
}

func startRewrite(t *testing.T, f *reviewFixture, d approval.Draft) approval.Edit {
	t.Helper()
	handle(t, f.service, callback(d, "rewrite"))
	edit, err := f.store.GetEdit(t.Context(), reviewEditor)
	if err != nil || edit.Field != "instruction" || edit.Token != d.Token || edit.PublicationID != d.Request.PublicationID || edit.PromptID <= 0 {
		t.Fatalf("instruction session = %+v, %v", edit, err)
	}
	f.bot.mu.Lock()
	defer f.bot.mu.Unlock()
	for _, m := range f.bot.messages {
		if m.id == edit.PromptID && m.forceReply {
			return edit
		}
	}
	t.Fatal("instruction session has no reply prompt")
	return approval.Edit{}
}

func assertSameDraft(t *testing.T, got, want approval.Draft) {
	t.Helper()
	if got != want {
		t.Fatalf("draft changed unexpectedly:\n got %+v\nwant %+v", got, want)
	}
}

func TestRewriteUsesCurrentDraftAndRequiresLatestApproval(t *testing.T) {
	f := fixture(t)
	original := reviewInput()
	r := &fakeRewriter{result: rewrittenInput()}
	f.service.SetRewriter(r)
	first := f.submit(t, original)
	buttonFound := false
	for _, m := range f.bot.messages {
		for _, row := range m.buttons {
			for _, button := range row {
				buttonFound = buttonFound || button.Data == "rewrite:"+first.Token
			}
		}
	}
	if !buttonFound {
		t.Fatal("review preview has no natural-language rewrite button")
	}

	// The editor's previous literal correction must be part of the model context.
	handle(t, f.service, callback(first, "post"))
	edit, err := f.store.GetEdit(t.Context(), reviewEditor)
	if err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, instructionMessage(700, "Уже согласованные факты редактора.", edit.PromptID))
	before := f.draft(t, original.PublicationID)
	edit = startRewrite(t, f, before)
	instruction := "Сделай пост короче, статью понятнее, а заголовок конкретнее.\nСохрани факты и ссылки."
	u := instructionMessage(701, instruction, edit.PromptID)
	handle(t, f.service, u)

	r.assertCall(t, 0, before.Request.ArticleInput, instruction)
	current := f.draft(t, original.PublicationID)
	if current.Request.ArticleInput != r.result || current.Request.PublicationID != original.PublicationID || current.Original != first.Original || current.State != "pending" || current.Revision != before.Revision+1 || current.Token == before.Token || current.MessageID == before.MessageID {
		t.Fatalf("rewritten draft = %+v", current)
	}
	if _, err = f.store.GetEdit(t.Context(), reviewEditor); !errors.Is(err, publication.Code("edit_not_started")) {
		t.Fatal("completed instruction session was retained", err)
	}
	f.public.calls(t, 1, 0)
	for _, old := range []approval.Draft{first, before} {
		handle(t, f.service, callback(old, "approve"))
	}
	f.public.calls(t, 1, 0)

	// Replaying the same Telegram message after the session was cleared must
	// not interpret it as a new automatic instruction for the sole draft.
	handle(t, f.service, u)
	f.restart(t)
	f.service.SetRewriter(r)
	handle(t, f.service, u)
	if r.count() != 1 {
		t.Fatalf("duplicate instruction generated %d times", r.count())
	}
	assertSameDraft(t, f.draft(t, original.PublicationID), current)
	f.submit(t, original)
	assertSameDraft(t, f.draft(t, original.PublicationID), current)

	handle(t, f.service, callback(current, "approve"))
	f.public.calls(t, 1, 1)
	f.public.exact(t, r.result)
	result, err := f.service.PublishArticle(t.Context(), original)
	if err != nil || result.Status != publication.ArticlePublished {
		t.Fatalf("original MCP retry after AI revision = %+v, %v", result, err)
	}
	handle(t, f.service, callback(current, "approve"))
	f.public.calls(t, 1, 1)
}

func TestSinglePendingDraftAcceptsPlainInstruction(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	r := &fakeRewriter{result: rewrittenInput()}
	f.service.SetRewriter(r)
	instruction := "Убери канцелярит из статьи и поста"
	u := instructionMessage(710, instruction, 0)
	handle(t, f.service, u)
	r.assertCall(t, 0, d.Request.ArticleInput, instruction)
	got := f.draft(t, d.Request.PublicationID)
	if got.Request.ArticleInput != r.result || got.State != "pending" || got.Revision != d.Revision+1 || got.Token == d.Token {
		t.Fatalf("automatic instruction draft = %+v", got)
	}
	handle(t, f.service, u)
	if r.count() != 1 {
		t.Fatalf("plain instruction replayed %d times", r.count())
	}
	f.public.calls(t, 1, 0)
}

func TestUnpromptedRewriteDoesNotSelectDraftForNextMessage(t *testing.T) {
	for _, scenario := range []string{"refusal", "invalid instruction", "rate limit"} {
		t.Run(scenario, func(t *testing.T) {
			f := fixture(t)
			first := f.submit(t, reviewInput())
			r := &fakeRewriter{err: publication.Code("ai_refused")}
			f.service.SetRewriter(r)
			instruction := "Сократи пост"
			switch scenario {
			case "invalid instruction":
				instruction = strings.Repeat("а", 4001)
			case "rate limit":
				for id := int64(1); id <= 20; id++ {
					handle(t, f.service, instructionMessage(id, instruction, 0))
				}
			}
			handle(t, f.service, instructionMessage(21, instruction, 0))
			if _, err := f.store.GetEdit(t.Context(), reviewEditor); !errors.Is(err, publication.Code("edit_not_started")) {
				t.Fatal("implicit choice persisted", err)
			}
			f.restart(t)
			r = &fakeRewriter{result: rewrittenInput()}
			f.service.SetRewriter(r)
			other := reviewInput()
			other.PublicationID = "approval:test:02"
			second := f.submit(t, other)
			handle(t, f.service, instructionMessage(22, "Перепиши заголовок", 0))
			if r.count() != 0 || !strings.Contains(f.bot.messages[len(f.bot.messages)-1].text, "/pending") {
				t.Fatal("second instruction did not ask for a draft")
			}
			assertSameDraft(t, f.draft(t, first.Request.PublicationID), first)
			assertSameDraft(t, f.draft(t, second.Request.PublicationID), second)
		})
	}
}

func TestRewriteCancellationDistinguishesShutdownFromProviderTimeout(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "provider timeout", true: "shutdown"}[shutdown], func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := &fakeRewriter{work: func(context.Context) error {
				if shutdown {
					cancel()
				}
				return publication.Code("ai_cancelled")
			}}
			f.service.SetRewriter(r)
			u := instructionMessage(751, "Сократи текст", 0)
			err := f.service.Handle(ctx, u)
			if !errors.Is(err, ctx.Err()) {
				t.Fatalf("handling instruction: %v, want %v", err, ctx.Err())
			}
			f.restart(t)
			f.service.SetRewriter(r)
			wantState, wantSent := "failed", f.bot.sent()
			if shutdown {
				wantState = "interrupted"
				wantSent++
			}
			if state, err := f.store.RewriteState(t.Context(), reviewEditor, u.Message.ID); err != nil || state != wantState {
				t.Fatalf("state = %q, err = %v, want %q", state, err, wantState)
			}
			handle(t, f.service, u)
			if r.count() != 1 || f.bot.sent() != wantSent {
				t.Fatal("unexpected replay or notification count", r.count(), f.bot.sent())
			}
			if _, err := f.store.GetEdit(t.Context(), reviewEditor); !errors.Is(err, publication.Code("edit_not_started")) {
				t.Fatal("automatic selection survived restart", err)
			}
			assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
		})
	}
}

func TestRewriteDoesNotGuessBetweenDraftsOrUnrelatedReplies(t *testing.T) {
	for _, scenario := range []string{"no drafts", "multiple drafts", "unrelated reply"} {
		t.Run(scenario, func(t *testing.T) {
			f := fixture(t)
			r := &fakeRewriter{result: rewrittenInput()}
			f.service.SetRewriter(r)
			var drafts []approval.Draft
			if scenario != "no drafts" {
				drafts = append(drafts, f.submit(t, reviewInput()))
			}
			if scenario == "multiple drafts" {
				other := reviewInput()
				other.PublicationID = "approval:test:02"
				other.Title = "Другой черновик"
				drafts = append(drafts, f.submit(t, other))
			}
			var replyID int64
			if scenario == "unrelated reply" {
				replyID = 98765
			}
			beforeMessages := f.bot.sent()
			handle(t, f.service, instructionMessage(720, "Сократи пост", replyID))
			if r.count() != 0 {
				t.Fatal("model ran without an unambiguous selected draft")
			}
			if f.bot.sent() <= beforeMessages {
				t.Fatal("editor received no guidance for selecting a draft")
			}
			for _, d := range drafts {
				assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
			}
			f.public.calls(t, len(drafts), 0)
		})
	}
}

func TestUnauthorizedInstructionsNeverCallRewriter(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*approval.Message)
	}{
		{"foreign user", func(m *approval.Message) { m.From.ID++ }},
		{"foreign chat", func(m *approval.Message) { m.Chat.ID++ }},
		{"group chat", func(m *approval.Message) { m.Chat.Type = "group" }},
		{"bot sender", func(m *approval.Message) { m.From.IsBot = true }},
		{"wrong reply", func(m *approval.Message) { m.Reply.ID++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			r := &fakeRewriter{result: rewrittenInput()}
			f.service.SetRewriter(r)
			edit := startRewrite(t, f, d)
			u := instructionMessage(730, "Перепиши статью", edit.PromptID)
			tc.alter(u.Message)
			handle(t, f.service, u)
			if r.count() != 0 {
				t.Fatal("unauthorized or unrelated instruction invoked the model")
			}
			assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
			f.public.calls(t, 1, 0)
		})
	}
}

func TestRewriteFailureKeepsDraftAndRequiresNewMessageToRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result publication.ArticleInput
		err    error
	}{
		{"provider failure", rewrittenInput(), errors.New("model unavailable")},
		{"refusal", publication.ArticleInput{}, publication.Code("ai_refused")},
		{"invalid output", publication.ArticleInput{Title: "Заголовок", Announcement: "Пост"}, nil},
		{"unchanged output", reviewInput().ArticleInput, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			r := &fakeRewriter{result: tc.result, err: tc.err}
			f.service.SetRewriter(r)
			edit := startRewrite(t, f, d)
			u := instructionMessage(740, "Перепиши проще", edit.PromptID)
			handle(t, f.service, u)
			assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
			stillEditing, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil || stillEditing != edit {
				t.Fatalf("failed rewrite discarded the edit session: %+v, %v", stillEditing, err)
			}
			handle(t, f.service, u)
			f.restart(t)
			f.service.SetRewriter(r)
			handle(t, f.service, u)
			if r.count() != 1 {
				t.Fatalf("failed message caused %d model calls", r.count())
			}
			assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
			r.result, r.err = rewrittenInput(), nil
			handle(t, f.service, instructionMessage(741, "Повтори: перепиши проще", edit.PromptID))
			if r.count() != 2 {
				t.Fatalf("new explicit message did not retry: %d calls", r.count())
			}
			got := f.draft(t, d.Request.PublicationID)
			if got.Request.ArticleInput != r.result || got.Revision != d.Revision+1 {
				t.Fatalf("new instruction did not update the draft: %+v", got)
			}
			f.public.calls(t, 1, 0)
		})
	}
}

func TestLiteralReplacementRemainsExactWithRewriterEnabled(t *testing.T) {
	for _, field := range []string{"post", "article", "title"} {
		t.Run(field, func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			r := &fakeRewriter{result: rewrittenInput()}
			f.service.SetRewriter(r)
			handle(t, f.service, callback(d, field))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil {
				t.Fatal(err)
			}
			text := "  Точный новый текст с пробелами  "
			handle(t, f.service, instructionMessage(780, text, edit.PromptID))
			want := d.Request.ArticleInput
			switch field {
			case "post":
				want.Announcement = text
			case "article":
				want.ArticleText = text
			case "title":
				want.Title = text
			}
			if got := f.draft(t, d.Request.PublicationID); got.Request.ArticleInput != want {
				t.Fatalf("literal replacement was altered: %+v", got.Request.ArticleInput)
			}
			if r.count() != 0 {
				t.Fatal("literal replacement invoked the model")
			}
			f.public.calls(t, 1, 0)
		})
	}
}

func TestRewrittenPreviewFailureDoesNotRegenerateOrPublish(t *testing.T) {
	f := fixture(t)
	original := reviewInput()
	d := f.submit(t, original)
	r := &fakeRewriter{result: rewrittenInput()}
	f.service.SetRewriter(r)
	edit := startRewrite(t, f, d)
	// Arm the failure only after the model was invoked, so it affects the new
	// preview rather than the initial "working" notification.
	r.work = func(context.Context) error {
		f.bot.mu.Lock()
		f.bot.failAt = f.bot.attempts + 1
		f.bot.mu.Unlock()
		return nil
	}
	u := instructionMessage(790, "Сократи статью", edit.PromptID)
	handle(t, f.service, u)
	got := f.draft(t, d.Request.PublicationID)
	if got.Request.ArticleInput != r.result || got.Revision != d.Revision+1 || got.Token == d.Token || got.State != "delivery_unknown" {
		t.Fatalf("uncertain revised preview = %+v", got)
	}
	handle(t, f.service, u)
	f.restart(t)
	f.service.SetRewriter(r)
	handle(t, f.service, u)
	if r.count() != 1 {
		t.Fatalf("uncertain preview caused %d model calls", r.count())
	}
	result, err := f.service.PublishArticle(t.Context(), original)
	if err != nil || result.Status != publication.ArticleNeedsReview {
		t.Fatalf("retry after uncertain preview = %+v, %v", result, err)
	}
	assertSameDraft(t, f.draft(t, original.PublicationID), got)
	f.public.calls(t, 1, 0)
	handle(t, f.service, callback(got, "show"))
	latest := f.draft(t, original.PublicationID)
	if latest.State != "pending" || latest.Token != got.Token || latest.Request != got.Request || latest.MessageID <= 0 {
		t.Fatalf("explicit preview reopening = %+v", latest)
	}
	f.public.calls(t, 1, 0)
}

func TestInstructionCannotBecomeReplacementWhenRewriterMissing(t *testing.T) {
	for _, action := range []string{"plain instruction", "rewrite button"} {
		t.Run(action, func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			var promptID int64
			if action == "rewrite button" {
				handle(t, f.service, callback(d, "rewrite"))
				edit, err := f.store.GetEdit(t.Context(), reviewEditor)
				if err == nil {
					promptID = edit.PromptID
				} else if !errors.Is(err, publication.Code("edit_not_started")) {
					t.Fatal(err)
				}
			}
			handle(t, f.service, instructionMessage(750, "Добавь пример и сократи пост", promptID))
			assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
			f.public.calls(t, 1, 0)
		})
	}
}

func TestConcurrentDuplicateInstructionGeneratesOnce(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	started, release := make(chan struct{}), make(chan struct{})
	var signal sync.Once
	r := &fakeRewriter{result: rewrittenInput(), work: func(ctx context.Context) error {
		signal.Do(func() { close(started) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	f.service.SetRewriter(r)
	edit := startRewrite(t, f, d)
	u := instructionMessage(760, "Измени тон статьи", edit.PromptID)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	results := make(chan error, 2)
	go func() { results <- f.service.Handle(ctx, u) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first model generation did not begin")
	}
	go func() { results <- f.service.Handle(ctx, u) }()
	// The duplicate may be handled while the first generation is in flight.
	select {
	case err := <-results:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("duplicate instruction waited for or repeated model generation")
	}
	close(release)
	select {
	case err := <-results:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("model generation did not complete")
	}
	if r.count() != 1 {
		t.Fatalf("concurrent duplicate caused %d model calls", r.count())
	}
	got := f.draft(t, d.Request.PublicationID)
	if got.Request.ArticleInput != r.result || got.Revision != d.Revision+1 {
		t.Fatalf("concurrent instruction draft = %+v", got)
	}
	f.public.calls(t, 1, 0)
}

func TestInterruptedRewriteIsNotRegeneratedAfterRestart(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	r := &fakeRewriter{result: rewrittenInput()}
	f.service.SetRewriter(r)
	edit := startRewrite(t, f, d)
	u := instructionMessage(770, "Сделай короче", edit.PromptID)
	claimed, err := f.store.BeginRewrite(t.Context(), reviewEditor, edit, u.Message.ID)
	if err != nil || !claimed {
		t.Fatalf("reserve in-flight rewrite = %v, %v", claimed, err)
	}
	// A crash between the durable claim and a complete model response leaves
	// no safe result to apply, and recovery must not generate a second answer.
	f.restart(t)
	f.service.SetRewriter(r)
	handle(t, f.service, u)
	if r.count() != 0 {
		t.Fatal("recovery automatically repeated an interrupted model request")
	}
	assertSameDraft(t, f.draft(t, d.Request.PublicationID), d)
	handle(t, f.service, instructionMessage(771, "Повторяю: сделай короче", edit.PromptID))
	if r.count() != 1 {
		t.Fatalf("new explicit instruction after recovery = %d model calls", r.count())
	}
	got := f.draft(t, d.Request.PublicationID)
	if got.Request.ArticleInput != r.result || got.Revision != d.Revision+1 {
		t.Fatalf("recovered draft = %+v", got)
	}
	f.public.calls(t, 1, 0)
}
