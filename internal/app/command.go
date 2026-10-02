package app

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

const usage = "mcp-telegram [healthcheck | admin COMMAND ID [--part N] [--message-id N] [--confirmed]]\n" +
	"Commands: status, show-part, mark-sent, mark-absent, resume. Flags follow ID."

type command struct {
	name      string
	id        string
	part      int
	messageID int64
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
		}
	}
	if len(args) < 3 || args[0] != "admin" {
		return command{}, publication.Code("invalid_arguments")
	}
	cmd := command{name: args[1], id: args[2]}
	switch cmd.name {
	case "status", "show-part", "mark-sent", "mark-absent", "resume":
	default:
		return command{}, publication.Code("unknown_command")
	}
	if !publication.ValidID(cmd.id) {
		return command{}, publication.Code("invalid_publication_id")
	}
	flags := flag.NewFlagSet("admin", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.IntVar(&cmd.part, "part", 0, "")
	flags.Int64Var(&cmd.messageID, "message-id", 0, "")
	confirmed := flags.Bool("confirmed", false, "")
	if flags.Parse(args[3:]) != nil || flags.NArg() != 0 {
		return command{}, publication.Code("invalid_arguments")
	}
	if cmd.name != "status" && cmd.name != "show-part" && !*confirmed {
		return command{}, publication.Code("operator_confirmation_required")
	}
	if (cmd.name == "show-part" || cmd.name == "mark-sent" || cmd.name == "mark-absent") && cmd.part <= 0 {
		return command{}, publication.Code("positive_part_required")
	}
	if cmd.name == "mark-sent" && cmd.messageID <= 0 {
		return command{}, publication.Code("positive_message_id_required")
	}
	return cmd, nil
}

func runAdmin(ctx context.Context, cmd command, out io.Writer, store *sqlitejournal.Store, publisher *publication.Publisher) error {
	var result publication.Snapshot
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
	}
	if err != nil {
		return err
	}
	if cmd.name != "resume" {
		result, err = store.Status(ctx, cmd.id)
		if err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
