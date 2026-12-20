package approval

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"mcp-telegram/internal/publication"
)

func (s *Service) unpromptedRewrite(ctx context.Context, m *Message) error {
	if s.rewriter == nil || strings.HasPrefix(strings.TrimSpace(m.Text), "/") || m.Document != nil || len(m.Photo) > 0 || m.ID <= 0 {
		_, err := s.bot.Send(ctx, "Выберите черновик через /pending и нажмите кнопку правки. Справка: /help.", nil, false)
		return err
	}
	drafts, err := s.journal.ListReviews(ctx, s.editor, false)
	if err != nil {
		return err
	}
	if len(drafts) != 1 || drafts[0].State != "pending" || (m.Reply != nil && m.Reply.ID != drafts[0].MessageID) {
		_, err = s.bot.Send(ctx, "Откройте нужный черновик через /pending и нажмите «Правки словами». Так правка попадёт именно в выбранную публикацию.", nil, false)
		return err
	}
	d := drafts[0]
	// An inferred choice applies only to this message. A later instruction
	// must check the queue again, even after a failure or a restart.
	edit := Edit{PublicationID: d.Request.PublicationID, Token: d.Token, Field: "instruction"}
	return s.rewrite(ctx, m, edit)
}

func (s *Service) rewrite(ctx context.Context, m *Message, edit Edit) error {
	if s.rewriter == nil {
		_, err := s.bot.Send(ctx, "Правки словами пока не подключены.\n\nИспользуйте /cancel и кнопки «Изменить», чтобы прислать готовый текст.", nil, false)
		return err
	}
	model, err := s.selectedModel(ctx)
	if err != nil {
		return err
	}
	instruction := strings.TrimSpace(m.Text)
	if m.ID <= 0 || m.Document != nil || len(m.Photo) > 0 || instruction == "" || !utf8.ValidString(instruction) || utf8.RuneCountInString(instruction) > 4000 || strings.HasPrefix(instruction, "/") {
		_, err := s.bot.Send(ctx, "Пришлите инструкцию обычным текстом до 4000 символов.\n\nНапример: «сократи пост, сохрани главную мысль».\n\n/cancel — отмена.", nil, false)
		return err
	}
	d, err := s.journal.Review(ctx, edit.PublicationID)
	if err != nil {
		return err
	}
	if d.Editor != s.editor || d.Token != edit.Token || d.State != "pending" || !d.Request.EditableText() {
		return s.rewriteChanged(ctx)
	}
	started, err := s.journal.BeginRewrite(ctx, s.editor, edit, m.ID)
	if errors.Is(err, publication.Code("rewrite_rate_limited")) {
		_, err = s.bot.Send(ctx, "Достигнут лимит 20 автоматических правок за час. Можно заменить текст вручную или попробовать позже.", nil, false)
		return err
	}
	if errors.Is(err, publication.Code("review_changed")) {
		return s.rewriteChanged(ctx)
	}
	if err != nil || !started {
		return err
	}
	progress := "Готовлю правку. Это может занять около минуты. После обработки пришлю новую версию на согласование."
	if model.Label != "" {
		progress = "Модель: " + model.Label + ".\n" + progress
	}
	if _, err = s.bot.Send(ctx, progress, nil, false); err != nil {
		return s.rewriteFailed(ctx, m.ID, "ai_notification_failed")
	}
	work, cancel := context.WithTimeout(ctx, time.Minute)
	result, err := model.Rewriter.Rewrite(work, d.Request.ArticleInput, instruction)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return s.rewriteFailed(ctx, m.ID, publication.SafeError(err))
	}
	// Retain the route and every non-text field. Explicit entity offsets belong to the old revision.
	if result.Announcement == d.Request.Announcement {
		return s.rewriteFailed(ctx, m.ID, "ai_no_changes")
	}
	updatedText := result.Announcement
	result = d.Request.ArticleInput
	result.Announcement = updatedText
	result.Entities = nil
	if _, err = publication.PreviewArticle(result); err != nil {
		return s.rewriteFailed(ctx, m.ID, "ai_invalid_output")
	}

	input := d.Request
	input.ArticleInput = result
	updated, err := s.journal.ApplyRewrite(ctx, s.editor, edit, m.ID, input, newToken())
	if errors.Is(err, publication.Code("review_changed")) {
		if e := s.failRewrite(ctx, m.ID, "ai_stale_revision"); e != nil {
			return e
		}
		return s.rewriteChanged(ctx)
	}
	if err != nil {
		return err
	}
	_ = s.bot.Edit(ctx, d.MessageID, "Версия заменена после правки. Используйте новые кнопки согласования.\n"+d.Request.PublicationID)
	return s.deliver(ctx, updated)
}

func (s *Service) rewriteChanged(ctx context.Context) error {
	_, err := s.bot.Send(ctx, "Черновик уже изменён или обработан. Откройте актуальную версию через /pending; старая правка не применена.", nil, false)
	return err
}

func (s *Service) failRewrite(ctx context.Context, messageID int64, code string) error {
	// On server shutdown leave the claim running. Recovery marks it interrupted
	// so a replay can notify the editor without invoking the model again.
	save, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.journal.FailRewrite(save, s.editor, messageID, code)
}

func (s *Service) rewriteFailed(ctx context.Context, messageID int64, code string) error {
	if err := s.failRewrite(ctx, messageID, code); err != nil {
		return err
	}
	log.Print("approval_rewrite_failed: ", code)
	text := "Не удалось подготовить правку. Черновик не изменён. Попробуйте снова новой инструкцией или замените текст вручную."
	switch code {
	case "ai_no_changes":
		text = "Правка не изменила текст. Уточните, что нужно исправить; текущая версия сохранена."
	case "ai_unauthorized", "ai_invalid_configuration":
		text = "Сервис правок не подключён или отклонил ключ доступа. Черновик сохранён; проверьте подключение модели или замените текст вручную."
	case "ai_rate_limited":
		text = "Сервис правок временно ограничил запросы. Черновик сохранён. Попробуйте позже или замените текст вручную."
	case "ai_refused":
		text = "Модель не выполнила эту инструкцию. Черновик сохранён. Переформулируйте просьбу или замените текст вручную."
	case "ai_invalid_output", "ai_incomplete", "ai_response_too_large":
		text = "Модель вернула неполный или слишком длинный текст. Черновик не изменён. Уточните просьбу, например попросите более короткую версию."
	}
	_, err := s.bot.Send(ctx, text, nil, false)
	return err
}
