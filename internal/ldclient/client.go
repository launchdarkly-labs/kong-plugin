// Package ldclient owns the process-wide LaunchDarkly AI client.
//
// Kong runs a Go plugin as one long-lived pluginserver process per data-plane
// node, and aiserver keeps one client per process, so this package starts it
// once, in the background, so a slow LaunchDarkly connection never blocks
// proxy traffic. Configuration comes from the environment, using go-ai-sdk's
// own variable names:
//
//	LD_SDK_KEY                                  server-side SDK key (required)
//	LD_BASE_URI, LD_STREAM_URI, LD_EVENTS_URI   e.g. a LaunchDarkly Relay Proxy
//	LD_INIT_TIMEOUT                             e.g. "10s" (default 10s)
//	LD_DATA_FILE                                local development only: read flags
//	                                            from a JSON file and log metric
//	                                            events instead of sending them
package ldclient

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	ld "github.com/launchdarkly/go-server-sdk/v7"
	"github.com/launchdarkly/go-server-sdk/v7/ldcomponents"
	"github.com/launchdarkly/go-server-sdk/v7/ldfiledata"
)

var once sync.Once

// Start initializes the client in the background, retrying with backoff until
// it succeeds. Safe to call many times.
func Start(logger *slog.Logger) {
	once.Do(func() { go run(logger) })
}

func run(logger *slog.Logger) {
	aiserver.SetLogger(logger)
	// The plugin only reads configs and sends metrics; it never asks the SDK to
	// call a model, but keep prompt capture off regardless.
	_ = aiserver.Configure(aiserver.SDKOptions{CaptureContent: aiserver.CaptureOff})

	if path := os.Getenv("LD_DATA_FILE"); path != "" {
		if err := startFromFile(path, logger); err != nil {
			logger.Error("LD_DATA_FILE could not be loaded", "path", path, "error", err)
		}
		return
	}
	if os.Getenv("LD_SDK_KEY") == "" {
		logger.Error("LD_SDK_KEY is not set; launchdarkly-ai-config will apply on_error to every request")
		return
	}
	wait := 10 * time.Second
	if d, err := time.ParseDuration(os.Getenv("LD_INIT_TIMEOUT")); err == nil && d > 0 {
		wait = d
	}
	backoff := time.Second
	for {
		_, err := aiserver.InitClient(context.Background(), aiserver.InitOptions{WaitFor: wait})
		if err == nil {
			logger.Info("LaunchDarkly AI client initialized")
			return
		}
		logger.Error("LaunchDarkly client initialization failed; retrying", "error", err, "retry_in", backoff)
		time.Sleep(backoff)
		backoff = min(backoff*2, time.Minute)
	}
}

// Ready reports whether a client is installed. Before that, the plugin applies
// its on_error policy instead of letting InspectConfig block a request on init.
func Ready() bool {
	_, err := aiserver.GetClient()
	return err == nil
}

// Shutdown flushes pending events and closes the client.
func Shutdown(ctx context.Context) error {
	return aiserver.Shutdown(ctx)
}

// startFromFile installs an offline client fed by a LaunchDarkly flag data
// file (see dev/flags.json). Nothing is sent to LaunchDarkly; metric events
// are written to the log so the gateway's tracking can be checked locally.
func startFromFile(path string, logger *slog.Logger) error {
	c, err := ld.MakeCustomClient("offline-dev", ld.Config{
		DataSource: ldfiledata.DataSource().FilePaths(path),
		Events:     ldcomponents.NoEvents(),
	}, 5*time.Second)
	if err != nil {
		return err
	}
	_, err = aiserver.InitWithClient(context.Background(), loggingClient{c, logger}, aiserver.InitOptions{
		SDKKey: "offline-dev",
		// No real project to send traces to; use a local collector if one is set.
		OTLPEndpoint: orDefault(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "http://127.0.0.1:4318"),
	})
	if err == nil {
		logger.Warn("LaunchDarkly running OFFLINE from LD_DATA_FILE; metrics are logged, not sent", "path", path)
	}
	return err
}

type loggingClient struct {
	*ld.LDClient
	logger *slog.Logger
}

func (l loggingClient) TrackMetric(key string, c ldcontext.Context, metric float64, data ldvalue.Value) error {
	l.logger.Info("ld metric", "event", key, "value", metric, "context", c.String(), "data", data.JSONString())
	return nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
