package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

const usage = "mcp-telegram [serve-local | healthcheck | reader-login | admin COMMAND ID [FLAGS]]\n" +
	"reader-login opens Telegram Web in a dedicated browser profile for QR sign-in.\n" +
	"serve-local listens on 127.0.0.1:8085.\n" +
	"Digest: status, show-part, mark-sent, mark-absent, resume. Flags follow ID.\n" +
	"Post: status, confirm-announcement ID --message-id N --confirmed, confirm-absent ID --stage telegram --confirmed.\n" +
	"Legacy receipts only: confirm-article ID --article-path PATH --article-url URL --confirmed, confirm-absent ID --stage telegraph --confirmed."

type command struct {
	name      string
	id        string
	part      int
	messageID int64
	stage     publication.ArticleStage
	outcome   publication.ArticleOutcome
}

// Parse the entire command before opening the journal. A typo or missing
// confirmation must not recover interrupted entries or otherwise touch the DB.
func parseCommand(args []string) (command, error) {
	if len(args) == 0 {
		return command{name: "serve"}, nil
	}
	if len(args) == 1 {
		switch args[0] {
		case "help", "--help":
			return command{name: "help"}, nil
		case "healthcheck":
			return command{name: "healthcheck"}, nil
		case "serve-local":
			return command{name: "serve-local"}, nil
		case "reader-login":
			return command{name: "reader-login"}, nil
		}
	}
	if len(args) < 3 || args[0] != "admin" {
		return command{}, publication.Code("invalid_arguments")
	}
	cmd := command{name: args[1], id: args[2]}
	switch cmd.name {
	case "status", "show-part", "mark-sent", "mark-absent", "resume", "confirm-article", "confirm-announcement", "confirm-absent":
	default:
		return command{}, publication.Code("unknown_command")
	}
	if !publication.ValidID(cmd.id) {
		return command{}, publication.Code("invalid_publication_id")
	}
	flags := flag.NewFlagSet("admin", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var stageName string
	switch cmd.name {
	case "confirm-article":
		flags.StringVar(&cmd.outcome.Path, "article-path", "", "")
		flags.StringVar(&cmd.outcome.URL, "article-url", "", "")
	case "confirm-announcement":
		flags.Int64Var(&cmd.messageID, "message-id", 0, "")
	case "confirm-absent":
		flags.StringVar(&stageName, "stage", "", "")
	case "show-part", "mark-absent", "mark-sent":
		flags.IntVar(&cmd.part, "part", 0, "")
		if cmd.name == "mark-sent" {
			flags.Int64Var(&cmd.messageID, "message-id", 0, "")
		}
	}
	readOnly := cmd.name == "status" || cmd.name == "show-part"
	var confirmed bool
	if !readOnly {
		flags.BoolVar(&confirmed, "confirmed", false, "")
	}
	if flags.Parse(args[3:]) != nil || flags.NArg() != 0 {
		return command{}, publication.Code("invalid_arguments")
	}
	if !readOnly && !confirmed {
		return command{}, publication.Code("operator_confirmation_required")
	}
	if (cmd.name == "show-part" || cmd.name == "mark-sent" || cmd.name == "mark-absent") && cmd.part <= 0 {
		return command{}, publication.Code("positive_part_required")
	}
	if (cmd.name == "mark-sent" || cmd.name == "confirm-announcement") && cmd.messageID <= 0 {
		return command{}, publication.Code("positive_message_id_required")
	}
	switch cmd.name {
	case "confirm-article":
		if !publication.ValidArticlePage(cmd.outcome.Path, cmd.outcome.URL) {
			return command{}, publication.Code("invalid_article_page")
		}
		cmd.stage, cmd.outcome.State = publication.PageStage, publication.ArticlePublished
	case "confirm-announcement":
		cmd.stage, cmd.outcome.State = publication.AnnouncementStage, publication.ArticlePublished
		cmd.outcome.MessageID = cmd.messageID
	case "confirm-absent":
		cmd.stage = publication.ArticleStage(stageName)
		if cmd.stage != publication.PageStage && cmd.stage != publication.AnnouncementStage {
			return command{}, publication.Code("invalid_article_stage")
		}
		cmd.outcome.State = publication.ArticlePending
	}
	return cmd, nil
}

func runAdmin(ctx context.Context, cmd command, out io.Writer, store *sqlitejournal.Store,
	publisher *publication.Publisher, articleStatus func(context.Context, string) (publication.ArticleStatus, error),
) error {
	var result any
	var err error
	switch cmd.name {
	case "show-part":
		text, err := store.PartText(ctx, cmd.id, cmd.part)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(out, text)
		return err
	case "mark-sent":
		err = store.Reconcile(ctx, cmd.id, cmd.part, &cmd.messageID)
	case "mark-absent":
		err = store.Reconcile(ctx, cmd.id, cmd.part, nil)
	case "resume":
		result, err = publisher.Resume(ctx, cmd.id)
	case "confirm-article", "confirm-announcement", "confirm-absent":
		err = store.ReconcileArticle(ctx, cmd.id, cmd.stage, cmd.outcome)
	}
	if err != nil {
		return err
	}
	if cmd.name != "resume" {
		result, err = store.Status(ctx, cmd.id)
		if errors.Is(err, publication.Code("publication_not_found")) {
			result, err = articleStatus(ctx, cmd.id)
		}
		if err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
