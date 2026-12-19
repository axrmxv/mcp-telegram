package approval_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

const reviewEditor int64 = 73123456
const reviewChannel = "-100123456"
const reviewPageURL = "https://telegra.ph/Reviewed-11-29"

type privateMessage struct {
	id         int64
	text       string
	buttons    [][]approval.Button
	forceReply bool
}
type privateBot struct {
	mu       sync.Mutex
	messages []privateMessage
	edits    map[int64]string
	answers  []string
	failAt   int
	attempts int
	fileText string
	poll     func(context.Context, int64) ([]approval.Update, error)
	images   []string
}

func (b *privateBot) SendPost(ctx context.Context, text, pageURL, image string) (string, error) {
	if pageURL != reviewPageURL {
		return "", errors.New("unexpected review link")
	}
	_, err := b.Send(ctx, text, nil, false)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.images = append(b.images, image)
	if image != "" {
		return "reviewed-photo-file", nil
	}
	return "", nil
}

func (b *privateBot) Send(_ context.Context, text string, buttons [][]approval.Button, reply bool) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.attempts++
	if b.failAt == b.attempts {
		return 0, errors.New("uncertain private send")
	}
	id := int64(100 + b.attempts)
	b.messages = append(b.messages, privateMessage{id, text, buttons, reply})
	return id, nil
}
func (b *privateBot) Edit(_ context.Context, id int64, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.edits == nil {
		b.edits = map[int64]string{}
	}
	b.edits[id] = text
	return nil
}
func (b *privateBot) EditMenu(_ context.Context, id int64, text string, buttons [][]approval.Button) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.edits == nil {
		b.edits = map[int64]string{}
	}
	b.edits[id] = text
	for i := range b.messages {
		if b.messages[i].id == id {
			b.messages[i].text, b.messages[i].buttons = text, buttons
		}
	}
	return nil
}
func (b *privateBot) Answer(_ context.Context, _ string, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers = append(b.answers, text)
	return nil
}
func (b *privateBot) Poll(ctx context.Context, offset int64) ([]approval.Update, error) {
	if b.poll != nil {
		return b.poll(ctx, offset)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (b *privateBot) SetMenu(context.Context) error { return nil }
func (b *privateBot) ReadTextFile(context.Context, approval.Document) (string, error) {
	return b.fileText, nil
}
func (b *privateBot) sent() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.messages) }

type publicDelivery struct {
	mu                   sync.Mutex
	pages, posts         int
	title, content, post string
	pageError            error
	postError            error
	pageEdits            int
	image                string
}

func (p *publicDelivery) EditPage(_ context.Context, path, title string, content []byte) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pageEdits++
	p.title, p.content = title, string(content)
	if p.pageError != nil {
		return "", "", p.pageError
	}
	return path, reviewPageURL, nil
}

func (p *publicDelivery) CreatePage(_ context.Context, title string, content []byte) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pages++
	p.title = title
	p.content = string(content)
	if p.pageError != nil {
		return "", "", p.pageError
	}
	return "Reviewed-11-29", reviewPageURL, nil
}
func (p *publicDelivery) SendAnnouncement(_ context.Context, text, url, image string) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.posts++
	p.post = text
	p.image = image
	if p.postError != nil {
		return 0, p.postError
	}
	if url != reviewPageURL {
		return 0, errors.New("unexpected page URL")
	}
	return 901, nil
}
func (p *publicDelivery) calls(t *testing.T, pages, posts int) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pages != pages || p.posts != posts {
		t.Fatalf("public calls = %d/%d, want %d/%d", p.pages, p.posts, pages, posts)
	}
}
func (p *publicDelivery) exact(t *testing.T, in publication.ArticleInput) {
	t.Helper()
	preview, err := publication.PreviewArticle(in)
	if err != nil {
		t.Fatal(err)
	}
	content, err := preview.TelegraphContent()
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.title != in.Title || p.content != string(content) || p.post != preview.Announcement {
		t.Fatal("published content differs from the editor-approved revision")
	}
}

