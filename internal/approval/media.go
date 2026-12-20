package approval

import (
	"fmt"
	"mcp-telegram/internal/publication"
)

func reviewDetails(p publication.ArticlePreview) string {
	var details string
	if len(p.Media) > 1 {
		details += fmt.Sprintf("\nАльбом, %d вложений", len(p.Media))
	}
	if p.Silent {
		details += "\nОтправить без звука"
	}
	if p.Protected {
		details += "\nЗапретить пересылку и сохранение"
	}
	if p.Reply != nil {
		details += fmt.Sprintf("\nОтвет на сообщение №%d", p.Reply.MessageID)
		if p.Reply.Quote != "" {
			details += fmt.Sprintf("\nЦитата %q", p.Reply.Quote)
		}
	}
	return details
}
