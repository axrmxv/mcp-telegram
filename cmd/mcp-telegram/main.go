package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"mcp-telegram/internal/app"
	"mcp-telegram/internal/publication"
)

func main() {
	// Return through run before os.Exit so signal resources are also released.
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, publication.SafeError(err))
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.Run(ctx, os.Args[1:], os.Stdout)
}
