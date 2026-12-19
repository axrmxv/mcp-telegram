package app

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"mcp-telegram/internal/config"
	"mcp-telegram/internal/reader"
)

type chunkDriver struct {
	reader.Driver
	changed bool
}

func (d chunkDriver) Download(ctx context.Context, in reader.FileInput) (reader.Chunk, error) {
	part := reader.Chunk{AccountID: "a", Offset: in.Offset, Attachment: reader.Attachment{ID: in.AttachmentID, Size: reader.ChunkSize + 2}}
	if in.Offset == 0 {
		part.Data = make([]byte, reader.ChunkSize)
		part.NextOffset = reader.ChunkSize
	} else {
		part.Data = []byte("ok")
		if d.changed {
			part.AccountID = "b"
		}
	}
	return part, nil
}
func TestReaderTransfer(t *testing.T) {
	for _, changed := range []bool{false, true} {
		svc := reader.NewService(chunkDriver{changed: changed}, config.Reader{Sources: config.SourceSet{"chat:99": true}})
		stream, e := mediaReader(svc)(t.Context(), "telegram-media://attachment/chat:99/17/document:25")
		if e != nil {
			t.Fatal(e)
		}
		n, e := io.Copy(io.Discard, stream)
		stream.Close()
		if changed && e == nil || !changed && (n != reader.ChunkSize+2 || e != nil) {
			t.Fatal(n, e)
		}
	}
}
func TestMediaRootIsSeparate(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "data", "db")
	if !safeMediaRoot("", db) || safeMediaRoot(root, db) || !safeMediaRoot(t.TempDir(), db) {
		t.Fatal("unexpected media root isolation")
	}
}
