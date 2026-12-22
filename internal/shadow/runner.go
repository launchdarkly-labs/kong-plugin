package shadow

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"

	"kong-plugin-launchdarkly-ai/internal/rewrite"
	"kong-plugin-launchdarkly-ai/internal/tracking"
	"kong-plugin-launchdarkly-ai/internal/usage"
)

// TokenHeader marks internal shadow loopback requests sent from this plugin
// back through Kong so the Access phase skips re-evaluating LaunchDarkly and
// avoids infinite recursion or duplicate primary metrics.
const TokenHeader = "x-ld-shadow-token"

const (
	defaultKongPort       = 8000
	defaultMaxPending     = 4096
	defaultMaxConcurrency = 32
	defaultPendingTTL     = 5 * time.Minute
	maxResponseBodyBytes  = 10 << 20 // 10 MiB safety cap
)

var processToken = generateToken()

func generateToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Token returns this process's internal shadow loopback token.
func Token() string { return processToken }

// IsLoopbackToken reports whether token matches this process's secret.
func IsLoopbackToken(token string) bool {
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(processToken)) == 1
}

// TargetURL resolves the URL and optional Host header for a shadow loopback
// request through Kong.
//
// Uses LD_SHADOW_UPSTREAM_URL when set, else http://127.0.0.1:<port> (using
// the incoming HTTP port, or 8000). LD_SHADOW_UPSTREAM_URL may include a
// "{provider}" placeholder (replaced per shadow/judge call with its lowercase
// provider name, e.g. "openai" or "anthropic"). When the URL has no path (or
// "/"), pathWithQuery is appended and the original Host header is preserved on
// loopback so Kong matches the same route.
func TargetURL(scheme, host string, port int, pathWithQuery string) (targetURL, hostHeader string) {
	base := strings.TrimSpace(os.Getenv("LD_SHADOW_UPSTREAM_URL"))
	if base == "" {
		p := defaultKongPort
		if strings.EqualFold(scheme, "http") && port > 0 {
			p = port
		}
		base = fmt.Sprintf("http://127.0.0.1:%d", p)
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return base, host
	}
	if u.Path != "" && u.Path != "/" {
		if isLoopbackHost(u.Hostname()) {
			return base, host
		}
		return base, ""
	}
	if pathWithQuery == "" {
		pathWithQuery = "/"
	} else if !strings.HasPrefix(pathWithQuery, "/") {
		pathWithQuery = "/" + pathWithQuery
	}
	joined := strings.TrimRight(base, "/") + pathWithQuery
	if isLoopbackHost(u.Hostname()) {
		return joined, host
	}
	return joined, ""
}

func resolveProviderURL(targetURL, provider string) string {
	if !strings.Contains(targetURL, "{provider}") {
		return targetURL
	}
	return strings.ReplaceAll(targetURL, "{provider}", url.PathEscape(strings.ToLower(strings.TrimSpace(provider))))
}

