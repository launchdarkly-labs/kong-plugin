package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	ld "github.com/launchdarkly/go-server-sdk/v7"
	"github.com/launchdarkly/go-server-sdk/v7/ldcomponents"
	"github.com/launchdarkly/go-server-sdk/v7/testhelpers/ldtestdata"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"kong-plugin-launchdarkly-ai/internal/ldctx"
	"kong-plugin-launchdarkly-ai/internal/shadow"
)

// fakeKong records what the plugin does to a request.
type fakeKong struct {
	headers        map[string]string
	body           string
	consumer       *ldctx.Consumer
	upBody         string
	upHeaders      map[string]string
	clearedHeaders []string
	path           string
	host           string
	scheme         string
	port           int
	shared         map[string]string
	exitStatus     int
	exitBody       string
	serialized     string
	warns, errsL   []string
}

func newFake(body string, headers map[string]string) *fakeKong {
	if headers == nil {
		headers = map[string]string{}
	}
	return &fakeKong{
		headers:   headers,
		body:      body,
		upHeaders: map[string]string{},
		shared:    map[string]string{},
		path:      "/llm",
		host:      "localhost",
		scheme:    "http",
		port:      8000,
	}
}

func (f *fakeKong) Header(n string) string {
	for k, v := range f.headers {
		if strings.EqualFold(k, n) {
			return v
		}
	}
	return ""
}
func (f *fakeKong) RawBody() ([]byte, error)            { return []byte(f.body), nil }
func (f *fakeKong) Consumer() *ldctx.Consumer           { return f.consumer }
func (f *fakeKong) SetUpstreamBody(b []byte) error      { f.upBody = string(b); return nil }
func (f *fakeKong) SetUpstreamHeader(n, v string) error { f.upHeaders[n] = v; return nil }
func (f *fakeKong) ClearUpstreamHeader(n string) error {
	f.clearedHeaders = append(f.clearedHeaders, n)
	delete(f.upHeaders, n)
	return nil
}
func (f *fakeKong) PathWithQuery() string           { return f.path }
func (f *fakeKong) Host() string                    { return f.host }
func (f *fakeKong) Scheme() string                  { return f.scheme }
func (f *fakeKong) Port() int                       { return f.port }
func (f *fakeKong) SetShared(k, v string) error     { f.shared[k] = v; return nil }
func (f *fakeKong) Shared(k string) (string, error) { return f.shared[k], nil }
func (f *fakeKong) Exit(s int, b []byte)            { f.exitStatus, f.exitBody = s, string(b) }
func (f *fakeKong) Serialize() (string, error)      { return f.serialized, nil }
func (f *fakeKong) Info(a ...any)                   {}
func (f *fakeKong) Warn(a ...any)                   { f.warns = append(f.warns, fmt.Sprint(a...)) }
func (f *fakeKong) Err(a ...any)                    { f.errsL = append(f.errsL, fmt.Sprint(a...)) }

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
	d.evaluate = func(context.Context, string, ldcontext.Context) (shadow.EvalResult, error) {
		return shadow.EvalResult{}, errors.New("must not be called")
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

func (r *recordingClient) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = nil
}

func (r *recordingClient) snapshot() []event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]event, len(r.events))
	copy(out, r.events)
	return out
}

func shadowedFlagValue(withJudge bool) ldvalue.Value {
	endsAt := float64(time.Now().Add(time.Hour).UnixMilli())
	candidate := map[string]any{
		"_ldMeta":  map[string]any{"enabled": true, "variationKey": "claude-haiku-shadow", "version": 4, "mode": "completion"},
		"model":    map[string]any{"name": "claude-haiku-5-5", "parameters": map[string]any{"maxTokens": 128}},
		"provider": map[string]any{"name": "anthropic"},
		"messages": []any{map[string]any{"role": "system", "content": "Shadow prompt for {{team}}."}},
	}
	if withJudge {
		candidate["judgeConfiguration"] = map[string]any{
			"judges": []any{map[string]any{"key": "shadow-judge", "samplingRate": 1.0}},
		}
	}
	payload := map[string]any{
		"_ldMeta":  map[string]any{"enabled": true, "variationKey": "claude-sonnet-main", "version": 3, "mode": "completion"},
		"model":    map[string]any{"name": "claude-sonnet-5-5", "parameters": map[string]any{"maxTokens": 512}},
		"provider": map[string]any{"name": "anthropic"},
		"messages": []any{map[string]any{"role": "system", "content": "Main prompt for {{team}}."}},
		"shadowConfiguration": map[string]any{
			"shadows": map[string]any{
				"fallthrough": []any{
					map[string]any{
						"id": "shadow-req-1", "variationKey": "claude-haiku-shadow",
						"samplingRate": 1.0, "endsAt": endsAt,
						"ownerKind": "member", "ownerId": "member-7",
					},
				},
			},
			"variations": map[string]any{"claude-haiku-shadow": candidate},
		},
	}
	b, _ := json.Marshal(payload)
	return ldvalue.Parse(b)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newInMemoryRunner runs shadow HTTP calls against h without binding a TCP port.
func newInMemoryRunner(h http.HandlerFunc) *shadow.Runner {
	return shadow.NewRunner(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h(rec, r)
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			return rec.Result(), nil
		}),
	})
}

