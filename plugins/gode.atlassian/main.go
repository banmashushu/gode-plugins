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

	plugin := NewAtlassianPlugin()
	srv := godeplugin.NewServer(os.Stdout, plugin)
	if err := srv.RegisterSurface(jiraWorkspacePanelID, plugin, godeplugin.SurfaceOptions{
		Panel:   true,
		Native:  true,
		Widgets: true,
		WebView: true,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "gode-plugin-atlassian failed to register jira workspace panel: %v\n", err)
		os.Exit(1)
	}
	if err := srv.RegisterSurface(workloadPanelID, plugin, godeplugin.SurfaceOptions{
		Panel:   true,
		Native:  true,
		Widgets: true,
		Canvas:  true,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "gode-plugin-atlassian failed to register workload panel: %v\n", err)
		os.Exit(1)
	}
	if err := srv.Serve(ctx, os.Stdin); err != nil {
		fmt.Fprintf(os.Stderr, "gode-plugin-atlassian exited with error: %v\n", err)
		os.Exit(1)
	}
}
