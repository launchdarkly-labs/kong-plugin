package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	ld "github.com/launchdarkly/go-server-sdk/v7"
	"github.com/launchdarkly/go-server-sdk/v7/ldcomponents"
	"github.com/launchdarkly/go-server-sdk/v7/testhelpers/ldtestdata"

	"kong-plugin-launchdarkly-ai/internal/ldctx"
)

// fakeKong records what the plugin does to a request.
type fakeKong struct {
	headers      map[string]string
	body         string
	consumer     *ldctx.Consumer
	upBody       string
	upHeaders    map[string]string
	shared       map[string]string
	exitStatus   int
	exitBody     string
	serialized   string
	warns, errsL []string
}

func newFake(body string, headers map[string]string) *fakeKong {
	return &fakeKong{headers: headers, body: body, upHeaders: map[string]string{}, shared: map[string]string{}}
}

func (f *fakeKong) Header(n string) string              { return f.headers[n] }
func (f *fakeKong) RawBody() ([]byte, error)            { return []byte(f.body), nil }
func (f *fakeKong) Consumer() *ldctx.Consumer           { return f.consumer }
func (f *fakeKong) SetUpstreamBody(b []byte) error      { f.upBody = string(b); return nil }
func (f *fakeKong) SetUpstreamHeader(n, v string) error { f.upHeaders[n] = v; return nil }
func (f *fakeKong) SetShared(k, v string) error         { f.shared[k] = v; return nil }
func (f *fakeKong) Shared(k string) (string, error)     { return f.shared[k], nil }
func (f *fakeKong) Exit(s int, b []byte)                { f.exitStatus, f.exitBody = s, string(b) }
func (f *fakeKong) Serialize() (string, error)          { return f.serialized, nil }
func (f *fakeKong) Info(a ...any)                       {}
func (f *fakeKong) Warn(a ...any)                       { f.warns = append(f.warns, fmt.Sprint(a...)) }
func (f *fakeKong) Err(a ...any)                        { f.errsL = append(f.errsL, fmt.Sprint(a...)) }

type event struct {
	key    string
	ctx    ldcontext.Context
	data   ldvalue.Value
	metric float64
}

// recordingClient is a real LaunchDarkly client (fed by ldtestdata) that also
// records TrackMetric calls, installed with aiserver.InitWithClient so the
// test exercises the real InspectConfig and Track code paths.
type recordingClient struct {
	*ld.LDClient
	mu     sync.Mutex
	events []event
}

func (r *recordingClient) TrackMetric(key string, c ldcontext.Context, m float64, d ldvalue.Value) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event{key, c, d, m})
	return nil
}

func (r *recordingClient) byKey(prefix string) map[string]event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]event{}
	for _, e := range r.events {
		if strings.HasPrefix(e.key, prefix) {
			out[e.key] = e
		}
	}
	return out
}

const aiConfigJSON = `{
  "_ldMeta": {"enabled": true, "variationKey": "cheap-model", "version": 3, "mode": "completion"},
  "model": {"name": "gpt-5.4-mini", "parameters": {"temperature": 0.1, "maxTokens": 256}},
  "provider": {"name": "azure"},
  "messages": [{"role": "system", "content": "You help {{team}} with prior authorizations."}]
}`

var (
	setupOnce sync.Once
	rec       *recordingClient
	td        *ldtestdata.TestDataSource
)

func realLD(t *testing.T) *recordingClient {
	t.Helper()
	setupOnce.Do(func() {
		td = ldtestdata.DataSource()
		td.Update(td.Flag("gateway-llm").ValueForAll(ldvalue.Parse([]byte(aiConfigJSON))))
		td.Update(td.Flag("gateway-off").ValueForAll(ldvalue.Parse([]byte(`{"_ldMeta":{"enabled":false,"variationKey":"off","version":1}}`))))
		c, err := ld.MakeCustomClient("fake-key", ld.Config{DataSource: td, Events: ldcomponents.NoEvents()}, time.Second)
		if err != nil {
			panic(err)
		}
		rec = &recordingClient{LDClient: c}
		if _, err := aiserver.InitWithClient(context.Background(), rec, aiserver.InitOptions{SDKKey: "fake-key", OTLPEndpoint: "http://127.0.0.1:1"}); err != nil {
			panic(err)
		}
	})
	return rec
}

const chatBody = `{"model":"whatever","messages":[{"role":"user","content":"Is CPT 97110 covered?"}],"stream":true}`