func TestShadowTestingEndToEnd(t *testing.T) {
	rc := realLD(t)
	rc.reset()
	td.Update(td.Flag("gateway-shadow").ValueForAll(shadowedFlagValue(false)))

	spanRec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRec)))

	var (
		mu              sync.Mutex
		loopbackBody    map[string]any
		loopbackModel   string
		loopbackAPIKey  string
		loopbackCleared []string
		loopbackShared  string
		loopbackCalls   int
	)
	var cfg Config
	var d deps
	runner := newInMemoryRunner(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		hdrs := map[string]string{}
		for k, vals := range r.Header {
			if len(vals) > 0 {
				hdrs[strings.ToLower(k)] = vals[0]
			}
		}
		// Simulate Kong running launchdarkly-ai-config on the loopback route.
		lk := newFake(string(raw), hdrs)
		cfg.access(lk, d)
		cfg.log(lk, d)

		mu.Lock()
		loopbackCalls++
		_ = json.Unmarshal(raw, &loopbackBody)
		loopbackModel = r.Header.Get("x-ld-model")
		loopbackAPIKey = r.Header.Get("apikey")
		loopbackCleared = append([]string(nil), lk.clearedHeaders...)
		loopbackShared = lk.shared[SharedKey]
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-shadow-1",
			"model": "claude-haiku-5-5",
			"choices": [{"message": {"role": "assistant", "content": "Shadow answer"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 18, "completion_tokens": 9, "total_tokens": 27}
		}`))
	})
	store := shadow.NewStore()
	d = defaultDeps()
	d.store = store
	d.shadows = runner

	cfg = Config{
		AIConfigKey:             "gateway-shadow",
		UserKeyHeader:           "x-user-id",
		ContextAttributeHeaders: map[string]string{"x-agent-team": "team"},
		TemplateVariableHeaders: map[string]string{"x-agent-team": "team"},
		SetUpstreamHeaders:      true,
	}.withDefaults()

	bodyWithTools := `{"model":"any","messages":[{"role":"user","content":"Hello"}],"stream":true,"tools":[{"type":"function","function":{"name":"lookup"}}],"tool_choice":"auto"}`
	k := newFake(bodyWithTools, map[string]string{
		"apikey":       "prm-agent-key",
		"x-user-id":    "u-shadow-1",
		"x-agent-team": "PRM",
	})
	k.consumer = &ldctx.Consumer{ID: "consumer-shadow", Username: "prm-agent"}

	cfg.access(k, d)
	if k.exitStatus != 0 {
		t.Fatalf("unexpected exit %d %s", k.exitStatus, k.exitBody)
	}
	k.serialized = `{"response":{"status":200},"latencies":{"proxy":500,"request":510},"started_at":1700000000000,
	  "ai":{"proxy":{"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"meta":{"provider_name":"anthropic","llm_latency":480}}}}`
	cfg.log(k, d)
	runner.Wait()

	mu.Lock()
	if loopbackCalls != 1 {
		t.Fatalf("expected 1 loopback call, got %d", loopbackCalls)
	}
	if loopbackModel != "claude-haiku-5-5" {
		t.Errorf("loopback x-ld-model = %q, want claude-haiku-5-5", loopbackModel)
	}
	if loopbackAPIKey != "prm-agent-key" {
		t.Errorf("loopback apikey = %q, want prm-agent-key", loopbackAPIKey)
	}
	if loopbackShared != "" {
		t.Errorf("loopback request must not stash primary tracking state, got %q", loopbackShared)
	}
	if len(loopbackCleared) != 1 || loopbackCleared[0] != shadow.TokenHeader {
		t.Errorf("loopback token must be stripped, cleared = %v", loopbackCleared)
	}
	if loopbackBody["model"] != "claude-haiku-5-5" || loopbackBody["stream"] != false || loopbackBody["max_tokens"] != 128.0 {
		t.Errorf("unexpected shadow body: %v", loopbackBody)
	}
	if _, hasTools := loopbackBody["tools"]; hasTools {
		t.Error("shadow body must strip tools")
	}
	msgs := loopbackBody["messages"].([]any)
	if got := msgs[0].(map[string]any)["content"]; got != "Shadow prompt for PRM." {
		t.Errorf("shadow system message = %q", got)
	}
	mu.Unlock()

	events := rc.snapshot()
	var primaryRunID string
	primaryEvents := map[string]event{}
	shadowEvents := map[string]event{}
	for _, e := range events {
		if strings.HasPrefix(e.key, "$ld:ai:sdk:") {
			continue
		}
		if strings.HasPrefix(e.key, "$ld:ai-shadow:") {
			shadowEvents[e.key] = e
		} else if strings.HasPrefix(e.key, "$ld:ai:") {
			primaryEvents[e.key] = e
			if primaryRunID == "" {
				primaryRunID = e.data.GetByKey("runId").StringValue()
			}
		}
	}
	if primaryRunID == "" {
		t.Fatal("missing primary runId")
	}
	for _, k := range []string{
		"$ld:ai-shadow:duration:total",
		"$ld:ai-shadow:generation:success",
		"$ld:ai-shadow:tokens:input",
		"$ld:ai-shadow:tokens:output",
		"$ld:ai-shadow:tokens:total",
	} {
		e, ok := shadowEvents[k]
		if !ok {
			t.Errorf("missing shadow event %s", k)
			continue
		}
		if e.data.GetByKey("runId").StringValue() != primaryRunID {
			t.Errorf("%s runId = %q, want primary %q", k, e.data.GetByKey("runId").StringValue(), primaryRunID)
		}
		if !e.data.GetByKey("isShadow").BoolValue() {
			t.Errorf("%s missing isShadow=true: %s", k, e.data.JSONString())
		}
		if e.data.GetByKey("primaryVariationKey").StringValue() != "claude-sonnet-main" ||
			e.data.GetByKey("variationKey").StringValue() != "claude-haiku-shadow" ||
			e.data.GetByKey("shadowRequestId").StringValue() != "shadow-req-1" ||
			e.data.GetByKey("ownerKind").StringValue() != "member" ||
			e.data.GetByKey("ownerId").StringValue() != "member-7" {
			t.Errorf("%s unexpected shadow metadata: %s", k, e.data.JSONString())
		}
	}
	if shadowEvents["$ld:ai-shadow:tokens:input"].metric != 18 ||
		shadowEvents["$ld:ai-shadow:tokens:output"].metric != 9 ||
		shadowEvents["$ld:ai-shadow:tokens:total"].metric != 27 {
		t.Errorf("unexpected shadow token metrics: %+v", shadowEvents)
	}
	for k, e := range primaryEvents {
		if e.data.GetByKey("isShadow").BoolValue() {
			t.Errorf("primary event %s must not carry isShadow", k)
		}
	}

	// Verify OTel spans: one primary (with feature_flag event) and one shadow (without feature_flag event).
	spans := spanRec.Ended()
	var sawPrimary, sawShadow bool
	for _, s := range spans {
		attrs := map[attribute.Key]attribute.Value{}
		for _, a := range s.Attributes() {
			attrs[a.Key] = a.Value
		}
		if attrs["launchdarkly.is_shadow"].AsBool() {
			sawShadow = true
			if attrs["launchdarkly.run.id"].AsString() != primaryRunID {
				t.Errorf("shadow span runId = %q, want %q", attrs["launchdarkly.run.id"].AsString(), primaryRunID)
			}
			if len(s.Events()) != 0 {
				t.Errorf("shadow span must have no feature_flag event, got %v", s.Events())
			}
		} else if attrs["launchdarkly.config.key"].AsString() == "gateway-shadow" {
			sawPrimary = true
			if len(s.Events()) != 1 || s.Events()[0].Name != "feature_flag" {
				t.Errorf("primary span missing feature_flag event: %v", s.Events())
			}
		}
	}
	if !sawPrimary || !sawShadow {
		t.Errorf("expected both primary and shadow spans; sawPrimary=%v sawShadow=%v", sawPrimary, sawShadow)
	}
}

func TestShadowNotRunOnPrimaryError(t *testing.T) {
	rc := realLD(t)
	rc.reset()
	td.Update(td.Flag("gateway-shadow-err").ValueForAll(shadowedFlagValue(false)))

	var calls atomic.Int32
	runner := newInMemoryRunner(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(200)
	})
	store := shadow.NewStore()
	d := defaultDeps()
	d.store = store
	d.shadows = runner

	cfg := Config{AIConfigKey: "gateway-shadow-err"}.withDefaults()
	k := newFake(chatBody, nil)
	k.consumer = &ldctx.Consumer{ID: "c-err"}
	cfg.access(k, d)
	k.serialized = `{"response":{"status":429},"latencies":{"proxy":20}}`
	cfg.log(k, d)
	runner.Wait()

	if calls.Load() != 0 {
		t.Errorf("shadow must not run when primary call fails; got %d calls", calls.Load())
	}
}

func TestShadowTimeoutTracksError(t *testing.T) {
	rc := realLD(t)
	rc.reset()
	td.Update(td.Flag("gateway-shadow-timeout").ValueForAll(shadowedFlagValue(false)))

	runner := newInMemoryRunner(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
			w.WriteHeader(200)
		case <-r.Context().Done():
		}
	})
	runner.Timeout = 60 * time.Millisecond
	store := shadow.NewStore()
	d := defaultDeps()
	d.store = store
	d.shadows = runner

	cfg := Config{AIConfigKey: "gateway-shadow-timeout"}.withDefaults()
	k := newFake(chatBody, nil)
	k.consumer = &ldctx.Consumer{ID: "c-timeout"}
	cfg.access(k, d)
	k.serialized = `{"response":{"status":200},"latencies":{"proxy":10},"ai":{"proxy":{"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10},"meta":{"provider_name":"anthropic","llm_latency":10}}}}`
	cfg.log(k, d)
	runner.Wait()

	var sawShadowErr bool
	for _, e := range rc.snapshot() {
		if e.key == "$ld:ai-shadow:generation:error" && e.data.GetByKey("isShadow").BoolValue() {
			sawShadowErr = true
		}
	}
	if !sawShadowErr {
		t.Error("expected $ld:ai-shadow:generation:error on shadow timeout")
	}
}

func TestShadowWithJudgeEndToEnd(t *testing.T) {
	rc := realLD(t)
	rc.reset()
	td.Update(td.Flag("gateway-shadow-judged").ValueForAll(shadowedFlagValue(true)))
	td.Update(td.Flag("shadow-judge").ValueForAll(ldvalue.Parse([]byte(`{
		"_ldMeta": {"enabled": true, "variationKey": "judge-v1", "version": 1, "mode": "completion"},
		"model": {"name": "claude-judge-model"},
		"provider": {"name": "anthropic"},
		"evaluationMetricKey": "$ld:ai:judge:relevance",
		"messages": [{"role": "system", "content": "Rate {{response_to_evaluate}} for {{input}}."}]
	}`))))

	runner := newInMemoryRunner(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("x-ld-model") == "claude-judge-model" {
			_, _ = w.Write([]byte(`{
				"id": "chatcmpl-judge-1",
				"model": "claude-judge-model",
				"choices": [{"message": {"role": "assistant", "content": "{\"score\": 0.92, \"reasoning\": \"Relevant answer\"}"}, "finish_reason": "stop"}],
				"usage": {"prompt_tokens": 25, "completion_tokens": 10, "total_tokens": 35}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-shadow-2",
			"model": "claude-haiku-5-5",
			"choices": [{"message": {"role": "assistant", "content": "Candidate answer"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 12, "completion_tokens": 6, "total_tokens": 18}
		}`))
	})
	store := shadow.NewStore()
	d := defaultDeps()
	d.store = store
	d.shadows = runner

	cfg := Config{AIConfigKey: "gateway-shadow-judged"}.withDefaults()
	k := newFake(chatBody, nil)
	k.consumer = &ldctx.Consumer{ID: "c-judged"}
	cfg.access(k, d)
	k.serialized = `{"response":{"status":200},"latencies":{"proxy":10},"ai":{"proxy":{"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10},"meta":{"provider_name":"anthropic","llm_latency":10}}}}`
	cfg.log(k, d)
	runner.Wait()

	var sawJudgeScore bool
	for _, e := range rc.snapshot() {
		if e.key == "$ld:ai-shadow:judge:relevance" &&
			e.metric == 0.92 &&
			e.data.GetByKey("isShadow").BoolValue() &&
			e.data.GetByKey("judgeConfigKey").StringValue() == "shadow-judge" &&
			e.data.GetByKey("variationKey").StringValue() == "claude-haiku-shadow" {
			sawJudgeScore = true
		}
	}
	if !sawJudgeScore {
		t.Errorf("expected $ld:ai-shadow:judge:relevance score 0.92; events = %+v", rc.snapshot())
	}
}

func TestSpoofedShadowTokenRejected(t *testing.T) {
	realLD(t)
	cfg := Config{AIConfigKey: "gateway-llm"}.withDefaults()
	k := newFake(chatBody, map[string]string{shadow.TokenHeader: "forged-token"})
	k.consumer = &ldctx.Consumer{ID: "c-spoof"}
	cfg.access(k, defaultDeps())
	if len(k.clearedHeaders) != 1 || k.clearedHeaders[0] != shadow.TokenHeader {
		t.Errorf("spoofed shadow token must be stripped; cleared=%v", k.clearedHeaders)
	}
	if k.upBody == "" {
		t.Error("spoofed shadow token must NOT bypass AI Config evaluation")
	}
}