type reviewFixture struct {
	db      string
	store   *sqlitejournal.Store
	service *approval.Service
	bot     *privateBot
	public  *publicDelivery
}

func fixture(t *testing.T) *reviewFixture {
	t.Helper()
	f := &reviewFixture{db: filepath.Join(t.TempDir(), "review.sqlite3"), bot: &privateBot{}, public: &publicDelivery{}}
	f.open(t)
	t.Cleanup(func() {
		if f.store != nil {
			_ = f.store.Close()
		}
	})
	return f
}
func (f *reviewFixture) open(t *testing.T) {
	t.Helper()
	var err error
	f.store, err = sqlitejournal.Open(t.Context(), f.db, reviewChannel)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.service = approval.New(f.store, publication.NewArticlePublisher(f.store, f.public, f.public, reviewChannel, 100), f.bot, reviewEditor, reviewChannel)
}
func (f *reviewFixture) restart(t *testing.T) {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.store = nil
	f.open(t)
}
func reviewInput() publication.ArticleRequest {
	return publication.ArticleRequest{PublicationID: "approval:test:01", ArticleInput: publication.ArticleInput{Title: "Статья редактора", ArticleText: "Первый абзац.\n\nВторой абзац.", Announcement: "Самостоятельный пост 🤖"}}
}
func (f *reviewFixture) draft(t *testing.T, id string) approval.Draft {
	t.Helper()
	d, err := f.store.Review(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func (f *reviewFixture) submit(t *testing.T, in publication.ArticleRequest) approval.Draft {
	t.Helper()
	result, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || result.Status != "awaiting_approval" || result.Stage != "review" {
		t.Fatalf("submit = %+v, %v", result, err)
	}
	if result.ArticleURL != reviewPageURL {
		t.Fatal("review is missing its public article link", result)
	}
	return f.draft(t, in.PublicationID)
}
func callback(d approval.Draft, action string) approval.Update {
	return approval.Update{ID: 1, Callback: &approval.Callback{ID: "callback-1", From: approval.User{ID: reviewEditor}, Message: &approval.Message{ID: d.MessageID, Chat: approval.Chat{ID: reviewEditor, Type: "private"}}, Data: action + ":" + d.Token}}
}
func editorMessage(text string, replyID int64) approval.Update {
	return approval.Update{ID: 2, Message: &approval.Message{ID: 600, From: approval.User{ID: reviewEditor}, Chat: approval.Chat{ID: reviewEditor, Type: "private"}, Text: text, Reply: &approval.Message{ID: replyID}}}
}
func handle(t *testing.T, s *approval.Service, u approval.Update) {
	t.Helper()
	if err := s.Handle(t.Context(), u); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyAssignedEditorCanApproveCurrentReview(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	if d.State != "pending" || d.MessageID <= 0 || d.Revision != 1 {
		t.Fatalf("draft = %+v", d)
	}
	if page, err := f.store.ArticleStatus(t.Context(), in.PublicationID); err != nil || page.Stage != publication.AnnouncementStage || page.Status != publication.ArticlePending {
		t.Fatal("submission did not persist its Telegraph page", page, err)
	}
	for _, tc := range []struct {
		name  string
		alter func(*approval.Callback)
	}{
		{"other user", func(c *approval.Callback) { c.From.ID++ }},
		{"other chat", func(c *approval.Callback) { c.Message.Chat.ID++ }},
		{"group chat", func(c *approval.Callback) { c.Message.Chat.Type = "group" }},
		{"bot actor", func(c *approval.Callback) { c.From.IsBot = true }},
		{"missing message", func(c *approval.Callback) { c.Message = nil }},
		{"other message", func(c *approval.Callback) { c.Message.ID++ }},
		{"wrong token", func(c *approval.Callback) { c.Data = "approve:" + strings.Repeat("a", 32) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := callback(d, "approve")
			tc.alter(u.Callback)
			handle(t, f.service, u)
			f.public.calls(t, 1, 0)
			if got := f.draft(t, in.PublicationID); got.State != "pending" {
				t.Fatal("unauthorized callback changed review state")
			}
		})
	}
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1, 1)
	f.public.exact(t, in.ArticleInput)
	for _, action := range []string{"approve", "approve", "reject"} {
		handle(t, f.service, callback(d, action))
	}
	result, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || result.Status != publication.ArticlePublished || result.MessageID != 901 || result.ArticleURL != reviewPageURL {
		t.Fatalf("repeat = %+v, %v", result, err)
	}
	f.public.calls(t, 1, 1)
	changed := in
	changed.Announcement += " changed"
	if _, err = f.service.PublishArticle(t.Context(), changed); !errors.Is(err, publication.Code("publication_conflict")) {
		t.Fatal("changed MCP retry was accepted", err)
	}
}

func TestEditorChangesRequireNewApprovalAndPreserveExactContent(t *testing.T) {
	for _, field := range []string{"post", "article", "title", "article-file"} {
		t.Run(field, func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			old := f.submit(t, in)
			action := strings.TrimSuffix(field, "-file")
			handle(t, f.service, callback(old, action))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil || edit.Field != action {
				t.Fatal("missing edit session", edit, err)
			}
			text := "Исправленный текст 🤖 https://example.com/source\r\nВторая строка."
			if field == "title" {
				text = "Утверждённый заголовок 🤖"
			}
			wrong := editorMessage(text, edit.PromptID+1)
			handle(t, f.service, wrong)
			foreign := editorMessage(text, edit.PromptID)
			foreign.Message.From.ID++
			handle(t, f.service, foreign)
			if got := f.draft(t, in.PublicationID); got.Token != old.Token || got.Request != in {
				t.Fatal("unrelated reply altered draft")
			}
			reply := editorMessage(text, edit.PromptID)
			if field == "article-file" {
				f.bot.fileText = text
				reply.Message.Text = ""
				reply.Message.Document = &approval.Document{FileID: "local-test-file", Name: "article.txt", Size: int64(len(text))}
			}
			handle(t, f.service, reply)
			updated := f.draft(t, in.PublicationID)
			if updated.Token == old.Token || updated.Revision != 2 || updated.MessageID == old.MessageID || updated.State != "pending" {
				t.Fatal("edit did not establish a new review revision")
			}
			expected := in
			switch action {
			case "post":
				expected.Announcement = text
			case "article":
				expected.ArticleText = text
			case "title":
				expected.Title = text
			}
			if updated.Request != expected {
				t.Fatalf("edit changed unexpected fields: %+v", updated.Request)
			}
			if _, err = f.store.GetEdit(t.Context(), reviewEditor); !errors.Is(err, publication.Code("edit_not_started")) {
				t.Fatal("edit session was not cleared", err)
			}
			handle(t, f.service, callback(old, "approve"))
			f.public.calls(t, 1, 0)
			before := f.bot.sent()
			f.submit(t, in)
			if got := f.draft(t, in.PublicationID); got.Request != expected || got.Token != updated.Token || f.bot.sent() != before {
				t.Fatal("original MCP retry overwrote the editor revision or resent it")
			}
			handle(t, f.service, callback(updated, "approve"))
			f.public.calls(t, 1, 1)
			f.public.exact(t, expected.ArticleInput)
			if result, err := f.service.PublishArticle(t.Context(), in); err != nil || result.Status != publication.ArticlePublished {
				t.Fatal("original MCP retry after editor approval did not preserve approved content", result, err)
			}
			f.public.calls(t, 1, 1)
		})
	}
}

func TestRejectAndCancelCannotPublish(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	handle(t, f.service, callback(d, "post"))
	edit, err := f.store.GetEdit(t.Context(), reviewEditor)
	if err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, editorMessage("/cancel", 0))
	handle(t, f.service, editorMessage("This stale reply must not edit", edit.PromptID))
	if got := f.draft(t, in.PublicationID); got.Request != in || got.Revision != 1 {
		t.Fatal("cancelled edit was applied")
	}
	handle(t, f.service, callback(d, "reject"))
	handle(t, f.service, callback(d, "approve"))
	result, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || result.Status != "rejected" {
		t.Fatalf("rejected retry = %+v, %v", result, err)
	}
	f.public.calls(t, 1, 0)
}

