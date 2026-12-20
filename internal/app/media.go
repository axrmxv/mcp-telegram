package app

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
)

// Keep the operator's export directory separate from the journal, its WAL,
// browser profiles and the working directory's environment and VCS files.
func safeMediaRoot(root, db string) bool {
	if root == "" {
		return true
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(real) {
		return false
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return false
	}
	for _, name := range []string{filepath.Dir(db), ".env", ".git", ".local", "secrets", "web-reader/node_modules"} {
		path, err := filepath.Abs(name)
		if err != nil {
			return false
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
		if rel, e := filepath.Rel(real, path); e == nil && filepath.IsLocal(rel) {
			return false
		}
		if rel, e := filepath.Rel(path, real); e == nil && filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}

type stream struct {
	account string
	ctx     context.Context
	src     *reader.Service
	file    reader.FileInput
	data    []byte
	done    bool
}

func mediaReader(src *reader.Service) func(context.Context, string) (io.ReadCloser, error) {
	return func(ctx context.Context, uri string) (io.ReadCloser, error) {
		file, e := reader.ParseResource(uri)
		if e != nil || file.Offset != 0 {
			return nil, publication.Code("invalid_telegram_file_request")
		}
		return &stream{ctx: ctx, src: src, file: file}, nil
	}
}
func (s *stream) Read(dst []byte) (int, error) {
	if len(s.data) == 0 {
		if s.done {
			return 0, io.EOF
		}
		chunk, e := s.src.Download(s.ctx, s.file)
		if e != nil {
			return 0, e
		}
		if chunk.AccountID == "" || (s.account != "" && chunk.AccountID != s.account) {
			return 0, publication.Code("reader_media_unavailable")
		}
		s.account = chunk.AccountID
		s.data = chunk.Data
		s.file.Offset = chunk.NextOffset
		s.done = chunk.NextOffset == 0
	}
	n := copy(dst, s.data)
	s.data = s.data[n:]
	return n, nil
}
func (s *stream) Close() error { s.data = nil; s.done = true; return nil }
