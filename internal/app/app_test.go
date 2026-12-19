package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		AuthMode: config.AuthOAuth,
		BotToken: "synthetic-token-for-local-tests", Channel: "-100123456", Database: filepath.Join(t.TempDir(), "publications.sqlite3"),
		BaseURL: "https://bridge.example.com", Issuer: "https://idp.example.com/", JWKSURL: "https://idp.example.com/jwks", Subject: "owner",
		Scope: "digest:publish", CallsPerMinute: 60, PublicationsPerHour: 6,
	}
}

func TestHelpDoesNotNeedConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "mark-sent") {
		t.Fatal(out.String(), err)
	}
}

func TestInvalidCommandDoesNotRecoverJournal(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	c := testConfig(t)
	s, err := sqlitejournal.Open(ctx, c.Database, c.Channel)
	if err != nil {
		t.Fatal(err)
	}
	d := publication.Digest{PublicationID: "interrupted", PublicationDate: "2026-10-02", Text: "Synthetic digest"}
	if _, err := s.Create(ctx, d, []string{d.Text}, 6); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPart(ctx, d.PublicationID, 1, publication.PartSending, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"TELEGRAM_BOT_TOKEN": c.BotToken, "TELEGRAM_CHANNEL_ID": c.Channel, "DATABASE_PATH": c.Database,
		"PUBLIC_BASE_URL": c.BaseURL, "OAUTH_ISSUER": c.Issuer, "OAUTH_JWKS_URL": c.JWKSURL, "OAUTH_ALLOWED_SUBJECT": c.Subject,
	} {
		t.Setenv(key, value)
	}
	for _, args := range [][]string{
		{"admin", "typo", "interrupted"},
		{"admin", "status", "interrupted", "--part", "1"},
		{"admin", "show-part", "interrupted", "--part", "1", "--confirmed"},
		{"admin", "mark-absent", "interrupted", "--part", "1", "--message-id", "123", "--confirmed"},
		{"admin", "resume", "interrupted", "--part", "1", "--confirmed"},
		{"admin", "resume", "interrupted"},
		{"admin", "mark-sent", "interrupted", "--part", "1", "--message-id", "0", "--confirmed"},
		{"admin", "show-part", "interrupted", "--part", "-1"},
	} {
		if err := Run(ctx, args, io.Discard); err == nil {
			t.Fatal("accepted invalid command", args)
		}
	}
	s, err = sqlitejournal.Open(ctx, c.Database, c.Channel)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	result, err := s.Status(ctx, d.PublicationID)
	if err != nil || result.Status != publication.Publishing || result.Parts[0].State != publication.PartSending {
		t.Fatal(result, err)
	}
}

func TestListenFailureReleasesJournal(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c := testConfig(t)
	ctx := context.Background()
	if err := runConfigured(ctx, command{name: "serve"}, io.Discard, c, listener.Addr().String()); err == nil {
		t.Fatal("expected occupied port")
	}
	s, err := sqlitejournal.Open(ctx, c.Database, c.Channel)
	if err != nil {
		t.Fatal("journal lock leaked", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServeDrainsRequestsAfterStoppingDeliveries(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, server, listener, func() { close(release) }) }()
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	requestDone := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				err = errors.New("request was not drained")
			}
		}
		requestDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not enter handler")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop")
	}
	if err := <-requestDone; err != nil {
		t.Fatal(err)
	}
}

func TestServeErrorClosesActiveConnections(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	entered, canceled := make(chan struct{}), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(canceled)
	})}
	t.Cleanup(func() { _ = server.Close(); _ = listener.Close() })
	done := make(chan error, 1)
	go func() { done <- serve(context.Background(), server, listener, func() {}) }()
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		resp, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	// Simulate the listening socket failing while another connection is active.
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("serve error lost")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not return")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("active handler leaked after listener failure")
	}
	<-requestDone
}
