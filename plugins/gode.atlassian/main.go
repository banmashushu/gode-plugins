package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := godeplugin.ServeStdio(ctx, NewAtlassianPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "gode-plugin-atlassian exited with error: %v\n", err)
		os.Exit(1)
	}
}
