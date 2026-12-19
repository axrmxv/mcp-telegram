// Package app assembles the adapters and owns their lifecycle.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/config"
	"mcp-telegram/internal/mcpserver"
	"mcp-telegram/internal/publication"
	"mcp-telegram/internal/sqlitejournal"
	"mcp-telegram/internal/telegram"
	"mcp-telegram/internal/telegraph"
	"mcp-telegram/internal/texteditor"
	"mcp-telegram/internal/webreader"
)

// Run executes one command. The caller owns signal handling and error reporting.
func Run(ctx context.Context, args []string, out io.Writer) error {
	cmd, err := parseCommand(args)
	if err != nil {
		return err
	}
	switch cmd.name {
	case "help":
		_, err := fmt.Fprintln(out, usage)
		return err
	case "healthcheck":
		return healthcheck(ctx)
	}
	c, err := config.Load()
	if err != nil {
		return publication.Code("invalid_configuration")
	}
	if cmd.name == "reader-login" {
		return webreader.Login(ctx, c.Reader, c.Database, out)
	}
	address := ":8000"
	if cmd.name == "serve-local" {
		address = "127.0.0.1:8085"
		cmd.name = "serve"
	}
	return runConfigured(ctx, cmd, out, c, address)
}

func runConfigured(ctx context.Context, cmd command, out io.Writer, c config.Config, address string) (err error) {
	store, err := sqlitejournal.Open(ctx, c.Database, c.Channel)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if err := store.Recover(ctx); err != nil {
		return err
	}
	client := newHTTPClient()
	defer client.CloseIdleConnections()
	sender := telegram.New(client, c.BotToken, c.Channel)
	publisher := publication.NewPublisher(store, sender, c.PublicationsPerHour)
	defer publisher.Close()
	var pages publication.PageCreator
	if c.TelegraphToken != "" {
		pages = telegraph.New(client, c.TelegraphToken)
	}
	articles := publication.NewArticlePublisher(store, pages, sender, c.Channel, c.PublicationsPerHour)
	services := &mcpserver.Publications{
		Digests:  publisher,
		Articles: articles,
	}
	var reviews *approval.Service
	if c.ApprovalRequired {
		reviews = approval.New(store, articles, telegram.NewReviewBot(client, c.BotToken, c.ReviewerID), c.ReviewerID, c.Channel)
		services.Articles = reviews
	}
	if cmd.name != "serve" {
		return runAdmin(ctx, cmd, out, store, publisher, services.Articles.ArticleStatus)
	}
	if reviews != nil && c.AIEditingEnabled {
		var models []approval.ModelOption
		for _, option := range c.AIModels {
			rewriter, err := texteditor.NewProvider(client, option)
			if err != nil {
				return err
			}
			models = append(models, approval.ModelOption{ID: option.ID, Label: option.Label, Rewriter: rewriter})
		}
		if err := reviews.SetModels(models, c.AIDefaultModel); err != nil {
			return err
		}
	}
	if len(c.Reader.Sources) != 0 {
		source, stop, err := webreader.Start(c.Reader, c.Database)
		if err != nil {
			return err
		}
		defer stop()
		services.Reader = source
	}
	handler := newMCPHandler(c, services, store.Ping, client)
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16384,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	if reviews != nil {
		reviewCtx, stopReview := context.WithCancel(ctx)
		reviewDone := make(chan struct{})
		go func() { defer close(reviewDone); reviews.Run(reviewCtx) }()
		defer func() { stopReview(); <-reviewDone }()
	}
	return serve(ctx, server, listener, publisher.Close)
}

func newMCPHandler(c config.Config, publications *mcpserver.Publications, health func(context.Context) error, client *http.Client) http.Handler {
	var verifier auth.TokenVerifier
	if c.AuthMode == config.AuthOAuth {
		verifier = mcpserver.NewVerifier(mcpserver.AuthConfig{
			Issuer: c.Issuer, JWKSURL: c.JWKSURL, ResourceURL: c.ResourceURL(), Subject: c.Subject,
		}, client).Verify
	}
	return mcpserver.Handler(mcpserver.Config{
		ApprovalRequired: c.ApprovalRequired,
		AuthMode:         c.AuthMode, BearerToken: c.BearerToken, Channel: c.Channel,
		BaseURL: c.BaseURL, Issuer: c.Issuer, Scope: c.Scope, CallsPerMinute: c.CallsPerMinute,
	}, publications, health, verifier)
}

func serve(ctx context.Context, server *http.Server, listener net.Listener, stopDeliveries func()) error {
	// Shutdown drains ordinary exits; Close also covers an unexpected Serve error.
	defer server.Close()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	// Stop accepting HTTP requests while the publisher records final outcomes.
	// Both must finish before the caller can release the journal.
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	deliveriesDone := make(chan struct{})
	go func() {
		defer close(deliveriesDone)
		stopDeliveries()
	}()
	err := server.Shutdown(shutdown)
	if err != nil {
		err = errors.Join(err, server.Close())
	}
	<-done
	<-deliveriesDone
	return err
}

func healthcheck(ctx context.Context) error {
	client := newHTTPClient()
	client.Timeout = 3 * time.Second
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8000/healthz", nil)
	if err != nil {
		return publication.Code("unhealthy")
	}
	resp, err := client.Do(req)
	if err != nil {
		return publication.Code("unhealthy")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return publication.Code("unhealthy")
	}
	return nil
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        2,
			IdleConnTimeout:     30 * time.Second,
		},
	}
}
