package webreader

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
)

// Run the test binary as a worker so the Go suite needs neither Node nor a browser.
func TestWorkerProcess(t *testing.T) {
	if os.Getenv("TEST_WEB_READER") != "yes" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req request
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(1)
		}
		switch req.Op {
		case "list":
			if req.Query == "fail" {
				fmt.Println(`{"error":"private data"}`)
				continue
			}
			if req.Query == "block" {
				time.Sleep(time.Second)
				continue
			}
			if req.Query == "disallowed" {
				fmt.Println(`{"result":{"sources":[{"source_id":"user:4"}]}}`)
				continue
			}
			if !req.Sources.Allows("channel:1") {
				os.Exit(1)
			}
			fmt.Println(`{"result":{"sources":[{"source_id":"channel:1","title":"Test","kind":"channel"}]}}`)
		case "history":
			if req.Start != 60 || req.End != 120 || req.Limit != 30 || req.SourceID != "channel:1" {
				os.Exit(1)
			}
			phone := "unexpected"
			if req.IncludeAuthorPhone {
				phone = "12025550123"
			}
			fmt.Printf(`{"result":{"source":{"source_id":"channel:1"},"messages":[{"message_id":88,"author_id":"user:42","author_name":"Анна","author_username":"anna_test","author_phone":%q,"text":"caption"}]}}`+"\n", phone)
		case "file":
			fmt.Println(`{"result":{"attachment":{"attachment_id":"photo:88","size_bytes":1048579},"data":"AQID"}}`)
		default:
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func mockReader(t *testing.T) *Reader {
	t.Helper()
	cfg := config.Reader{Browser: "msedge", Sources: config.SourceSet{"channel:1": true}}
	db := filepath.Join(t.TempDir(), "test.sqlite")
	r, closeReader, err := Start(cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeReader)
	if _, _, err := Start(cfg, db); err != publication.Code("telegram_reader_session_locked") {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerProcess$")
	cmd.Env = append(os.Environ(), "TEST_WEB_READER=yes")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.worker = &process{cmd: cmd, input: input, output: bufio.NewScanner(output)}
	return r
}

func TestWebReaderProtocolAndRestrictions(t *testing.T) {
	r := mockReader(t)
	ctx := t.Context()
	list, err := r.List(ctx, reader.ListInput{})
	if err != nil || len(list.Sources) != 1 {
		t.Fatal(list, err)
	}
	if _, err = r.List(ctx, reader.ListInput{Query: "disallowed"}); err != denied {
		t.Fatal(err)
	}
	in := reader.HistoryInput{SourceID: "channel:1", From: "1970-01-01T00:01:00Z", To: "1970-01-01T00:02:00Z"}
	page, err := r.History(ctx, in)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != 88 ||
		page.Messages[0].AuthorName != "Анна" || page.Messages[0].AuthorUsername != "anna_test" ||
		page.Messages[0].AuthorID != "user:42" || page.Messages[0].AuthorPhone != "" {
		t.Fatal(page, err)
	}
	in.IncludeAuthorPhone = true
	page, err = r.History(ctx, in)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].AuthorPhone != "12025550123" {
		t.Fatal(page, err)
	}
	in.SourceID = "chat:1"
	if _, err = r.History(ctx, in); err != denied {
		t.Fatal(err)
	}
	file := reader.FileInput{SourceID: "channel:1", MessageID: 88, AttachmentID: "photo:88", Offset: reader.ChunkSize}
	chunk, err := r.Download(ctx, file)
	if err != nil || string(chunk.Data) != "\x01\x02\x03" || chunk.NextOffset != 0 {
		t.Fatal(chunk, err)
	}
	file.AttachmentID = "photo:89"
	if _, err = r.Download(ctx, file); err != publication.Code("telegram_attachment_unavailable") {
		t.Fatal(err)
	}
	file.SourceID = "user:1"
	if _, err = r.Download(ctx, file); err != denied {
		t.Fatal(err)
	}
	if _, err = r.List(ctx, reader.ListInput{Query: "fail"}); err != unavailable || r.worker != nil {
		t.Fatal("unsafe error", err)
	}
}

func TestCancelStopsBrowserBeforeReuse(t *testing.T) {
	r := mockReader(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := r.List(ctx, reader.ListInput{Query: "block"}); err != unavailable || r.worker != nil {
		t.Fatal(err)
	}
}
