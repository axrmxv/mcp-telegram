package approval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf16"

	"mcp-telegram/internal/publication"
)

type Service struct {
	journal      Journal
	publisher    Publisher
	bot          Bot
	editor       int64
	channel      string
	rewriter     Rewriter
	models       []ModelOption
	defaultModel string
}

func New(j Journal, p Publisher, b Bot, editor int64, channel string) *Service {
	return &Service{journal: j, publisher: p, bot: b, editor: editor, channel: channel}
}

// SetRewriter configures optional AI editing before handling updates.
func (s *Service) SetRewriter(r Rewriter) { s.rewriter = r }
func newToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// PublishArticle submits to the editor. MCP cannot authorize a new publication.
func (s *Service) PublishArticle(ctx context.Context, in publication.ArticleRequest) (publication.ArticleStatus, error) {
	if !publication.ValidID(in.PublicationID) {
		return publication.ArticleStatus{}, publication.Code("invalid_publication_id")
	}
	if _, err := publication.PreviewArticle(in.ArticleInput); err != nil {
		return publication.ArticleStatus{}, err
	}
	d, created, err := s.journal.CreateReview(ctx, in, s.editor, newToken())
	if err != nil {
		return publication.ArticleStatus{}, err
	}
	if d.State == "existing" {
		return s.publisher.ArticleStatus(ctx, in.PublicationID)
	}
	if created {
		if err = s.deliver(ctx, d); err != nil {
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return s.ArticleStatus(readCtx, in.PublicationID)
		}
	}
	// Only an editor-approved, immutable revision may be retried via MCP.
	if d.State == "approved" {
		return s.publish(ctx, d)
	}
	return s.ArticleStatus(ctx, in.PublicationID)
}

func (s *Service) ArticleStatus(ctx context.Context, id string) (publication.ArticleStatus, error) {
	if !publication.ValidID(id) {
		return publication.ArticleStatus{}, publication.Code("invalid_publication_id")
	}
	d, err := s.journal.Review(ctx, id)
	if errors.Is(err, publication.Code("publication_not_found")) {
		return s.publisher.ArticleStatus(ctx, id)
	}
	if err != nil {
		return publication.ArticleStatus{}, err
	}
	if d.State == "approved" {
		result, e := s.publisher.ArticleStatus(ctx, id)
		if !errors.Is(e, publication.Code("publication_not_found")) {
			return result, e
		}
	}
	status := publication.ArticleStatus{PublicationID: id, Type: "article", Stage: "review", ChatID: s.channel, Status: "awaiting_approval", NextAction: "approve_or_edit_in_telegram"}
	switch d.State {
	case "preparing":
		status.Status = "review_sending"
		status.NextAction = "check_status"
	case "delivery_unknown":
		status.Status = publication.ArticleNeedsReview
		status.Error = "review_delivery_unknown"
		status.NextAction = "open_draft_in_bot"
	case "rejected":
		status.Status = "rejected"
		status.NextAction = "none"
	case "approved":
		status.Status = "approved"
		status.NextAction = "check_status"
		if d.Finished {
			status.Status = publication.ArticleFailed
			status.Error = "approved_publication_not_started"
			status.NextAction = "retry_same_request"
		}
	}
	return status, nil
}