func isLoopbackHost(h string) bool {
	h = strings.ToLower(h)
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// Job carries the sampled shadow tasks and Kong loopback metadata between the
// Access and Log phases for one primary request.
type Job struct {
	Tasks                []aiserver.ShadowTask
	OriginalBody         []byte
	TargetURL            string
	Host                 string
	AuthHeaders          map[string]string
	RewriteOpts          rewrite.Options
	SetUpstreamHeaders   bool
	TraceParent          string
	ConversationID       string
	ConversationIDSource string
	CaptureContent       bool
	PrimaryVariationKey  string
	PrimaryRunID         string
}

type pendingEntry struct {
	job       Job
	createdAt time.Time
}

// Store holds pending shadow jobs in memory between Kong's Access and Log
// phases, keyed by the primary request's RunID. Keeping them in-process avoids
// copying request bodies and auth headers over the Kong PDK Unix socket.
type Store struct {
	mu         sync.Mutex
	entries    map[string]pendingEntry
	maxEntries int
	ttl        time.Duration
}

// NewStore creates a pending shadow job store.
func NewStore() *Store {
	return &Store{
		entries:    make(map[string]pendingEntry),
		maxEntries: defaultMaxPending,
		ttl:        defaultPendingTTL,
	}
}

// Put stores a pending shadow job for runID. If the store is full after
// sweeping expired entries, the job is dropped (returning false) rather than
// growing memory unboundedly.
func (s *Store) Put(runID string, job Job) bool {
	if runID == "" || len(job.Tasks) == 0 {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) >= s.maxEntries {
		s.sweepLocked(now)
	}
	if len(s.entries) >= s.maxEntries {
		return false
	}
	s.entries[runID] = pendingEntry{job: job, createdAt: now}
	return true
}

// Take atomically removes and returns the pending shadow job for runID.
func (s *Store) Take(runID string) (Job, bool) {
	if runID == "" {
		return Job{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[runID]
	if ok {
		delete(s.entries, runID)
	}
	return e.job, ok
}

func (s *Store) sweepLocked(now time.Time) {
	cutoff := now.Add(-s.ttl)
	for k, e := range s.entries {
		if e.createdAt.Before(cutoff) {
			delete(s.entries, k)
		}
	}
}

// Runner executes sampled shadow tasks in detached background goroutines with
// bounded concurrency and graceful shutdown.
type Runner struct {
	client *http.Client
	// Timeout overrides task.Timeout when positive (tests use a short duration;
	// zero leaves go-ai-sdk's 30s default).
	Timeout time.Duration

	mu       sync.Mutex
	inFlight int
	closed   bool
	cancels  map[*context.CancelFunc]struct{}
	wg       sync.WaitGroup
}

// NewRunner creates a background shadow runner. If client is nil, a default
// http.Client with no global timeout (controlled per-call by ctx) is used.
func NewRunner(client *http.Client) *Runner {
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 32,
				IdleConnTimeout:     90 * time.Second,
			},
		}
	}
	return &Runner{
		client:  client,
		cancels: make(map[*context.CancelFunc]struct{}),
	}
}

// Start launches each sampled shadow task in job on a detached background
// goroutine. It never blocks the caller (Kong's Log phase).
func (r *Runner) Start(job Job, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	for _, task := range job.Tasks {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		if r.inFlight >= defaultMaxConcurrency {
			r.mu.Unlock()
			logger.Warn("skipping shadow request: max concurrency reached",
				"config", task.ConfigKey, "shadowRequestId", task.ShadowRequestID, "limit", defaultMaxConcurrency)
			continue
		}
		r.inFlight++
		ctx, cancel := context.WithCancel(context.Background())
		r.cancels[&cancel] = struct{}{}
		r.wg.Add(1)
		r.mu.Unlock()

		t := task
		if r.Timeout > 0 {
			t.Timeout = r.Timeout
		}
		go func() {
			defer func() {
				cancel()
				r.mu.Lock()
				delete(r.cancels, &cancel)
				r.inFlight--
				r.mu.Unlock()
				r.wg.Done()
			}()
			r.runOne(ctx, job, t, logger)
		}()
	}
}

// Wait blocks until all currently running background shadow goroutines exit.
func (r *Runner) Wait() {
	r.wg.Wait()
}

