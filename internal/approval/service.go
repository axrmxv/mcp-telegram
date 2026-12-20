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

	"mcp-telegram/internal/publication"
)

type Service struct {
	OperationCallback func(context.Context, *Callback) error
	targets           *publication.Targets
	journal           Journal
	publisher         Publisher
	bot               Bot
	editor            int64
	channel           string
	rewriter          Rewriter
	models            []ModelOption
	defaultModel      string
}

func New(j Journal, p Publisher, b Bot, editor int64, channel string) *Service {
	return &Service{journal: j, publisher: p, bot: b, editor: editor, channel: channel}
}

func (s *Service) SetTargets(t *publication.Targets) { s.targets = t }

func (s *Service) reviewDestination(d Draft) string {
	if s.targets == nil {
		return "Канал: " + s.channel
	}
	route, err := s.targets.Check(d.ChatID, d.MessageThreadID)
	if err != nil {
		return "Недоступный адресат " + d.ChatID
	}
	label := fmt.Sprintf("%s (%s)\n%s · %s", route.Name, route.Type, route.TargetChatID, route.ChatID)
	if route.MessageThreadID != 0 {
		label += fmt.Sprintf("\nТема %d", route.MessageThreadID)
	}
	return label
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
	// Only an editor-approved revision may deliver a channel post via MCP.
	if d.State == "approved" {
		return s.publish(ctx, d, true)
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
	return s.reviewStatus(ctx, id, d)
}

func (s *Service) reviewStatus(ctx context.Context, id string, d Draft) (publication.ArticleStatus, error) {
	current, statusErr := s.publisher.ArticleStatus(ctx, id)
	if statusErr != nil && !errors.Is(statusErr, publication.Code("publication_not_found")) {
		return publication.ArticleStatus{}, statusErr
	}
	if statusErr == nil && d.State == "approved" {
		return current, nil
	}
	if statusErr == nil && (current.Status == publication.ArticleNeedsReview || current.Status == publication.ArticlePublishing) {
		return current, nil
	}
	chat := d.ChatID
	if s.targets == nil {
		chat = s.channel
	}
	status := publication.ArticleStatus{PublicationID: id, Type: "article", Stage: "review", ChatID: chat, MessageThreadID: d.MessageThreadID, Status: "awaiting_approval", NextAction: "approve_or_edit_in_telegram"}
	switch d.State {
	case "pending":
		if d.MessageID == 0 {
			status.NextAction = "open_draft_in_bot"
		}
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
	current, err := s.publisher.PrepareArticle(ctx, d.Request, d.Token)
	if err != nil || current.Stage != publication.AnnouncementStage || current.Status != publication.ArticlePending {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if saved := s.journal.DeliverReview(save, d.Request.PublicationID, d.Token, 0, true); saved != nil {
			return saved
		}
		code := current.Error
		if err != nil {
			code = publication.SafeError(err)
		}
		text := "Не удалось подготовить пост: " + code + ". Пост в канал не отправлен. Откройте черновик через /pending для повтора."
		if current.Status == publication.ArticleNeedsReview || current.Status == publication.ArticlePublishing {
			text = "Результат предыдущей операции требует проверки оператором. Пост в канал не отправлен. Повтор с новым ID может создать дубль."
		}
		_, notifyErr := s.bot.Send(ctx, text, nil, false)
		// The failure is now durable and the editor has an explicit retry path.
		// Consume this callback even for configuration/quota errors: replaying it
		// would repeatedly notify the editor and retry preparation.
		return notifyErr
	}
	var messageID int64
	image := preview.PhotoSource()
	if image != "" && d.ImageFileID != "" {
		image = d.ImageFileID
	}
	var fileID string
	if preview.Extended() {
		if bot, ok := s.bot.(interface {
			SendReviewContent(context.Context, publication.ArticlePreview, string) (string, error)
		}); ok {
			fileID, err = bot.SendReviewContent(ctx, preview, d.ImageFileID)
		} else {
			err = publication.Code("content_not_supported")
		}
	} else {
		fileID, err = s.bot.SendPost(ctx, preview.Announcement, image)
	}
	if err == nil && (image != "" || len(preview.Media) > 0) {
		if _, pinErr := publication.ReviewFileIDs(fileID, len(preview.Media)); pinErr != nil {
			err = publication.Code("invalid_review_response")
		} else {
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = s.journal.SaveReviewImage(save, d.Request.PublicationID, d.Token, fileID)
			cancel()
		}
	}
	if err == nil {
		buttons := [][]Button{{{"Опубликовать", "approve:" + d.Token}, {"Отклонить", "reject:" + d.Token}}}
		if s.rewriter != nil && preview.EditableText() {
			buttons = append(buttons, []Button{{"Правки словами", "rewrite:" + d.Token}})
		}
		if preview.EditableText() {
			edits := []Button{{"Изменить пост", "post:" + d.Token}}
			if len(preview.Media) == 0 {
				edits = append(edits, Button{"Изменить картинку", "image:" + d.Token})
			}
			buttons = append(buttons, edits)
		}
		buttons = append(buttons, []Button{{"☰ Меню", "menu:open"}})
		messageID, err = s.bot.Send(ctx, fmt.Sprintf("%s\n%s\nВерсия %d. Опубликовать этот пост?", d.Request.PublicationID, s.reviewDestination(d)+reviewDetails(preview), d.Revision), buttons, false)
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

func (s *Service) publish(ctx context.Context, d Draft, explicitRetry bool) (publication.ArticleStatus, error) {
	// Recovery can finish a saved receipt (including legacy formats) without
	// issuing another send. Explicit retries must leave prior confirmations alone.
	result, err := s.publisher.ArticleStatus(ctx, d.Request.PublicationID)
	if err != nil && !errors.Is(err, publication.Code("publication_not_found")) {
		return publication.ArticleStatus{}, err
	}
	if err != nil || result.Status == publication.ArticlePending || result.Status == publication.ArticleFailed {
		result, err = s.publisher.PublishArticle(ctx, d.Request)
	} else if explicitRetry {
		return result, nil
	}
	if err != nil {
		// Cancellation is not proof of failure. The publisher may have already
		// recorded the receipt. Leave the decision available for recovery.
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return result, err
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		saved := s.journal.FinishReview(saveCtx, d.Request.PublicationID)
		_ = s.bot.Edit(saveCtx, d.MessageID, "Публикация остановлена: "+publication.SafeError(err)+".\n"+d.Request.PublicationID+"\nПроверьте статус перед повтором с тем же ID.")
		return result, errors.Join(err, saved)
	}
	if result.Status == publication.ArticlePublishing || result.Status == publication.ArticlePending {
		return result, nil
	}
	if err = s.journal.FinishReview(ctx, d.Request.PublicationID); err != nil {
		return result, err
	}
	text := "Статус публикации: " + string(result.Status) + "\n" + d.Request.PublicationID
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
	if strings.HasPrefix(c.Data, "op:") && s.OperationCallback != nil && c.Message.ID > 0 {
		return s.OperationCallback(ctx, c)
	}
	if strings.HasPrefix(c.Data, "menu:") {
		if c.Message.ID <= 0 {
			return s.bot.Answer(ctx, c.ID, "Откройте меню командой /menu.")
		}
		return s.menuCallback(ctx, c)
	}
	if strings.HasPrefix(c.Data, "model:") {
		return s.chooseModel(ctx, c)
	}
	action, token, ok := strings.Cut(c.Data, ":")
	if !ok {
		return s.bot.Answer(ctx, c.ID, "Откройте актуальные кнопки через /pending.")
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
		opened, claimed, err := s.journal.ReopenReview(ctx, token)
		if err != nil {
			return err
		}
		if claimed {
			_ = s.bot.Answer(ctx, c.ID, "Открываю черновик")
			return s.deliver(ctx, opened)
		}
		return s.bot.Answer(ctx, c.ID, "Черновик уже обработан или открывается.")
	}
	if d.MessageID <= 0 || c.Message.ID != d.MessageID {
		_ = s.bot.Answer(ctx, c.ID, "Откройте последнюю версию через /pending.")
		return nil
	}
	switch action {
	case "approve", "reject":
		if action == "approve" && s.targets != nil {
			if _, err := s.targets.Check(d.ChatID, d.MessageThreadID); err != nil {
				return s.bot.Answer(ctx, c.ID, "target_not_allowed — публикация в этот чат или тему запрещена.")
			}
		}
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
				_, e = s.publish(ctx, next, false)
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
		_ = s.bot.Edit(ctx, next.MessageID, "Отклонено. Пост в канал не отправлен.\n"+next.Request.PublicationID)
	case "rewrite", "post", "image":
		if !d.Request.EditableText() || action == "image" && len(d.Request.Media) > 0 {
			return s.bot.Answer(ctx, c.ID, "Эта правка недоступна для данного типа сообщения.")
		}
		if d.State != "pending" {
			_ = s.bot.Answer(ctx, c.ID, "Правки доступны только до согласования.")
			return nil
		}
		if action == "rewrite" && s.rewriter == nil {
			_ = s.bot.Answer(ctx, c.ID, "Правки словами пока не подключены. Можно заменить текст вручную.")
			return nil
		}
		_ = s.bot.Answer(ctx, c.ID, "Ответьте на запрос бота")
		field := action
		if action == "rewrite" {
			field = "instruction"
		}
		prompt, e := s.bot.Send(ctx, editPrompt(action), nil, true)
		if e != nil {
			return e
		}
		if err := s.journal.SaveEdit(ctx, s.editor, Edit{PublicationID: d.Request.PublicationID, Token: token, Field: field, PromptID: prompt}); err != nil {
			// A sent prompt is not safe to repeat on an uncertain journal write.
			log.Print("approval_edit_prompt_save_failed")
			_ = s.bot.Edit(ctx, prompt, "Не удалось открыть правку. Выберите актуальный черновик через /pending и нажмите кнопку ещё раз.")
		}
	default:
		return s.bot.Answer(ctx, c.ID, "Откройте актуальные кнопки через /pending.")
	}
	return nil
}

func (s *Service) message(ctx context.Context, m *Message) error {
	command := strings.TrimSpace(m.Text)
	// Accept legacy reply-keyboard labels until /start removes that keyboard.
	if m.Document == nil && len(m.Photo) == 0 {
		switch command {
		case MenuPending:
			command = "/pending"
		case MenuModel:
			command = "/model"
		case MenuStatus:
			command = "/status"
		case MenuHelp:
			command = "/help"
		case MenuCancel:
			command = "/cancel"
		}
	}
	switch {
	case command == "/model" || command == "/models":
		return s.showMenu(ctx, "model", 0)
	case command == "/start" || strings.HasPrefix(command, "/start "):
		// ReplyKeyboardRemove and InlineKeyboardMarkup cannot be combined.
		if _, err := s.bot.Send(ctx, "Бот согласования публикаций.\n\nЗдесь можно проверить черновики, внести правки и согласовать отправку в канал.", nil, false); err != nil {
			return err
		}
		return s.showMenu(ctx, "home", 0)
	case command == "/menu":
		return s.showMenu(ctx, "home", 0)
	case command == "/help":
		return s.showMenu(ctx, "help", 0)
	case command == "/cancel":
		return s.showMenu(ctx, "cancel", 0)
	case command == "/pending" || command == "/status":
		return s.showMenu(ctx, strings.TrimPrefix(command, "/"), 0)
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
		_, err = s.bot.Send(ctx, "Отправьте ответ на сообщение с запросом правки. Для картинки можно отправить фотографию или HTTPS-ссылку.\n\n/cancel — отмена.", nil, false)
		return err
	}
	if edit.Field == "instruction" {
		return s.rewrite(ctx, m, edit)
	}
	text := m.Text
	if m.Document != nil && edit.Field != "image" {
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
	case "image":
		input.ImageURL, input.ImageBase64, input.ImageFileID = "", "", ""
		switch {
		case len(m.Photo) > 0 && m.LargestPhotoFileID() != "":
			input.ImageFileID = m.LargestPhotoFileID()
		case len(m.Photo) == 0 && m.Document == nil && strings.TrimSpace(text) != "":
			if strings.TrimSpace(text) != "-" {
				input.ImageURL = strings.TrimSpace(text)
			}
		default:
			_, err := s.bot.Send(ctx, "Картинка пока не изменена. Если отправляете файл, выберите в Telegram отправку как фото.\n\n"+imageEditPrompt, nil, false)
			return err
		}
	case "post":
		if input.Announcement != text {
			input.Entities = nil
		}
		input.Announcement = text
	default:
		return publication.Code("invalid_edit_field")
	}
	if _, err = publication.PreviewArticle(input.ArticleInput); err != nil {
		message := "Изменение не принято: " + publication.SafeError(err) + ".\n\nИсправьте ответ и отправьте его снова.\n/cancel — отмена."
		if errors.Is(err, publication.Code("photo_caption_too_long")) {
			message = "Пост слишком длинный для картинки.\n\nСократите его до 1024 символов.\n\n1. Отмените текущую правку: /cancel.\n2. Нажмите «Изменить пост» и сократите текст.\n3. Снова нажмите «Изменить картинку» и отправьте фото.\n\nЧерновик пока не изменён."
		} else if errors.Is(err, publication.Code("invalid_image_url")) {
			message = "Не удалось принять ссылку. Нужна публичная HTTPS-ссылка на картинку.\n\nМожно просто отправить фотографию ответом на запрос бота.\n\n/cancel — отмена."
		}
		_, sendErr := s.bot.Send(ctx, message, nil, false)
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
	_ = s.bot.Edit(ctx, d.MessageID, "Версия изменена. Используйте новые кнопки согласования.\n"+d.Request.PublicationID)
	return s.deliver(ctx, updated)
}

// Run polls only this bot; offset and decisions survive process restarts.
func (s *Service) Run(ctx context.Context) {
	// Stop polling immediately on shutdown. Give only the operation already
	// in progress (including its offset commit) a bounded time to finish.
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-time.After(15 * time.Second):
			cancel()
		case <-work.Done():
		}
	})
	defer stop()

	if err := s.bot.SetMenu(ctx); err != nil {
		log.Print("approval_menu_setup_failed")
	}
	unfinished, err := s.journal.ListReviews(ctx, s.editor, true)
	if err != nil {
		log.Print("approval_list_unfinished_failed")
	} else {
		for _, d := range unfinished {
			if ctx.Err() != nil {
				return
			}
			if _, e := s.publish(work, d, false); e != nil {
				log.Print("approval_recovery_failed")
			}
		}
	}
	for ctx.Err() == nil {
		offset, err := s.journal.ReviewOffset(ctx)
		var updates []Update
		if err == nil && ctx.Err() == nil {
			updates, err = s.bot.Poll(ctx, offset)
		}
		if err == nil {
			for _, u := range updates {
				if ctx.Err() != nil {
					return
				}
				if u.ID < offset {
					continue
				}
				if err = s.Handle(work, u); err != nil {
					// Notification delivery can be uncertain. Consume it rather than
					// repeatedly sending private messages; journal failures still retry.
					if !notificationError(err) {
						break
					}
					log.Print("approval_notification_failed: ", publication.SafeError(err))
				}
				if err = s.journal.SaveReviewOffset(work, u.ID+1); err != nil {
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