func (s *Service) deliver(ctx context.Context, d Draft) error {
	preview, err := publication.PreviewArticle(d.Request.ArticleInput)
	if err != nil {
		return err
	}
	texts := []string{fmt.Sprintf("На согласовании · версия %d\nСтатья: %s\nКанал: %s\n\n%s", d.Revision, d.Request.Title, s.channel, d.Request.ArticleText), "Пост для Telegram:\n\n" + preview.Announcement}
	var messageID int64
	for _, text := range texts {
		for _, part := range splitText(text) {
			if _, err = s.bot.Send(ctx, part, nil, false); err != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		buttons := [][]Button{{{"Опубликовать", "approve:" + d.Token}, {"Отклонить", "reject:" + d.Token}}}
		if s.rewriter != nil {
			buttons = append(buttons, []Button{{"Правки словами", "rewrite:" + d.Token}})
		}
		buttons = append(buttons, []Button{{"Заменить пост", "post:" + d.Token}, {"Заменить статью", "article:" + d.Token}}, []Button{{"Заменить заголовок", "title:" + d.Token}})
		messageID, err = s.bot.Send(ctx, fmt.Sprintf("%s\nВерсия %d. Опубликовать показанные статью и пост?", d.Request.Title, d.Revision), buttons, false)
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	saved := s.journal.DeliverReview(save, d.Request.PublicationID, d.Token, messageID, err != nil)
	// A persisted uncertain private delivery is handled. Retrying the same bot
	// update automatically would send the entire preview repeatedly.
	if err != nil {
		log.Print("approval_preview_delivery_failed: ", publication.SafeError(err))
	}
	if errors.Is(saved, publication.Code("review_changed")) {
		return nil
	}
	return saved
}

func (s *Service) publish(ctx context.Context, d Draft) (publication.ArticleStatus, error) {
	result, err := s.publisher.PublishArticle(ctx, d.Request)
	if err != nil {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		saved := s.journal.FinishReview(saveCtx, d.Request.PublicationID)
		_ = s.bot.Edit(saveCtx, d.MessageID, "Публикация остановлена: "+publication.SafeError(err)+".\n"+d.Request.Title+"\nПроверьте статус перед повтором с тем же ID.")
		return result, errors.Join(err, saved)
	}
	if result.Status == publication.ArticlePublishing || result.Status == publication.ArticlePending {
		return result, nil
	}
	if err = s.journal.FinishReview(ctx, d.Request.PublicationID); err != nil {
		return result, err
	}
	text := "Статус публикации: " + string(result.Status) + "\n" + d.Request.Title
	if result.ArticleURL != "" {
		text += "\n" + result.ArticleURL
	}
	if result.MessageID > 0 {
		text += fmt.Sprintf("\nСообщение в канале: %d", result.MessageID)
	}
	if result.Status != publication.ArticlePublished {
		text += "\nТребуется проверка статуса. Не создавайте новый выпуск для повтора."
	}
	_ = s.bot.Edit(ctx, d.MessageID, text)
	return result, nil
}

func (s *Service) Handle(ctx context.Context, u Update) error {
	if c := u.Callback; c != nil {
		return s.callback(ctx, c)
	}
	if m := u.Message; m != nil && m.Chat.Type == "private" && m.Chat.ID == s.editor && m.From.ID == s.editor && !m.From.IsBot {
		return s.message(ctx, m)
	}
	return nil
}

func (s *Service) callback(ctx context.Context, c *Callback) error {
	if c.From.IsBot || c.From.ID != s.editor || c.Message == nil || c.Message.Chat.Type != "private" || c.Message.Chat.ID != s.editor {
		_ = s.bot.Answer(ctx, c.ID, "Недоступно")
		return nil
	}
	if strings.HasPrefix(c.Data, "model:") {
		return s.chooseModel(ctx, c)
	}
	action, token, ok := strings.Cut(c.Data, ":")
	if !ok {
		return nil
	}
	d, err := s.journal.ReviewByToken(ctx, token)
	if errors.Is(err, publication.Code("publication_not_found")) {
		_ = s.bot.Answer(ctx, c.ID, "Эта версия больше не действует. Откройте меню /pending.")
		return nil
	}
	if err != nil {
		return err
	}
	if d.Editor != s.editor {
		_ = s.bot.Answer(ctx, c.ID, "Недоступно")
		return nil
	}
	if action == "show" {
		_ = s.bot.Answer(ctx, c.ID, "Открываю черновик")
		if d.State == "pending" || d.State == "delivery_unknown" {
			return s.deliver(ctx, d)
		}
		return nil
	}
	if c.Message.ID != d.MessageID {
		_ = s.bot.Answer(ctx, c.ID, "Откройте последнюю версию через /pending.")
		return nil
	}
	switch action {
	case "approve", "reject":
		next, changed, e := s.journal.DecideReview(ctx, token, s.editor, c.Message.ID, action == "approve")
		if e != nil {
			if errors.Is(e, publication.Code("publication_not_found")) || errors.Is(e, publication.Code("invalid_review_callback")) {
				_ = s.bot.Answer(ctx, c.ID, "Версия уже изменена. Откройте /pending.")
				return nil
			}
			return e
		}
		if !changed && next.State != "approved" {
			_ = s.bot.Answer(ctx, c.ID, "Этот черновик уже обработан.")
			return nil
		}
		if next.State == "approved" {
			_ = s.bot.Answer(ctx, c.ID, "Согласовано. Проверяю публикацию.")
			if changed || !next.Finished {
				_, e = s.publish(ctx, next)
				if e != nil {
					current, readErr := s.journal.Review(ctx, next.Request.PublicationID)
					if readErr == nil && current.Finished {
						log.Print("approval_publish_failed: ", publication.SafeError(e))
						return nil
					}
				}
				return e
			}
			return nil
		}
		_ = s.bot.Answer(ctx, c.ID, "Отклонено")
		_ = s.bot.Edit(ctx, next.MessageID, "Отклонено. Ничего не опубликовано.\n"+next.Request.Title)
	case "rewrite", "post", "article", "title":
		if d.State != "pending" {
			_ = s.bot.Answer(ctx, c.ID, "Правки доступны только до согласования.")
			return nil
		}
		if action == "rewrite" && s.rewriter == nil {
			_ = s.bot.Answer(ctx, c.ID, "Правки словами пока не подключены. Можно заменить текст вручную.")
			return nil
		}
		_ = s.bot.Answer(ctx, c.ID, "Ответьте на запрос бота")
		label := map[string]string{"post": "поста", "article": "статьи", "title": "заголовка"}[action]
		promptText := "Пришлите полный новый текст " + label + " ответом на это сообщение. Без служебной подписи «Пост для Telegram» и ссылки «Читать статью»: ссылку добавляет бот. Для длинной статьи можно отправить UTF-8 файл .txt. /cancel — отмена."
		field := action
		if action == "rewrite" {
			field = "instruction"
			promptText = "Опишите, что изменить в посте, статье или заголовке, ответом на это сообщение. Например: «сократи пост вдвое» или «добавь в статью абзац о согласовании». Я подготовлю новую версию для проверки. /cancel — отмена."
		}
		prompt, e := s.bot.Send(ctx, promptText, nil, true)
		if e != nil {
			return e
		}
		if err := s.journal.SaveEdit(ctx, s.editor, Edit{PublicationID: d.Request.PublicationID, Token: token, Field: field, PromptID: prompt}); err != nil {
			// A sent prompt is not safe to repeat on an uncertain journal write.
			log.Print("approval_edit_prompt_save_failed")
			_ = s.bot.Edit(ctx, prompt, "Не удалось открыть правку. Выберите актуальный черновик через /pending и нажмите кнопку ещё раз.")
		}
		return nil
	}
	return nil
}

const helpText = "Согласование публикаций\n\n/pending — черновики, ожидающие решения\n/status — состояние сервера и очередь\n/cancel — отменить ввод правок\n/help — эта справка\n\nОткройте черновик, проверьте статью и пост. Кнопки позволяют заменить пост, статью или заголовок. После правок бот покажет новую версию. Только кнопка «Опубликовать» создаёт статью Telegraph и сообщение в канале. «Отклонить» отменяет выпуск."

func (s *Service) message(ctx context.Context, m *Message) error {
	command := strings.TrimSpace(m.Text)
	switch {
	case command == "/model" || command == "/models":
		return s.modelMenu(ctx)
	case command == "/start" || strings.HasPrefix(command, "/start ") || command == "/help":
		text := helpText
		if s.rewriter != nil {
			text += "\n\nПравки словами: нажмите кнопку у черновика и опишите изменения. Если черновик один, можно просто написать «сократи пост» или «добавь абзац в статью». /model — выбор модели для правок. Бот предложит новую версию; для публикации её нужно согласовать заново. Кнопки «Заменить» принимают полный готовый текст."
		}
		_, err := s.bot.Send(ctx, text, nil, false)
		return err
	case command == "/cancel":
		if err := s.journal.CancelEdit(ctx, s.editor); err != nil {
			return err
		}
		_, err := s.bot.Send(ctx, "Ввод правок отменён. Черновик не изменён.", nil, false)
		return err
	case command == "/pending" || command == "/status":
		drafts, err := s.journal.ListReviews(ctx, s.editor, false)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("Бот работает. На согласовании: %d.\nВыберите черновик:", len(drafts))
		if len(drafts) == 0 {
			text = "Бот работает. Черновиков на согласовании нет."
		}
		var buttons [][]Button
		for _, d := range drafts {
			title := []rune(d.Request.Title)
			if len(title) > 45 {
				title = title[:45]
			}
			buttons = append(buttons, []Button{{fmt.Sprintf("%s · v%d", string(title), d.Revision), "show:" + d.Token}})
		}
		_, err = s.bot.Send(ctx, text, buttons, false)
		return err
	}
	if m.ID > 0 {
		state, err := s.journal.RewriteState(ctx, s.editor, m.ID)
		if err != nil {
			return err
		}
		if state != "" {
			if state == "interrupted" {
				_, err = s.bot.Send(ctx, "Подготовка правки прервалась при перезапуске. Отправьте инструкцию ещё раз новым сообщением; исходный черновик сохранён.", nil, false)
			}
			return err
		}
	}
	edit, err := s.journal.GetEdit(ctx, s.editor)
	if errors.Is(err, publication.Code("edit_not_started")) {
		return s.unpromptedRewrite(ctx, m)
	}
	if err != nil {
		return err
	}
	if edit.Field == "instruction" && m.Reply == nil {
		return s.rewrite(ctx, m, edit)
	}
	if m.Reply == nil || m.Reply.ID != edit.PromptID {
		_, err = s.bot.Send(ctx, "Отправьте новый текст ответом на сообщение с запросом правки. /cancel — отмена.", nil, false)
		return err
	}
	if edit.Field == "instruction" {
		return s.rewrite(ctx, m, edit)
	}
	text := m.Text
	if m.Document != nil {
		text, err = s.bot.ReadTextFile(ctx, *m.Document)
		if err != nil {
			_, sendErr := s.bot.Send(ctx, "Не удалось прочитать файл. Нужен UTF-8 .txt размером до 96 КиБ. Попробуйте ещё раз.", nil, false)
			return sendErr
		}
	}
	d, err := s.journal.Review(ctx, edit.PublicationID)
	if err != nil {
		return err
	}
	input := d.Request
	switch edit.Field {
	case "post":
		input.Announcement = text
	case "article":
		input.ArticleText = text
	case "title":
		input.Title = text
	default:
		return publication.Code("invalid_edit_field")
	}
	if _, err = publication.PreviewArticle(input.ArticleInput); err != nil {
		_, sendErr := s.bot.Send(ctx, "Текст не принят: "+publication.SafeError(err)+". Исправьте его и ответьте снова.", nil, false)
		return sendErr
	}
	updated, err := s.journal.ReplaceReview(ctx, s.editor, edit, input, newToken())
	if errors.Is(err, publication.Code("review_changed")) {
		_ = s.journal.CancelEdit(ctx, s.editor)
		_, err = s.bot.Send(ctx, "Черновик уже изменён или обработан. Откройте актуальную версию через /pending.", nil, false)
		return err
	}
	if err != nil {
		return err
	}
	_ = s.bot.Edit(ctx, d.MessageID, "Версия заменена. Используйте новые кнопки согласования.\n"+d.Request.Title)
	return s.deliver(ctx, updated)
}

// Run polls only this bot; offset and decisions survive process restarts.
func (s *Service) Run(ctx context.Context) {
	if err := s.bot.SetMenu(ctx); err != nil {
		log.Print("approval_menu_setup_failed")
	}
	unfinished, err := s.journal.ListReviews(ctx, s.editor, true)
	if err == nil {
		for _, d := range unfinished {
			if ctx.Err() != nil {
				return
			}
			if _, e := s.publish(ctx, d); e != nil {
				log.Print("approval_recovery_failed")
			}
		}
	}
	for ctx.Err() == nil {
		offset, err := s.journal.ReviewOffset(ctx)
		var updates []Update
		if err == nil {
			updates, err = s.bot.Poll(ctx, offset)
		}
		if err == nil {
			for _, u := range updates {
				if u.ID < offset {
					continue
				}
				if err = s.Handle(ctx, u); err != nil {
					// Notification delivery can be uncertain. Consume it rather than
					// repeatedly sending private messages; journal failures still retry.
					if !notificationError(err) {
						break
					}
					log.Print("approval_notification_failed: ", publication.SafeError(err))
				}
				if err = s.journal.SaveReviewOffset(ctx, u.ID+1); err != nil {
					break
				}
				offset = u.ID + 1
			}
		}
		if err != nil && ctx.Err() == nil {
			log.Print("approval_poll_failed: ", publication.SafeError(err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
}

func notificationError(err error) bool {
	code := publication.SafeError(err)
	if strings.HasPrefix(code, "telegram_review_") {
		return true
	}
	switch code {
	case "invalid_review_response", "invalid_review_recipient", "invalid_review_request", "invalid_review_configuration":
		return true
	}
	return false
}

func splitText(text string) []string {
	var parts []string
	start, units := 0, 0
	for i, r := range text {
		n := utf16.RuneLen(r)
		if units+n > 3800 {
			parts = append(parts, text[start:i])
			start = i
			units = 0
		}
		units += n
	}
	if start < len(text) {
		parts = append(parts, text[start:])
	}
	return parts
}
