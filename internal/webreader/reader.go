// Package webreader owns a dedicated Telegram Web browser and a private
// request/response pipe. No browser control port is exposed.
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
	"sync"
	"time"

	"github.com/gofrs/flock"

	"mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
)

const (
	unavailable = publication.Code("telegram_reader_unavailable")
	setup       = publication.Code("telegram_web_setup_required")
	denied      = publication.Code("telegram_source_unavailable")
)

type Reader struct {
	allowed          config.SourceSet
	browser, profile string
	gate             chan struct{}
	lock             *flock.Flock
	worker           *process
	closing          chan struct{}
}

type process struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	stdout io.ReadCloser
	output *bufio.Scanner
}

// Start only reserves the profile. A browser starts on the first read.
func Start(c config.Reader, database string) (*Reader, func(), error) {
	if len(c.Sources) == 0 {
		return nil, nil, publication.Code("telegram_reader_disabled")
	}
	if c.Browser != "msedge" && c.Browser != "chrome" {
		return nil, nil, setup
	}
	dir, err := filepath.Abs(filepath.Join(filepath.Dir(database), "reader", "telegram-web-profile", c.Browser))
	if err != nil || os.MkdirAll(dir, 0700) != nil {
		return nil, nil, setup
	}
	lock := flock.New(dir + ".lock")
	if ok, err := lock.TryLock(); err != nil || !ok {
		return nil, nil, publication.Code("telegram_reader_session_locked")
	}
	r := &Reader{allowed: c.Sources, browser: c.Browser, profile: dir, gate: make(chan struct{}, 1), lock: lock, closing: make(chan struct{})}
	return r, sync.OnceFunc(r.close), nil
}

func (r *Reader) close() {
	close(r.closing)
	r.gate <- struct{}{}
	defer func() { <-r.gate }()
	r.stop(nil)
	_ = r.lock.Close()
}

func (r *Reader) stop(pending <-chan response) {
	p := r.worker
	if p == nil {
		return
	}
	r.worker = nil
	// EOF normally closes the persistent browser context and flushes its profile.
	// Arm the fallback before Close, which may wait for a blocked write. Close
	// the read end too if a descendant has kept the output pipe open.
	timer := time.AfterFunc(5*time.Second, func() {
		_ = p.cmd.Process.Kill()
		_ = p.stdout.Close()
	})
	defer timer.Stop()
	_ = p.input.Close()
	if pending != nil {
		// StdoutPipe must not be in use when Wait closes the process pipes.
		<-pending
	}
	_ = p.cmd.Wait()
}

func (r *Reader) launch(login bool) error {
	args := []string{filepath.Join("web-reader", "worker.mjs"), r.browser, r.profile}
	if login {
		args = append(args, "login")
	}
	if _, err := os.Stat(args[0]); err != nil {
		return setup
	}
	cmd := exec.Command("node", args...)
	// Neither the browser nor Node needs the publication, MCP or model secrets.
	cmd.Env = []string{}
	for _, key := range []string{
		"PATH", "HOME", "TMP", "TEMP", "TMPDIR", "SystemRoot", "USERPROFILE",
		"LOCALAPPDATA", "APPDATA", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
		"DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "WAYLAND_DISPLAY", "LANG", "DBUS_SESSION_BUS_ADDRESS",
	} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return setup
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return setup
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		output.Close()
		return setup
	}
	scanner := bufio.NewScanner(output)
	scanner.Buffer(nil, 4<<20)
	r.worker = &process{cmd: cmd, input: input, stdout: output, output: scanner}
	return nil
}

type request struct {
	Op                 string            `json:"op"`
	Sources            config.SourceSet  `json:"sources,omitempty"`
	Query              string            `json:"query,omitempty"`
	SourceID           string            `json:"source_id,omitempty"`
	Start              int64             `json:"start"`
	End                int64             `json:"end"`
	BeforeID           int               `json:"before_id"`
	Limit              int               `json:"limit"`
	IncludeAuthorPhone bool              `json:"include_author_phone,omitempty"`
	File               *reader.FileInput `json:"file,omitempty"`
	ChunkSize          int               `json:"chunk_size,omitempty"`
}

type response struct {
	Error  publication.Code `json:"error"`
	Result json.RawMessage  `json:"result"`
}

func (p *process) exchange(req request) (res response) {
	if json.NewEncoder(p.input).Encode(req) != nil || !p.output.Scan() || json.Unmarshal(p.output.Bytes(), &res) != nil {
		return response{Error: unavailable}
	}
	return res
}

