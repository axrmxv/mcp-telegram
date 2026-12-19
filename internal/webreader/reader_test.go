package webreader

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
				continue
			}
			if req.Query == "hang" {
				fmt.Println(`{"result":{"sources":[]}}`)
				time.Sleep(time.Minute)
				os.Exit(1)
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

func mockReader(t *testing.T) (*Reader, func()) {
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
	r.worker = &process{cmd: cmd, input: input, stdout: output, output: bufio.NewScanner(output)}
	return r, closeReader
}

func TestWebReaderProtocolAndRestrictions(t *testing.T) {
	r, _ := mockReader(t)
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

// Hold the scanner in Read after the worker has exited on EOF.
type delayedReader struct {
	io.Reader
	started, eof, release chan struct{}
}

func (d *delayedReader) Read(b []byte) (int, error) {
	close(d.started)
	n, err := d.Reader.Read(b)
	close(d.eof)
	<-d.release
	return n, err
}

func TestCancelWaitsForExchangeBeforeReapingWorker(t *testing.T) {
	r, _ := mockReader(t)
	p := r.worker
	d := &delayedReader{Reader: p.stdout, started: make(chan struct{}), eof: make(chan struct{}), release: make(chan struct{})}
	p.output = bufio.NewScanner(d)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.List(ctx, reader.ListInput{Query: "block"})
		done <- err
	}()
	<-d.started
	cancel()
	<-d.eof
	select {
	case <-done:
		close(d.release)
		t.Fatal("returned before the reader finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(d.release)
	if err := <-done; err != unavailable || r.worker != nil || p.cmd.ProcessState == nil {
		t.Fatal(err)
	}
}

type notifyWriter struct {
	io.WriteCloser
	started chan struct{}
}

func (w notifyWriter) Write(b []byte) (int, error) {
	close(w.started)
	return w.WriteCloser.Write(b)
}

func TestShutdownInterruptsBlockedWorkerPipes(t *testing.T) {
	for name, query := range map[string]string{"read": "read", "write": strings.Repeat("x", 1<<20)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, stop := mockReader(t)
			if _, err := r.List(t.Context(), reader.ListInput{Query: "hang"}); err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			r.worker.input = notifyWriter{r.worker.input, started}
			done := make(chan error, 1)
			go func() {
				_, err := r.List(t.Context(), reader.ListInput{Query: query})
				done <- err
			}()
			<-started
			go stop()
			select {
			case err := <-done:
				if err != unavailable || r.worker != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown blocked on worker pipe")
			}
		})
	}
}
