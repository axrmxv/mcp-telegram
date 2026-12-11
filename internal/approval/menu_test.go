package approval_test

import (
	"errors"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func TestLegacyKeyboardNavigationDuringEditDoesNotChangeDraft(t *testing.T) {
	for _, label := range []string{approval.MenuPending, approval.MenuModel, approval.MenuStatus, approval.MenuHelp, approval.MenuCancel} {
		t.Run(label, func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			r := &fakeRewriter{result: rewrittenInput()}
			f.service.SetRewriter(r)
			handle(t, f.service, callback(d, "rewrite"))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil {
				t.Fatal(err)
			}
			handle(t, f.service, editorMessage(label, edit.PromptID))
			if got := f.draft(t, d.Request.PublicationID); got != d {
				t.Fatal("menu button was used as edit input", got)
			}
			_, err = f.store.GetEdit(t.Context(), reviewEditor)
			if label == approval.MenuCancel && !errors.Is(err, publication.Code("edit_not_started")) {
				t.Fatal("cancel button did not cancel edit", err)
			}
			f.public.calls(t, 1, 0)
		})
	}
}

func menuClick(messageID int64, action string) approval.Update {
	return approval.Update{Callback: &approval.Callback{
		ID: "menu-click", Data: "menu:" + action, From: approval.User{ID: reviewEditor},
		Message: &approval.Message{ID: messageID, Chat: approval.Chat{ID: reviewEditor, Type: "private"}},
	}}
}

func hasMenuAction(message privateMessage, data string) bool {
	for _, row := range message.buttons {
		for _, button := range row {
			if button.Data == data {
				return true
			}
		}
	}
	return false
}

func TestInlineMenuNavigatesInPlaceAndPreservesEdit(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	r := &fakeRewriter{result: rewrittenInput()}
	if err := f.service.SetModels([]approval.ModelOption{{ID: "test", Label: "Test model", Rewriter: r}}, "test"); err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, callback(d, "post"))
	edit, err := f.store.GetEdit(t.Context(), reviewEditor)
	if err != nil {
		t.Fatal(err)
	}
	handle(t, f.service, editorMessage("/menu", 0))
	index := len(f.bot.messages) - 1
	menuID := f.bot.messages[index].id
	before := f.bot.sent()
	for _, action := range []string{"pending", "model", "help", "status"} {
		handle(t, f.service, menuClick(menuID, action))
		if f.bot.sent() != before || !hasMenuAction(f.bot.messages[index], "menu:home") {
			t.Fatal("submenu sent another message or lost back navigation", action)
		}
		if action == "pending" && !hasMenuAction(f.bot.messages[index], "show:"+d.Token) {
			t.Fatal("pending list cannot open the current draft")
		}
		if action == "model" {
			choice := modelChoice("test", reviewEditor)
			choice.Callback.Message.ID = menuID
			handle(t, f.service, choice)
			if !hasMenuAction(f.bot.messages[index], "menu:home") || !strings.Contains(f.bot.messages[index].text, "Test model") {
				t.Fatal("model selection lost navigation")
			}
		}
		handle(t, f.service, menuClick(menuID, "home"))
		for _, target := range []string{"pending", "model", "status", "help", "cancel"} {
			if !hasMenuAction(f.bot.messages[index], "menu:"+target) {
				t.Fatal("missing main menu action", target)
			}
		}
	}
	if got, err := f.store.GetEdit(t.Context(), reviewEditor); err != nil || got != edit {
		t.Fatal("navigation changed the pending edit", got, err)
	}
	handle(t, f.service, menuClick(menuID, "cancel"))
	if _, err = f.store.GetEdit(t.Context(), reviewEditor); !errors.Is(err, publication.Code("edit_not_started")) {
		t.Fatal("inline cancellation did not clear the edit", err)
	}
	if got := f.draft(t, d.Request.PublicationID); got != d || r.count() != 0 {
		t.Fatal("navigation changed the draft or invoked a text model")
	}
	f.public.calls(t, 1, 0)
}

func TestOpeningMenuFromReviewKeepsDecisionButtons(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	before := f.bot.sent()
	handle(t, f.service, menuClick(d.MessageID, "open"))
	if f.bot.sent() != before+1 || f.bot.edits[d.MessageID] != "" || !hasMenuAction(f.bot.messages[before-1], "approve:"+d.Token) {
		t.Fatal("menu overwrote review controls")
	}
	if !hasMenuAction(f.bot.messages[before], "menu:pending") {
		t.Fatal("menu was not opened")
	}
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1, 1)
}

func TestInlineMenuAndGlobalCommandsRequirePrivateEditor(t *testing.T) {
	for _, invalid := range []string{"other_user", "other_chat", "group", "bot"} {
		t.Run(invalid, func(t *testing.T) {
			f := fixture(t)
			d := f.submit(t, reviewInput())
			handle(t, f.service, callback(d, "post"))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil {
				t.Fatal(err)
			}
			before := f.bot.sent()
			for _, command := range []string{"/start", "/menu", "/pending", "/model", "/status", "/help", "/cancel"} {
				u := editorMessage(command, 0)
				switch invalid {
				case "other_user":
					u.Message.From.ID++
				case "other_chat":
					u.Message.Chat.ID++
				case "group":
					u.Message.Chat.Type = "group"
				case "bot":
					u.Message.From.IsBot = true
				}
				handle(t, f.service, u)
				click := menuClick(911, "cancel")
				click.Callback.From = u.Message.From
				click.Callback.Message.Chat = u.Message.Chat
				handle(t, f.service, click)
			}
			if got, err := f.store.GetEdit(t.Context(), reviewEditor); err != nil || got != edit || f.bot.sent() != before || len(f.bot.edits) != 0 {
				t.Fatal("unauthorized menu access changed state", got, err)
			}
			f.public.calls(t, 1, 0)
		})
	}
}

func TestStartRemovesLegacyKeyboardBeforeShowingInlineMenu(t *testing.T) {
	f := fixture(t)
	handle(t, f.service, editorMessage("/start", 0))
	if len(f.bot.messages) != 2 || len(f.bot.messages[0].buttons) != 0 || f.bot.messages[0].forceReply || !hasMenuAction(f.bot.messages[1], "menu:pending") {
		t.Fatal("start did not reset the old keyboard and open inline navigation")
	}
	f.public.calls(t, 0, 0)
}

func TestReviewEditLabelsAndPhotoPrompt(t *testing.T) {
	f := fixture(t)
	d := f.submit(t, reviewInput())
	control := f.bot.messages[len(f.bot.messages)-1]
	want := map[string]string{"post": "Изменить пост", "article": "Изменить статью", "title": "Изменить заголовок", "image": "Изменить картинку"}
	for _, row := range control.buttons {
		for _, button := range row {
			action, _, _ := strings.Cut(button.Data, ":")
			if label, ok := want[action]; ok {
				if button.Text != label {
					t.Fatal(button)
				}
				delete(want, action)
			}
		}
	}
	if len(want) != 0 {
		t.Fatal("missing edit actions", want)
	}
	handle(t, f.service, callback(d, "image"))
	prompt := f.bot.messages[len(f.bot.messages)-1]
	if !prompt.forceReply || !strings.Contains(prompt.text, "\n• отправьте фотографию;") || !strings.Contains(prompt.text, "\n\n/cancel") {
		t.Fatal("photo prompt is missing reply binding or readable instructions", prompt.text)
	}
}
