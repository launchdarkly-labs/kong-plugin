package plugin

import (
	"context"
	"log/slog"
	"os"

	"github.com/Kong/go-pdk"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"

	"kong-plugin-launchdarkly-ai/internal/ldclient"
	"kong-plugin-launchdarkly-ai/internal/ldctx"
	"kong-plugin-launchdarkly-ai/internal/shadow"
	"kong-plugin-launchdarkly-ai/internal/tracking"
)

// kongAPI is the slice of the Kong PDK the plugin uses. pdkAdapter implements
// it over a live PDK; tests use a fake.
type kongAPI interface {
	Header(name string) string
	RawBody() ([]byte, error)
	Consumer() *ldctx.Consumer
	SetUpstreamBody(body []byte) error
	SetUpstreamHeader(name, value string) error
	ClearUpstreamHeader(name string) error
	PathWithQuery() string
	Host() string
	Scheme() string
	Port() int
	SetShared(key, value string) error
	Shared(key string) (string, error)
	Exit(status int, body []byte)
	Serialize() (string, error)
	Info(args ...any)
	Warn(args ...any)
	Err(args ...any)
}

// deps are the process-level collaborators, swappable in tests.
type deps struct {
	ready    func() bool
	evaluate func(ctx context.Context, key string, c ldcontext.Context) (shadow.EvalResult, error)
	sink     tracking.Sink
	span     tracking.SpanSink
	store    *shadow.Store
	shadows  *shadow.Runner
}

var (
	defaultShadowStore  = shadow.NewStore()
	defaultShadowRunner = shadow.NewRunner(nil)
)

func defaultDeps() deps {
	return deps{
		ready:    ldclient.Ready,
		evaluate: shadow.Evaluate,
		sink:     tracking.DefaultSink,
		span:     tracking.DefaultSpanSink,
		store:    defaultShadowStore,
		shadows:  defaultShadowRunner,
	}
}

type pdkAdapter struct{ k *pdk.PDK }

func (a pdkAdapter) Header(name string) string {
	v, _ := a.k.Request.GetHeader(name)
	return v
}
func (a pdkAdapter) RawBody() ([]byte, error) { return a.k.Request.GetRawBody() }
func (a pdkAdapter) Consumer() *ldctx.Consumer {
	c, err := a.k.Client.GetConsumer()
	if err != nil || c.Id == "" {
		return nil
	}
	return &ldctx.Consumer{ID: c.Id, Username: c.Username, CustomID: c.CustomId, Tags: c.Tags}
}
func (a pdkAdapter) SetUpstreamBody(b []byte) error { return a.k.ServiceRequest.SetRawBody(string(b)) }
func (a pdkAdapter) SetUpstreamHeader(n, v string) error {
	return a.k.ServiceRequest.SetHeader(n, v)
}
func (a pdkAdapter) ClearUpstreamHeader(n string) error {
	return a.k.ServiceRequest.ClearHeader(n)
}
func (a pdkAdapter) PathWithQuery() string {
	v, _ := a.k.Request.GetPathWithQuery()
	return v
}
func (a pdkAdapter) Host() string {
	v, _ := a.k.Request.GetHost()
	return v
}
func (a pdkAdapter) Scheme() string {
	v, _ := a.k.Request.GetScheme()
	return v
}
func (a pdkAdapter) Port() int {
	v, _ := a.k.Request.GetPort()
	return v
}
func (a pdkAdapter) SetShared(k, v string) error     { return a.k.Ctx.SetShared(k, v) }
func (a pdkAdapter) Shared(k string) (string, error) { return a.k.Ctx.GetSharedString(k) }
func (a pdkAdapter) Exit(status int, body []byte) {
	a.k.Response.Exit(status, body, map[string][]string{"Content-Type": {"application/json"}})
}
func (a pdkAdapter) Serialize() (string, error) { return a.k.Log.Serialize() }
func (a pdkAdapter) Info(args ...any)           { _ = a.k.Log.Info(args...) }
func (a pdkAdapter) Warn(args ...any)           { _ = a.k.Log.Warn(args...) }
func (a pdkAdapter) Err(args ...any)            { _ = a.k.Log.Err(args...) }

// slogger is the SDK logger. The plugin server's stderr ends up in Kong's
// error log, so it is the right place for client lifecycle messages.
func slogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, nil)).With("plugin", "launchdarkly-ai-config")
}