func TestAccessAndLogEndToEnd(t *testing.T) {
	rc := realLD(t)
	cfg := Config{
		AIConfigKey:             "gateway-llm",
		UserKeyHeader:           "x-user-id",
		ContextAttributeHeaders: map[string]string{"x-agent-team": "team"},
		TemplateVariableHeaders: map[string]string{"x-agent-team": "team"},
		SetUpstreamHeaders:      true,
	}.withDefaults()

	k := newFake(chatBody, map[string]string{"x-user-id": "u-123", "x-agent-team": "PRM"})
	k.consumer = &ldctx.Consumer{ID: "consumer-uuid", Username: "prm-agent"}
	cfg.access(k, defaultDeps())

	if k.exitStatus != 0 {
		t.Fatalf("unexpected exit %d %s", k.exitStatus, k.exitBody)
	}
	var up map[string]any
	if err := json.Unmarshal([]byte(k.upBody), &up); err != nil {
		t.Fatalf("upstream body: %v (%q)", err, k.upBody)
	}
	msgs := up["messages"].([]any)
	if up["model"] != "gpt-5.4-mini" || up["temperature"] != 0.1 || up["max_tokens"] != 256.0 || len(msgs) != 2 || up["stream"] != true {
		t.Errorf("rewritten body = %s", k.upBody)
	}
	if got := msgs[0].(map[string]any)["content"]; got != "You help PRM with prior authorizations." {
		t.Errorf("system message = %q", got)
	}
	if k.upHeaders["x-ld-model"] != "gpt-5.4-mini" || k.upHeaders["x-ld-ai-variation"] != "cheap-model" || k.upHeaders["x-ld-ai-version"] != "3" {
		t.Errorf("upstream headers = %v", k.upHeaders)
	}

	// Log phase: Kong's analytics say 200 with usage.
	k.serialized = `{"response":{"status":200},"latencies":{"proxy":900},
	  "ai":{"proxy":{"usage":{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52},"meta":{"provider_name":"azure","llm_latency":875}}}}`
	cfg.log(k, defaultDeps())

	ev := rc.byKey("$ld:ai:")
	for key, want := range map[string]float64{
		"$ld:ai:duration:total": 875, "$ld:ai:generation:success": 1,
		"$ld:ai:tokens:total": 52, "$ld:ai:tokens:input": 40, "$ld:ai:tokens:output": 12,
	} {
		e, ok := ev[key]
		if !ok || e.metric != want {
			t.Errorf("%s = %+v (present %v), want %v", key, e.metric, ok, want)
			continue
		}
		if e.data.GetByKey("configKey").StringValue() != "gateway-llm" || e.data.GetByKey("variationKey").StringValue() != "cheap-model" ||
			e.data.GetByKey("version").IntValue() != 3 || e.data.GetByKey("modelName").StringValue() != "gpt-5.4-mini" {
			t.Errorf("%s data = %s", key, e.data.JSONString())
		}
		if !e.ctx.Multiple() || e.ctx.IndividualContextByKind("user").Key() != "u-123" || e.ctx.IndividualContextByKind("agent").Key() != "consumer-uuid" {
			t.Errorf("%s context = %v", key, e.ctx)
		}
	}
	if _, bad := ev["$ld:ai:generation:error"]; bad {
		t.Error("unexpected error event")
	}
}

func TestDisabledVariation(t *testing.T) {
	realLD(t)
	for _, tc := range []struct {
		policy     string
		wantStatus int
	}{{PolicyPassthrough, 0}, {PolicyBlock, 403}} {
		cfg := Config{AIConfigKey: "gateway-off", OnDisabled: tc.policy}.withDefaults()
		k := newFake(chatBody, nil)
		cfg.access(k, defaultDeps())
		if k.exitStatus != tc.wantStatus || k.upBody != "" || k.shared[SharedKey] != "" {
			t.Errorf("%s: exit=%d upBody=%q", tc.policy, k.exitStatus, k.upBody)
		}
	}
}

func TestUnknownConfigAndNotReady(t *testing.T) {
	realLD(t)
	cfg := Config{AIConfigKey: "does-not-exist", OnError: PolicyBlock}.withDefaults()
	k := newFake(chatBody, nil)
	cfg.access(k, defaultDeps())
	if k.exitStatus != 503 {
		t.Errorf("unknown config with on_error=block: exit=%d", k.exitStatus)
	}

	cfg = Config{AIConfigKey: "gateway-llm"}.withDefaults()
	k = newFake(chatBody, nil)
	d := defaultDeps()
	d.ready = func() bool { return false }
	cfg.access(k, d)
	if k.exitStatus != 0 || k.upBody != "" || len(k.warns) != 1 {
		t.Errorf("not ready with passthrough: exit=%d body=%q warns=%v", k.exitStatus, k.upBody, k.warns)
	}
}

func TestNonChatPassesThrough(t *testing.T) {
	cfg := Config{AIConfigKey: "gateway-llm"}.withDefaults()
	k := newFake(`{"input":"embeddings"}`, nil)
	d := defaultDeps()
	d.inspect = func(context.Context, string, ldcontext.Context) (aiserver.InspectResult, error) {
		return aiserver.InspectResult{}, errors.New("must not be called")
	}
	cfg.access(k, d)
	if k.upBody != "" || k.exitStatus != 0 || len(k.warns) != 0 {
		t.Errorf("non-chat request was touched: %+v", k)
	}
}

func TestUpstreamErrorTracksError(t *testing.T) {
	rc := realLD(t)
	cfg := Config{AIConfigKey: "gateway-llm"}.withDefaults()
	k := newFake(chatBody, map[string]string{})
	k.consumer = &ldctx.Consumer{ID: "err-consumer"}
	cfg.access(k, defaultDeps())
	k.serialized = `{"response":{"status":429},"latencies":{"proxy":30}}`
	cfg.log(k, defaultDeps())

	var gotErr, gotTokens bool
	rc.mu.Lock()
	for _, e := range rc.events {
		if e.ctx.Key() != "err-consumer" {
			continue
		}
		gotErr = gotErr || e.key == "$ld:ai:generation:error"
		gotTokens = gotTokens || strings.HasPrefix(e.key, "$ld:ai:tokens")
	}
	rc.mu.Unlock()
	if !gotErr || gotTokens {
		t.Errorf("want error event and no tokens; gotErr=%v gotTokens=%v", gotErr, gotTokens)
	}
}
