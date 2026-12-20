package approval

import (
	"context"
	"fmt"
	"strings"
)

func mainMenuButtons() [][]Button {
	return [][]Button{
		{{MenuPending, "menu:pending"}, {MenuModel, "menu:model"}},
		{{MenuStatus, "menu:status"}, {MenuHelp, "menu:help"}},
		{{MenuCancel, "menu:cancel"}},
	}
}

func backToMenuButtons() [][]Button {
	return [][]Button{{{"‹ Меню", "menu:home"}}}
}

func (s *Service) menuMessage(ctx context.Context, messageID int64, text string, buttons [][]Button) error {
	if messageID > 0 {
		return s.bot.EditMenu(ctx, messageID, text, buttons)
	}
	_, err := s.bot.Send(ctx, text, buttons, false)
	return err
}

func (s *Service) showMenu(ctx context.Context, action string, messageID int64) error {
	text := "Меню публикаций\n\nВыберите действие:"
	buttons := mainMenuButtons()
	switch action {
	case "home":
	case "help":
		text = helpText
		if s.rewriter != nil {
			text += "\n\nПравки словами:\n• Нажмите кнопку у черновика и опишите изменения.\n• Если черновик один, можно просто написать «сократи пост» или «сохрани только главные выводы».\n• Проверьте и согласуйте подготовленную версию.\n\nКнопки «Изменить» принимают полный готовый текст."
		}
		buttons = backToMenuButtons()
	case "cancel":
		if err := s.journal.CancelEdit(ctx, s.editor); err != nil {
			return err
		}
		text = "Ввод правок отменён. Черновик не изменён.\n\nВыберите действие:"
	case "model":
		return s.modelMenu(ctx, messageID)
	case "pending", "status":
		drafts, err := s.journal.ListReviews(ctx, s.editor, false)
		if err != nil {
			return err
		}
		text = fmt.Sprintf("Бот работает. На согласовании: %d.", len(drafts))
		buttons = nil
		if action == "pending" {
			if len(drafts) == 0 {
				text = "Черновиков на согласовании нет."
			} else {
				text += "\n\nВыберите черновик:"
			}
			for _, d := range drafts {
				title := []rune(strings.Join(strings.Fields(d.Request.Announcement), " "))
				if len(title) > 45 {
					title = title[:45]
				}
				buttons = append(buttons, []Button{{fmt.Sprintf("%s · v%d", string(title), d.Revision), "show:" + d.Token}})
			}
		} else {
			buttons = append(buttons, []Button{{MenuPending, "menu:pending"}})
		}
		buttons = append(buttons, backToMenuButtons()...)
	default:
		return nil
	}
	return s.menuMessage(ctx, messageID, text, buttons)
}

// The caller authenticates the editor and private chat before dispatching here.
func (s *Service) menuCallback(ctx context.Context, c *Callback) error {
	action := strings.TrimPrefix(c.Data, "menu:")
	messageID := c.Message.ID
	switch action {
	case "open":
		// A menu opened from review controls must not replace those controls.
		action, messageID = "home", 0
	case "home", "pending", "model", "status", "help", "cancel":
	default:
		return s.bot.Answer(ctx, c.ID, "Откройте меню командой /menu.")
	}
	_ = s.bot.Answer(ctx, c.ID, "")
	return s.showMenu(ctx, action, messageID)
}
