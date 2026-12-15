package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/maksimsurmach/luxmed-watcher/internal/app"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "ctl":
			os.Exit(app.RunCLI(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		case "-h", "--help", "help":
			os.Exit(app.RunCLI(nil, os.Stdin, os.Stdout, os.Stderr))
		default:
			slog.Error("unknown command, run luxmed-watcher --help")
			os.Exit(2)
		}
	}
	cfg, err := app.LoadConfig()
	if err != nil {
		slog.Error("load config failed", "err", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	if err := app.New(cfg, logger).Run(context.Background()); err != nil {
		logger.Error("app stopped", "err", err)
		os.Exit(1)
	}
}
