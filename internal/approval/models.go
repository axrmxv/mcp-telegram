package approval

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"

	"mcp-telegram/internal/publication"
)

var modelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// SetModels installs the operator-configured catalogue before serving updates.
func (s *Service) SetModels(models []ModelOption, defaultID string) error {
	if len(models) == 0 || len(models) > 20 {
		return publication.Code("ai_invalid_configuration")
	}
	seen := map[string]bool{}
	var fallback Rewriter
	for _, option := range models {
		if !modelIDPattern.MatchString(option.ID) || seen[option.ID] || strings.TrimSpace(option.Label) == "" || !utf8.ValidString(option.Label) || utf8.RuneCountInString(option.Label) > 60 || option.Rewriter == nil {
			return publication.Code("ai_invalid_configuration")
		}
		seen[option.ID] = true
		if option.ID == defaultID {
			fallback = option.Rewriter
		}
	}
	if fallback == nil {
		return publication.Code("ai_invalid_configuration")
	}
	s.models = append([]ModelOption(nil), models...)
	s.defaultModel, s.rewriter = defaultID, fallback
	return nil
}

func (s *Service) selectedModel(ctx context.Context) (ModelOption, error) {
	if len(s.models) == 0 {
		return ModelOption{Rewriter: s.rewriter}, nil
	}
	selected, err := s.journal.EditorModel(ctx, s.editor)
	if err != nil {
		return ModelOption{}, err
	}
	for _, option := range s.models {
		if option.ID == selected {
			return option, nil
		}
	}
	for _, option := range s.models {
		if option.ID == s.defaultModel {
			return option, nil
		}
	}
	return ModelOption{}, publication.Code("ai_invalid_configuration")
}

func (s *Service) modelMenu(ctx context.Context, messageID int64) error {
	if len(s.models) == 0 {
		return s.menuMessage(ctx, messageID, "Выбор моделей пока не настроен.\n\nРучные правки доступны в разделе «Черновики».", backToMenuButtons())
	}
	selected, err := s.selectedModel(ctx)
	if err != nil {
		return err
	}
	buttons := make([][]Button, 0, len(s.models))
	for _, option := range s.models {
		label := option.Label
		if option.ID == selected.ID {
			label = "✓ " + label
		}
		buttons = append(buttons, []Button{{label, "model:" + option.ID}})
	}
	buttons = append(buttons, backToMenuButtons()...)
	return s.menuMessage(ctx, messageID, "Модель для следующих правок: "+selected.Label+".\n\nВыберите модель. Тексты черновиков при переключении не меняются.", buttons)
}

func (s *Service) chooseModel(ctx context.Context, c *Callback) error {
	id := strings.TrimPrefix(c.Data, "model:")
	for _, option := range s.models {
		if option.ID != id {
			continue
		}
		if err := s.journal.SetEditorModel(ctx, s.editor, id); err != nil {
			return err
		}
		_ = s.bot.Answer(ctx, c.ID, "Выбрана модель: "+option.Label)
		return s.modelMenu(ctx, c.Message.ID)
	}
	_ = s.bot.Answer(ctx, c.ID, "Эта модель больше недоступна. Откройте /model.")
	return nil
}
