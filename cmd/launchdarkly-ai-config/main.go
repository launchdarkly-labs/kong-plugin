// Command launchdarkly-ai-config is a Kong Gateway Go plugin server that
// applies LaunchDarkly AI Configs to LLM requests and reports their metrics.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Kong/go-pdk/server"

	"kong-plugin-launchdarkly-ai/internal/ldclient"
	"kong-plugin-launchdarkly-ai/internal/plugin"
)

func main() {
	if !isQuery(os.Args[1:]) {
		plugin.StartLaunchDarkly()
	}
	// Flush queued LaunchDarkly events when Kong stops the plugin server.
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = ldclient.Shutdown(ctx)
		cancel()
		os.Exit(0)
	}()

	if err := server.StartServer(plugin.New, plugin.Version, plugin.Priority); err != nil {
		os.Stderr.WriteString("launchdarkly-ai-config: " + err.Error() + "\n")
		os.Exit(1)
	}
}

// isQuery reports whether Kong is only asking for plugin info (`-dump`) or
// help, in which case the process must not open a LaunchDarkly connection.
func isQuery(args []string) bool {
	for _, a := range args {
		switch a {
		case "-dump", "--dump", "-help", "--help", "-h":
			return true
		}
	}
	return false
}