// Shutdown cancels all running shadow requests and waits for them until ctx
// expires.
func (r *Runner) Shutdown(ctx context.Context) {
	r.mu.Lock()
	r.closed = true
	for cancel := range r.cancels {
		(*cancel)()
	}
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (r *Runner) runOne(ctx context.Context, job Job, task aiserver.ShadowTask, logger *slog.Logger) {
	capture := aiserver.CaptureOff
	if job.CaptureContent {
		capture = aiserver.CaptureOn
	}
	invoke := r.makeHandler(job, task)
	handlers := []*aiserver.ProviderHandler{
		aiserver.CreateHandler(aiserver.ProvidesFor{Provider: "*", Mode: aiserver.ModeMessages}, invoke, nil, capture),
		aiserver.CreateHandler(aiserver.ProvidesFor{Provider: "*", Mode: aiserver.ModeAgent}, invoke, nil, capture),
	}
	res, err := aiserver.RunShadow(ctx, task, handlers)
	if err != nil {
		logger.Warn("shadow request could not run",
			"config", task.ConfigKey, "shadowRequestId", task.ShadowRequestID, "error", err)
		return
	}
	if res != nil && res.Error != "" {
		logger.Warn("shadow request failed",
			"config", task.ConfigKey, "variation", task.Meta.VariationKey,
			"shadowRequestId", task.ShadowRequestID, "error", res.Error)
	}
}

func (r *Runner) makeHandler(job Job, task aiserver.ShadowTask) aiserver.InvokeFunc {
	return func(ctx context.Context, req aiserver.HandlerRequest) (aiserver.HandlerResult, error) {
		td, _ := req.Variables["__ld"].(aiserver.TrackData)
		isShadowMain := td.ConfigKey == task.ConfigKey && td.RunID == job.PrimaryRunID

		var reqBody []byte
		var model string
		var err error
		if isShadowMain {
			reqBody, model, err = buildShadowRequestBody(job, req)
		} else {
			reqBody, model, err = buildJudgeRequestBody(req)
		}
		if err != nil {
			return aiserver.HandlerResult{}, err
		}

		start := time.Now()
		targetURL := resolveProviderURL(job.TargetURL, req.Config.Provider.Name)
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(reqBody))
		if err != nil {
			return aiserver.HandlerResult{}, err
		}
		if job.Host != "" {
			httpReq.Host = job.Host
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set(TokenHeader, Token())
		if model != "" {
			httpReq.Header.Set("x-ld-model", model)
		}
		if job.SetUpstreamHeaders {
			httpReq.Header.Set("x-ld-ai-config", td.ConfigKey)
			httpReq.Header.Set("x-ld-ai-variation", td.VariationKey)
			httpReq.Header.Set("x-ld-ai-version", strconv.Itoa(td.Version))
		}
		for k, v := range job.AuthHeaders {
			if v != "" {
				httpReq.Header.Set(k, v)
			}
		}

		resp, err := r.client.Do(httpReq)
		end := time.Now()
		latencyMs := float64(end.Sub(start).Milliseconds())

		if err != nil {
			cancelled := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil
			if isShadowMain {
				tracking.EmitShadowSpan(tracking.ShadowSpanInput{
					TrackData:            td,
					Context:              task.UserContext,
					TraceParent:          job.TraceParent,
					ConversationID:       job.ConversationID,
					ConversationIDSource: job.ConversationIDSource,
					CaptureContent:       job.CaptureContent,
					ShadowRequestID:      task.ShadowRequestID,
					PrimaryVariationKey:  job.PrimaryVariationKey,
					Start:                start,
					End:                  end,
					Usage:                usage.Usage{LatencyMs: latencyMs, RequestModel: model, Provider: req.Config.Provider.Name, RequestPayload: string(reqBody)},
					Err:                  err,
					Cancelled:            cancelled,
				})
			}
			return aiserver.HandlerResult{}, err
		}
		defer resp.Body.Close()

		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
		if readErr != nil {
			if isShadowMain {
				tracking.EmitShadowSpan(tracking.ShadowSpanInput{
					TrackData:            td,
					Context:              task.UserContext,
					TraceParent:          job.TraceParent,
					ConversationID:       job.ConversationID,
					ConversationIDSource: job.ConversationIDSource,
					CaptureContent:       job.CaptureContent,
					ShadowRequestID:      task.ShadowRequestID,
					PrimaryVariationKey:  job.PrimaryVariationKey,
					Start:                start,
					End:                  end,
					Usage:                usage.Usage{Status: resp.StatusCode, LatencyMs: latencyMs, RequestModel: model, Provider: req.Config.Provider.Name, RequestPayload: string(reqBody)},
					Err:                  readErr,
					Cancelled:            ctx.Err() != nil,
				})
			}
			return aiserver.HandlerResult{}, readErr
		}

		parsed := parseChatResponse(respBody)
		u := usage.Usage{
			Status:          resp.StatusCode,
			InputTokens:     parsed.InputTokens,
			OutputTokens:    parsed.OutputTokens,
			TotalTokens:     parsed.TotalTokens,
			LatencyMs:       latencyMs,
			Provider:        req.Config.Provider.Name,
			RequestModel:    model,
			ResponseModel:   parsed.Model,
			RequestPayload:  string(reqBody),
			ResponsePayload: string(respBody),
		}

		var usageMap map[string]any
		if parsed.InputTokens > 0 || parsed.OutputTokens > 0 {
			usageMap = map[string]any{
				"input":  parsed.InputTokens,
				"output": parsed.OutputTokens,
			}
		}

		if resp.StatusCode >= 400 {
			snippet := strings.TrimSpace(string(respBody))
			if len(snippet) > 256 {
				snippet = snippet[:256] + "..."
			}
			statusErr := fmt.Errorf("shadow upstream %s returned HTTP %d: %s", targetURL, resp.StatusCode, snippet)
			if isShadowMain {
				tracking.EmitShadowSpan(tracking.ShadowSpanInput{
					TrackData:            td,
					Context:              task.UserContext,
					TraceParent:          job.TraceParent,
					ConversationID:       job.ConversationID,
					ConversationIDSource: job.ConversationIDSource,
					CaptureContent:       job.CaptureContent,
					ShadowRequestID:      task.ShadowRequestID,
					PrimaryVariationKey:  job.PrimaryVariationKey,
					Start:                start,
					End:                  end,
					Usage:                u,
					Err:                  statusErr,
				})
			}
			return aiserver.HandlerResult{Usage: usageMap}, statusErr
		}

		if isShadowMain {
			tracking.EmitShadowSpan(tracking.ShadowSpanInput{
				TrackData:            td,
				Context:              task.UserContext,
				TraceParent:          job.TraceParent,
				ConversationID:       job.ConversationID,
				ConversationIDSource: job.ConversationIDSource,
				CaptureContent:       job.CaptureContent,
				ShadowRequestID:      task.ShadowRequestID,
				PrimaryVariationKey:  job.PrimaryVariationKey,
				Start:                start,
				End:                  end,
				Usage:                u,
			})
		}
		return aiserver.HandlerResult{
			Output: parsed.Content,
			Usage:  usageMap,
		}, nil
	}
}

func buildShadowRequestBody(job Job, req aiserver.HandlerRequest) ([]byte, string, error) {
	sanitized, err := SanitizeBody(job.OriginalBody)
	if err != nil {
		return nil, "", err
	}
	opts := job.RewriteOpts
	opts.Variables = cleanTemplateVars(req.Variables)
	cfg := req.Config
	body, rr, err := rewrite.Apply(sanitized, &cfg, opts)
	if err != nil {
		return nil, "", err
	}
	model := rr.Model
	if model == "" {
		model = cfg.Model.Name
	}
	return body, model, nil
}

func buildJudgeRequestBody(req aiserver.HandlerRequest) ([]byte, string, error) {
	baseMsgs := []any{}
	if len(req.Config.Messages) == 0 || req.Config.Messages[len(req.Config.Messages)-1].Role != "user" {
		baseMsgs = append(baseMsgs, map[string]any{"role": "user", "content": req.UserInput})
	}
	base, err := json.Marshal(map[string]any{"model": "", "messages": baseMsgs, "stream": false})
	if err != nil {
		return nil, "", err
	}
	cfg := req.Config
	body, rr, err := rewrite.Apply(base, &cfg, rewrite.Options{
		MessagesMode:  rewrite.MessagesPrepend,
		ParamsMode:    rewrite.ParamsOverride,
		OverrideModel: true,
		Variables:     cleanTemplateVars(req.Variables),
	})
	if err != nil {
		return nil, "", err
	}
	model := rr.Model
	if model == "" {
		model = cfg.Model.Name
	}
	return body, model, nil
}

func cleanTemplateVars(vars map[string]any) map[string]any {
	out := make(map[string]any, len(vars))
	for k, v := range vars {
		if strings.HasPrefix(k, "__ld") {
			continue
		}
		out[k] = v
	}
	return out
}

type chatResponse struct {
	Model        string
	Content      string
	InputTokens  float64
	OutputTokens float64
	TotalTokens  float64
}

func parseChatResponse(body []byte) chatResponse {
	var resp struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     float64 `json:"prompt_tokens"`
			CompletionTokens float64 `json:"completion_tokens"`
			TotalTokens      float64 `json:"total_tokens"`
			InputTokens      float64 `json:"input_tokens"`
			OutputTokens     float64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return chatResponse{}
	}
	out := chatResponse{
		Model:        resp.Model,
		InputTokens:  resp.Usage.PromptTokens,
		OutputTokens: resp.Usage.CompletionTokens,
		TotalTokens:  resp.Usage.TotalTokens,
	}
	if out.InputTokens == 0 && resp.Usage.InputTokens > 0 {
		out.InputTokens = resp.Usage.InputTokens
	}
	if out.OutputTokens == 0 && resp.Usage.OutputTokens > 0 {
		out.OutputTokens = resp.Usage.OutputTokens
	}
	if out.TotalTokens == 0 {
		out.TotalTokens = out.InputTokens + out.OutputTokens
	}
	if len(resp.Choices) > 0 {
		out.Content = messageText(resp.Choices[0].Message.Content)
	}
	return out
}