func (r *Reader) call(ctx context.Context, req request, out any) error {
	timeout := 90 * time.Second
	if req.Op == "login" {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return unavailable
	case <-r.closing:
		return unavailable
	case r.gate <- struct{}{}:
	}
	defer func() { <-r.gate }()
	select {
	case <-r.closing:
		return unavailable
	default:
	}
	if ctx.Err() != nil {
		return unavailable
	}
	if req.Op == "list" {
		req.Sources = r.allowed
	}
	if r.worker == nil {
		if err := r.launch(req.Op == "login"); err != nil {
			return err
		}
	}
	p := r.worker
	done := make(chan response, 1)
	go func() { done <- p.exchange(req) }()
	select {
	case <-ctx.Done():
		r.stop(done)
		return unavailable
	case <-r.closing:
		r.stop(done)
		return unavailable
	case res := <-done:
		// Never expose arbitrary child errors or Playwright logs to MCP.
		switch res.Error {
		case "":
			if len(res.Result) > 0 && json.Unmarshal(res.Result, out) == nil {
				return nil
			}
		case denied, "telegram_attachment_unavailable", "telegram_reader_rate_limited":
			return res.Error
		case "telegram_reader_login_required", "telegram_web_setup_required", "telegram_web_incompatible", "telegram_web_login_cancelled":
			r.stop(nil)
			return res.Error
		}
		r.stop(nil)
		return unavailable
	}
}

func Login(ctx context.Context, c config.Reader, database string, out io.Writer) error {
	r, stop, err := Start(c, database)
	if err != nil {
		return err
	}
	defer stop()
	fmt.Fprintln(out, "Scan the QR code in Telegram Web using Settings > Devices > Link Desktop Device. Complete any password prompt in that window.")
	var ok bool
	if err := r.call(ctx, request{Op: "login"}, &ok); err != nil {
		return err
	}
	if !ok {
		return unavailable
	}
	_, err = fmt.Fprintln(out, "Telegram Web signed in.")
	return err
}

func (r *Reader) List(ctx context.Context, in reader.ListInput) (reader.Sources, error) {
	var result reader.Sources
	if err := r.call(ctx, request{Op: "list", Query: in.Query}, &result); err != nil {
		return reader.Sources{}, err
	}
	for _, s := range result.Sources {
		if !r.allowed.Allows(s.ID) {
			return reader.Sources{}, denied
		}
	}
	return result, nil
}

func (r *Reader) History(ctx context.Context, in reader.HistoryInput) (reader.Page, error) {
	if !r.allowed.Allows(in.SourceID) {
		return reader.Page{}, denied
	}
	start, end, err := in.Period()
	if err != nil {
		return reader.Page{}, err
	}
	var page reader.Page
	req := request{
		Op: "history", SourceID: in.SourceID, Start: start, End: end,
		BeforeID: in.BeforeID, Limit: in.Limit, IncludeAuthorPhone: in.IncludeAuthorPhone,
	}
	if err = r.call(ctx, req, &page); err != nil {
		return reader.Page{}, err
	}
	if page.Source.ID != in.SourceID {
		return reader.Page{}, denied
	}
	if !in.IncludeAuthorPhone {
		for i := range page.Messages {
			page.Messages[i].AuthorPhone = ""
		}
	}
	return page, nil
}

func (r *Reader) Download(ctx context.Context, in reader.FileInput) (reader.Chunk, error) {
	if !r.allowed.Allows(in.SourceID) {
		return reader.Chunk{}, denied
	}
	if err := in.Validate(); err != nil {
		return reader.Chunk{}, err
	}
	var part struct {
		Attachment reader.Attachment `json:"attachment"`
		Data       []byte            `json:"data"`
	}
	req := request{Op: "file", SourceID: in.SourceID, File: &in, ChunkSize: reader.ChunkSize}
	if err := r.call(ctx, req, &part); err != nil {
		return reader.Chunk{}, err
	}
	remaining := part.Attachment.Size - in.Offset
	if part.Attachment.ID != in.AttachmentID || remaining <= 0 || int64(len(part.Data)) != min(remaining, reader.ChunkSize) {
		return reader.Chunk{}, publication.Code("telegram_attachment_unavailable")
	}
	chunk := reader.Chunk{Attachment: part.Attachment, Data: part.Data, Offset: in.Offset}
	if remaining > reader.ChunkSize {
		chunk.NextOffset = in.Offset + reader.ChunkSize
	}
	return chunk, nil
}