func TestUncertainPrivateDeliveryRequiresExplicitReopen(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	f.bot.failAt = 2
	status, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || status.Status != publication.ArticleNeedsReview || status.Error != "review_delivery_unknown" {
		t.Fatalf("uncertain review = %+v, %v", status, err)
	}
	d := f.draft(t, in.PublicationID)
	if d.MessageID != 0 || d.State != "delivery_unknown" {
		t.Fatal("uncertain control message became actionable")
	}
	before := f.bot.sent()
	f.restart(t)
	if _, err = f.service.PublishArticle(t.Context(), in); err != nil || f.bot.sent() != before {
		t.Fatal("uncertain delivery automatically resent", err)
	}
	f.public.calls(t, 1, 0)
	f.bot.failAt = 0
	u := callback(d, "show")
	u.Callback.Message.ID = 999
	handle(t, f.service, u)
	d = f.draft(t, in.PublicationID)
	if d.State != "pending" || d.MessageID <= 0 {
		t.Fatal("explicit reopen did not deliver actionable review")
	}
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1, 1)
}

func TestPendingEditSurvivesRestart(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	handle(t, f.service, callback(d, "post"))
	edit, err := f.store.GetEdit(t.Context(), reviewEditor)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.SaveReviewOffset(t.Context(), 777); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	if offset, err := f.store.ReviewOffset(t.Context()); err != nil || offset != 777 {
		t.Fatal("update offset lost", offset, err)
	}
	if got := f.draft(t, in.PublicationID); got.Token != d.Token || got.State != "pending" {
		t.Fatal("pending approval changed on restart")
	}
	handle(t, f.service, editorMessage("Правка после перезапуска", edit.PromptID))
	updated := f.draft(t, in.PublicationID)
	if updated.Request.Announcement != "Правка после перезапуска" || updated.Revision != 2 {
		t.Fatal("saved edit session was not resumed")
	}
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1, 0)
	handle(t, f.service, callback(updated, "approve"))
	f.public.calls(t, 1, 1)
}

