// Command orbit mantiene las conexiones del chat de Jalo.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jalocompany/orbit/internal/core/settings"
	"github.com/jalocompany/orbit/internal/server"
)

// Identidad del build:
//
//	go build -ldflags "-X main.version=$VERSION -X main.commit=$SHA"
var (
	version = "dev"
	commit  = "none"
)

func main() {
	initLogger("info")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg, err := settings.Load()
	if err != nil {
		slog.ErrorContext(ctx, "settings not loaded", "error", err)
		os.Exit(1)
	}
	initLogger(cfg.LOG_LEVEL)
	slog.InfoContext(ctx, "orbit starting", "commit", commit, "env", cfg.ENVIRONMENT)
	if err := server.Run(ctx, cfg); err != nil {
		slog.ErrorContext(ctx, "orbit stopped", "error", err)
		os.Exit(1)
	}
	slog.InfoContext(ctx, "orbit stopped")
}

func initLogger(level string) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		l = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l})).With("app", "orbit", "version", version))
}
