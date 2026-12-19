package voice_test

import (
	"context"
	"io"
	"mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/reader"
	"mcp-telegram/internal/sqlitejournal"
	"mcp-telegram/internal/voice"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

type source struct {
	account string
	file    reader.Attachment
	deny    bool
}

func (s *source) Get(context.Context, reader.GetInput) (reader.Message, error) {
	if s.deny {
		return reader.Message{}, publication.Code("revoked")
	}
	return reader.Message{ID: 5, AccountID: s.account, Attachment: &s.file}, nil
}
func (s *source) Download(context.Context, reader.FileInput) (reader.Chunk, error) {
	return reader.Chunk{AccountID: s.account, Attachment: s.file, Data: []byte("abc")}, nil
}
func TestVoiceConsentAndCache(t *testing.T) {
	ctx := t.Context()
	store, err := sqlitejournal.Open(ctx, filepath.Join(t.TempDir(), "test.db"), "-100123")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _, e := r.FormFile("file")
		if e != nil {
			t.Error(e)
			return
		}
		defer f.Close()
		b, e := io.ReadAll(f)
		if e != nil || string(b) != "abc" || r.FormValue("language") != "ru" || r.FormValue("model") != "test" || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("wrong transcription request")
		}
		io.WriteString(w, `{"text":"example"}`)
	}))
	defer server.Close()
	src := &source{account: "one", file: reader.Attachment{ID: "document:3", Size: 3, Subtype: "voice"}}
	svc := voice.Service{Cache: store, Source: src, Client: server.Client(), Options: config.Options{VoiceModel: "test", VoiceEndpoint: server.URL, VoiceKey: "synthetic", VoiceCallsPerHour: 2, VoiceMaxBytes: 3, VoiceRetentionHours: 1}}
	in := voice.Input{SourceID: "chat:1", MessageID: 5, AttachmentID: src.file.ID, Language: "ru"}
	if _, e := svc.Transcribe(ctx, in); e == nil {
		t.Fatal("disabled")
	}
	svc.Options.VoiceEnabled = true
	for _, cached := range []bool{false, true} {
		r, e := svc.Transcribe(ctx, in)
		if e != nil || r.Cached != cached || r.Text != "example" {
			t.Fatal(e, r)
		}
	}
	src.deny = true
	if _, e := svc.Transcribe(ctx, in); e == nil {
		t.Fatal("revoked access")
	}
	src.deny = false
	src.file.ID = "document:4"
	if _, e := svc.Transcribe(ctx, in); e == nil {
		t.Fatal("changed file")
	}
	src.file.ID = in.AttachmentID
	src.account = "two"
	if r, e := svc.Transcribe(ctx, in); e != nil || r.Cached {
		t.Fatal("account", e)
	}
	if e := store.PurgeTranscripts(ctx, 0); e != nil {
		t.Fatal(e)
	}
	if _, e := svc.Transcribe(ctx, in); e != publication.Code("transcription_quota_exceeded") {
		t.Fatal(e)
	}
}