func TestApprovedBeforeCrashPublishesExactlyOnceAfterRestart(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	if _, changed, err := f.store.DecideReview(t.Context(), d.Token, reviewEditor, d.MessageID, true); err != nil || !changed {
		t.Fatal(changed, err)
	}
	f.public.calls(t, 1, 0)
	f.restart(t)
	run := func() {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.bot.poll = func(context.Context, int64) ([]approval.Update, error) { cancel(); return nil, nil }
		f.service.Run(ctx)
	}
	run()
	f.public.calls(t, 1, 1)
	result, err := f.service.ArticleStatus(t.Context(), in.PublicationID)
	if err != nil || result.Status != publication.ArticlePublished {
		t.Fatal(result, err)
	}
	if !f.draft(t, in.PublicationID).Finished {
		t.Fatal("recovered decision was not marked finished")
	}
	f.restart(t)
	run()
	handle(t, f.service, callback(d, "approve"))
	if _, err = f.service.PublishArticle(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	f.public.calls(t, 1, 1)
}

func TestPublishedRetryDoesNotEditPrivateConfirmation(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	handle(t, f.service, callback(d, "approve"))
	delete(f.bot.edits, d.MessageID)
	// Published receipts remain readable even when the adapter is unavailable.
	f.service = approval.New(f.store, publication.NewArticlePublisher(f.store, nil, nil, reviewChannel, 100), f.bot, reviewEditor, reviewChannel)
	got, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || got.Status != publication.ArticlePublished || got.MessageID != 901 {
		t.Fatal(got, err)
	}
	if _, edited := f.bot.edits[d.MessageID]; edited {
		t.Fatal("retry edited the private confirmation")
	}
	f.public.calls(t, 1, 1)
}

type cancelPublisher struct {
	approval.Publisher
	cancel    context.CancelFunc
	afterSend bool
}

func (p cancelPublisher) PublishArticle(ctx context.Context, in publication.ArticleRequest) (publication.ArticleStatus, error) {
	if p.afterSend {
		if _, err := p.Publisher.PublishArticle(ctx, in); err != nil {
			return publication.ArticleStatus{}, err
		}
	}
	p.cancel()
	return publication.ArticleStatus{}, ctx.Err()
}

func TestCanceledPublicationKeepsDecisionAndReceiptForRecovery(t *testing.T) {
	for _, afterSend := range []bool{false, true} {
		t.Run(map[bool]string{false: "before send", true: "after receipt"}[afterSend], func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			d := f.submit(t, in)
			if _, changed, err := f.store.DecideReview(t.Context(), d.Token, reviewEditor, d.MessageID, true); err != nil || !changed {
				t.Fatal(changed, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := cancelPublisher{publication.NewArticlePublisher(f.store, f.public, f.public, reviewChannel, 100), cancel, afterSend}
			s := approval.New(f.store, p, f.bot, reviewEditor, reviewChannel)
			if _, err := s.PublishArticle(ctx, in); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if _, edited := f.bot.edits[d.MessageID]; edited || f.draft(t, in.PublicationID).Finished {
				t.Fatal("cancellation was reported as a final failure")
			}
			f.restart(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			f.bot.poll = func(context.Context, int64) ([]approval.Update, error) { stop(); return nil, nil }
			f.service.Run(ctx)
			if !f.draft(t, in.PublicationID).Finished || !strings.Contains(f.bot.edits[d.MessageID], "published") {
				t.Fatal("recovery did not confirm delivery")
			}
			f.public.calls(t, 1, 1)
		})
	}
}

func TestUnknownAndUnavailableButtonsHaveAccurateAnswers(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	handle(t, f.service, callback(d, "reject"))
	for _, data := range []string{"unknown", "unknown:" + d.Token, "show:" + d.Token} {
		before := len(f.bot.answers)
		u := callback(d, "show")
		u.Callback.Data = data
		handle(t, f.service, u)
		if len(f.bot.answers) != before+1 || strings.Contains(f.bot.answers[before], "Открываю") {
			t.Fatal("missing or misleading answer", f.bot.answers)
		}
	}
	f.public.calls(t, 1, 0)
}

func TestUnknownPublicOutcomeIsNeverAutomaticallyRepeated(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	f.public.postError = &publication.SendFailure{Outcome: publication.PartUnknown, Code: "transport_outcome_unknown"}
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1, 1)
	f.restart(t)
	status, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || status.Status != publication.ArticleNeedsReview {
		t.Fatal(status, err)
	}
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1, 1)
}

func TestConcurrentMCPSubmissionsSendOneReview(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	const calls = 12
	var wg sync.WaitGroup
	failures := make(chan error, calls)
	for range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.service.PublishArticle(t.Context(), in)
			if err != nil {
				failures <- err
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	if got := f.bot.sent(); got != 2 {
		t.Fatalf("sent %d private messages for one review; want two", got)
	}
	if d := f.draft(t, in.PublicationID); d.State != "pending" {
		t.Fatal(fmt.Sprintf("unexpected final state %s", d.State))
	}
	f.public.calls(t, 1, 0)
}

func TestRawArticlePublisherCannotBypassPendingOrRejectedReview(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected=%t", reject), func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			d := f.submit(t, in)
			if reject {
				handle(t, f.service, callback(d, "reject"))
			}
			raw := publication.NewArticlePublisher(f.store, f.public, f.public, reviewChannel, 100)
			if _, err := raw.PublishArticle(t.Context(), in); err == nil {
				t.Fatal("direct publisher bypassed the editor decision")
			}
			f.public.calls(t, 1, 0)
			if page, err := f.store.ArticleStatus(t.Context(), in.PublicationID); err != nil || page.MessageID != 0 || page.Status != publication.ArticlePending {
				t.Fatal("blocked request changed the prepared page", page, err)
			}
		})
	}
}

