package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app"
)

var version = "unknown"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	err := app.NewCommand(version).ExecuteContext(ctx)
	stop()

	if err != nil {
		os.Exit(1)
	}
}