func TestInvalidEditKeepsSessionForCorrectedReply(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	handle(t, f.service, callback(d, "article"))
	edit, err := f.store.GetEdit(t.Context(), reviewEditor)
	if err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, editorMessage(" \r\n ", edit.PromptID))
	if current, err := f.store.GetEdit(t.Context(), reviewEditor); err != nil || current != edit {
		t.Fatal("invalid text consumed the edit session", current, err)
	}
	if current := f.draft(t, in.PublicationID); current.Request != in || current.Token != d.Token {
		t.Fatal("invalid text altered the draft")
	}
	handle(t, f.service, editorMessage("Теперь корректный текст.", edit.PromptID))
	if current := f.draft(t, in.PublicationID); current.Request.ArticleText != "Теперь корректный текст." || current.Revision != 2 {
		t.Fatal("corrected reply was not accepted")
	}
	f.public.calls(t, 1, 0)
}

func TestLegacyPublishedReceiptDoesNotSendAnotherReview(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	raw := publication.NewArticlePublisher(f.store, f.public, f.public, reviewChannel, 100)
	original, err := raw.PublishArticle(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || repeated != original {
		t.Fatal("legacy receipt changed", repeated, err)
	}
	if f.bot.sent() != 0 {
		t.Fatal("already published legacy request was sent for review")
	}
	f.public.calls(t, 1, 1)
	changed := in
	changed.Title += " changed"
	if _, err = f.service.PublishArticle(t.Context(), changed); !errors.Is(err, publication.Code("publication_conflict")) {
		t.Fatal("legacy content mismatch was accepted", err)
	}
}

func TestPollConsumesUncertainPrivateSendWithoutAutomaticResend(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	before := f.bot.attempts
	f.bot.failAt = before + 1
	u := callback(d, "show")
	u.ID = 51
	u.Callback.Message.ID = 999
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	polls := 0
	var observedOffset int64
	f.bot.poll = func(_ context.Context, offset int64) ([]approval.Update, error) {
		polls++
		if polls == 1 {
			return []approval.Update{u}, nil
		}
		observedOffset = offset
		cancel()
		return nil, nil
	}
	f.service.Run(ctx)
	if observedOffset != 52 {
		t.Fatalf("uncertain private send left callback unconsumed: next offset %d, want 52", observedOffset)
	}
	if f.bot.attempts != before+1 {
		t.Fatal("private review was automatically resent")
	}
	if current := f.draft(t, in.PublicationID); current.State != "delivery_unknown" || current.MessageID != 0 {
		t.Fatal("uncertain review delivery did not invalidate controls")
	}
	f.public.calls(t, 1, 0)
}

func TestPollConsumesApprovedConfigurationFailureAndAllowsExplicitRetry(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	d := f.submit(t, in)
	f.service = approval.New(f.store, publication.NewArticlePublisher(f.store, nil, f.public, reviewChannel, 100), f.bot, reviewEditor, reviewChannel)
	u := callback(d, "approve")
	u.ID = 77
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	polls := 0
	var observedOffset int64
	f.bot.poll = func(_ context.Context, offset int64) ([]approval.Update, error) {
		polls++
		if polls == 1 {
			return []approval.Update{u}, nil
		}
		observedOffset = offset
		cancel()
		return nil, nil
	}
	f.service.Run(ctx)
	if observedOffset != 78 {
		t.Fatalf("configuration failure left callback unconsumed: next offset %d, want 78", observedOffset)
	}
	if current := f.draft(t, in.PublicationID); current.State != "approved" || !current.Finished {
		t.Fatal("failed attempt will be automatically replayed after restart")
	}
	f.public.calls(t, 1, 0)
	if page, err := f.store.ArticleStatus(t.Context(), in.PublicationID); err != nil || page.Status != publication.ArticlePending || page.MessageID != 0 {
		t.Fatal("configuration failure changed the prepared page", page, err)
	}
	f.service = approval.New(f.store, publication.NewArticlePublisher(f.store, f.public, f.public, reviewChannel, 100), f.bot, reviewEditor, reviewChannel)
	result, err := f.service.PublishArticle(t.Context(), in)
	if err != nil || result.Status != publication.ArticlePublished {
		t.Fatal("explicit retry of approved content failed", result, err)
	}
	f.public.calls(t, 1, 1)
}
