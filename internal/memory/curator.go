package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	DefaultOpenRouterURL   = "https://openrouter.ai/api/v1"
	DefaultOpenRouterModel = "openai/gpt-6-luna"
	DefaultOpenAIURL       = "https://api.openai.com/v1"
	DefaultOpenAIModel     = "gpt-5-nano"
	DefaultOllamaURL       = "http://127.0.0.1:11434/v1"
	DefaultOllamaModel     = "qwen3:8b"
)

// CuratorConfig persists the lighthouse memory curator LLM configuration.
type CuratorConfig struct {
	Enabled        bool   `json:"enabled"`
	Provider       string `json:"provider"`
	BaseURL        string `json:"base_url"`
	Model          string `json:"model"`
	APIKey         string `json:"api_key,omitempty"`
	ZDR            bool   `json:"zdr,omitempty"`
	DataCollection string `json:"data_collection,omitempty"`
	ReviewGlobal   bool   `json:"review_global,omitempty"`
	KeepAlive      string `json:"keep_alive,omitempty"`
	NumCtx         int    `json:"num_ctx,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// CuratorStatus reports non-secret curator configuration, queue depths, and runtime health.
type CuratorStatus struct {
	Enabled          bool   `json:"enabled"`
	Configured       bool   `json:"configured"`
	Provider         string `json:"provider"`
	BaseURL          string `json:"base_url"`
	Model            string `json:"model"`
	APIKeyHint       string `json:"api_key_hint"`
	ZDR              bool   `json:"zdr"`
	DataCollection   string `json:"data_collection,omitempty"`
	AutoGlobal       bool   `json:"auto_global"`
	ReviewGlobal     bool   `json:"review_global"`
	KeepAlive        string `json:"keep_alive,omitempty"`
	NumCtx           int    `json:"num_ctx,omitempty"`
	PendingJobs      int    `json:"pending_jobs"`
	FailedJobs       int    `json:"failed_jobs"`
	PendingProposals int    `json:"pending_proposals"`
	LastRunAt        string `json:"last_run_at,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	ProcessedCount   int    `json:"processed_count"`
}

// CuratorDecision represents the structured JSON decision returned by the curator model.
type CuratorDecision struct {
	Action    string `json:"action"`
	TargetKey string `json:"target_key"`
	Scope     string `json:"scope"`
	Kind      string `json:"kind"`
	Tier      string `json:"tier"`
	Summary   string `json:"summary"`
	Body      string `json:"body"`
	Reason    string `json:"reason"`
}

// CurateActionReport describes the outcome of curating one memory item.
type CurateActionReport struct {
	MemoryScope      string `json:"memory_scope"`
	MemoryKey        string `json:"memory_key"`
	Action           string `json:"action"`
	TargetScope      string `json:"target_scope,omitempty"`
	TargetKey        string `json:"target_key,omitempty"`
	QueuedProposalID int64  `json:"queued_proposal_id,omitempty"`
	Applied          bool   `json:"applied"`
	Reason           string `json:"reason,omitempty"`
	Error            string `json:"error,omitempty"`
}

var decisionJSONSchema = map[string]any{
	"type": "json_schema",
	"json_schema": map[string]any{
		"name":   "memory_curation_decision",
		"strict": true,
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []string{"keep", "update", "merge", "supersede", "archive", "promote_global"},
				},
				"target_key": map[string]any{"type": "string"},
				"scope":      map[string]any{"type": "string"},
				"kind": map[string]any{
					"type": "string",
					"enum": []string{"preference", "feedback", "project", "reference"},
				},
				"tier": map[string]any{
					"type": "string",
					"enum": []string{"always", "searchable"},
				},
				"summary": map[string]any{"type": "string"},
				"body":    map[string]any{"type": "string"},
				"reason":  map[string]any{"type": "string"},
			},
			"required":             []string{"action", "target_key", "scope", "kind", "tier", "summary", "body", "reason"},
			"additionalProperties": false,
		},
	},
}

// MaskAPIKey returns a redacted hint for an API key without exposing secret material.
func MaskAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if len(key) >= 16 {
		return key[:8] + "..." + key[len(key)-4:]
	}
	return "***"
}

func inferProvider(baseURL, provider string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p != "" {
		return p
	}
	u := strings.ToLower(strings.TrimSpace(baseURL))
	switch {
	case strings.Contains(u, "openrouter.ai"):
		return "openrouter"
	case strings.Contains(u, "api.openai.com"):
		return "openai"
	case strings.Contains(u, ":11434"):
		return "ollama"
	case u != "":
		return "custom"
	default:
		return "openrouter"
	}
}

func normalizeCuratorConfig(cfg, prev CuratorConfig) (CuratorConfig, error) {
	cfg.Provider = inferProvider(cfg.BaseURL, cfg.Provider)
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.DataCollection = strings.ToLower(strings.TrimSpace(cfg.DataCollection))
	cfg.KeepAlive = strings.TrimSpace(cfg.KeepAlive)

	switch cfg.Provider {
	case "openrouter":
		cfg.BaseURL = cmp.Or(cfg.BaseURL, DefaultOpenRouterURL)
		cfg.Model = cmp.Or(cfg.Model, DefaultOpenRouterModel)
		cfg.DataCollection = cmp.Or(cfg.DataCollection, "deny")
	case "openai":
		cfg.BaseURL = cmp.Or(cfg.BaseURL, DefaultOpenAIURL)
		cfg.Model = cmp.Or(cfg.Model, DefaultOpenAIModel)
	case "ollama":
		cfg.BaseURL = cmp.Or(cfg.BaseURL, DefaultOllamaURL)
		cfg.Model = cmp.Or(cfg.Model, DefaultOllamaModel)
		cfg.KeepAlive = cmp.Or(cfg.KeepAlive, "2m")
		if cfg.NumCtx <= 0 {
			cfg.NumCtx = 8192
		}
	case "custom":
		if cfg.BaseURL == "" {
			return cfg, newMemoryErr("base_url is required for custom provider", 400)
		}
		if cfg.Model == "" {
			return cfg, newMemoryErr("model is required for custom provider", 400)
		}
	default:
		return cfg, newMemoryErr(fmt.Sprintf("unknown curator provider %q", cfg.Provider), 400)
	}

	if !strings.HasPrefix(cfg.BaseURL, "http://") && !strings.HasPrefix(cfg.BaseURL, "https://") {
		return cfg, newMemoryErr("base_url must start with http:// or https://", 400)
	}
	if cfg.APIKey == "" && prev.APIKey != "" && (prev.Provider == cfg.Provider || prev.BaseURL == cfg.BaseURL) {
		cfg.APIKey = prev.APIKey
	}
	if cfg.Enabled && (cfg.Provider == "openrouter" || cfg.Provider == "openai") && cfg.APIKey == "" {
		return cfg, newMemoryErr("api_key is required for "+cfg.Provider, 400)
	}
	cfg.UpdatedAt = registry.NowISO()
	return cfg, nil
}

// Curator manages async and on-demand LLM curation for memories on the lighthouse.
type Curator struct {
	store      *Store
	configPath string
	httpClient *http.Client

	mu        sync.Mutex
	drainMu   sync.Mutex
	cfg       CuratorConfig
	lastRunAt string
	lastError string
	processed int

	notifyCh chan struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	running  bool
	onEvent  func(kind, scope, key, detail string)

	trustedDevice  func(device string) bool
	retryBaseDelay time.Duration
	retryMaxDelay  time.Duration
}

// SetTrustedDeviceFunc registers the predicate deciding whether a device may have its memory
// candidates auto-promoted. A nil predicate or an unknown device is untrusted (fail closed).
func (c *Curator) SetTrustedDeviceFunc(fn func(device string) bool) {
	c.mu.Lock()
	c.trustedDevice = fn
	c.mu.Unlock()
}

func (c *Curator) isTrustedDevice(device string) bool {
	c.mu.Lock()
	fn := c.trustedDevice
	c.mu.Unlock()
	return fn != nil && strings.TrimSpace(device) != "" && fn(device)
}

// SetOnEvent registers an optional callback invoked when the curator creates a proposal or fails a job.
func (c *Curator) SetOnEvent(fn func(kind, scope, key, detail string)) {
	c.mu.Lock()
	c.onEvent = fn
	c.mu.Unlock()
}

func (c *Curator) emitEvent(kind, scope, key, detail string) {
	c.mu.Lock()
	cb := c.onEvent
	c.mu.Unlock()
	if cb != nil {
		cb(kind, scope, key, detail)
	}
}

// NewCurator constructs a Curator and loads configPath if it exists.
func NewCurator(store *Store, configPath string) *Curator {
	c := &Curator{
		store:          store,
		configPath:     configPath,
		httpClient:     &http.Client{Timeout: 120 * time.Second},
		notifyCh:       make(chan struct{}, 1),
		retryBaseDelay: 100 * time.Millisecond,
		retryMaxDelay:  2 * time.Second,
	}
	loadJSONConfigFile(configPath, &c.cfg)
	return c
}

func (c *Curator) saveConfigLocked() error {
	if c.configPath == "" {
		return nil
	}
	data, err := json.MarshalIndent(c.cfg, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(c.configPath, append(data, '\n'), 0o600, nil, nil)
	return err
}

// Configure validates, optionally preflights, and persists curator configuration.
func (c *Curator) Configure(ctx context.Context, cfg CuratorConfig, testFirst bool) (CuratorStatus, error) {
	c.mu.Lock()
	prev := c.cfg
	c.mu.Unlock()

	norm, err := normalizeCuratorConfig(cfg, prev)
	if err != nil {
		return CuratorStatus{}, err
	}
	if norm.Enabled && testFirst {
		if err := c.TestConnection(ctx, norm); err != nil {
			return CuratorStatus{}, err
		}
	}

	c.mu.Lock()
	c.cfg = norm
	c.lastError = ""
	saveErr := c.saveConfigLocked()
	c.mu.Unlock()
	if saveErr != nil {
		return CuratorStatus{}, saveErr
	}
	if norm.Enabled {
		c.Notify()
	}
	return c.Status(), nil
}

// Disable turns off background curation while preserving the non-secret endpoint metadata.
func (c *Curator) Disable() (CuratorStatus, error) {
	c.mu.Lock()
	c.cfg.Enabled = false
	c.cfg.UpdatedAt = registry.NowISO()
	saveErr := c.saveConfigLocked()
	c.mu.Unlock()
	if saveErr != nil {
		return CuratorStatus{}, saveErr
	}
	return c.Status(), nil
}

// Status returns the current non-secret curator configuration and queue metrics.
func (c *Curator) Status() CuratorStatus {
	c.mu.Lock()
	cfg := c.cfg
	lastRun := c.lastRunAt
	lastErr := c.lastError
	proc := c.processed
	c.mu.Unlock()

	var pending, failed, proposals int
	if c.store != nil {
		pending, failed, proposals, _ = c.store.JobCounts()
	}
	return CuratorStatus{
		Enabled:          cfg.Enabled,
		Configured:       cfg.BaseURL != "" && cfg.Model != "",
		Provider:         cfg.Provider,
		BaseURL:          cfg.BaseURL,
		Model:            cfg.Model,
		APIKeyHint:       MaskAPIKey(cfg.APIKey),
		ZDR:              cfg.ZDR,
		DataCollection:   cfg.DataCollection,
		AutoGlobal:       !cfg.ReviewGlobal,
		ReviewGlobal:     cfg.ReviewGlobal,
		KeepAlive:        cfg.KeepAlive,
		NumCtx:           cfg.NumCtx,
		PendingJobs:      pending,
		FailedJobs:       failed,
		PendingProposals: proposals,
		LastRunAt:        lastRun,
		LastError:        lastErr,
		ProcessedCount:   proc,
	}
}

// Start launches the background curation worker goroutine if not already running.
func (c *Curator) Start(parent context.Context) {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	c.cancel = cancel
	c.running = true
	c.wg.Add(1)
	c.mu.Unlock()

	go c.loop(ctx)
	c.Notify()
}

// Stop signals the background worker to exit and waits for completion.
func (c *Curator) Stop() {
	c.mu.Lock()
	if !c.running {
		c.mu.Unlock()
		return
	}
	cancel := c.cancel
	c.cancel = nil
	c.running = false
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	c.wg.Wait()
}

// Notify wakes the background worker to process queued curation jobs.
func (c *Curator) Notify() {
	select {
	case c.notifyCh <- struct{}{}:
	default:
	}
}

func (c *Curator) loop(ctx context.Context) {
	defer c.wg.Done()
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-c.notifyCh:
			// Debounce bursts of incoming memory writes or sync batches.
			select {
			case <-ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
			}
			c.drainQueue(ctx, 20)
		case <-ticker.C:
			c.drainQueue(ctx, 10)
		}
	}
}

func (c *Curator) recordRunStats(processed int, lastErr string) {
	c.mu.Lock()
	c.lastRunAt = registry.NowISO()
	c.lastError = lastErr
	c.processed += processed
	c.mu.Unlock()
}

func (c *Curator) currentConfig() CuratorConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

func (c *Curator) drainQueue(ctx context.Context, limit int) {
	c.drainMu.Lock()
	defer c.drainMu.Unlock()
	_, _ = c.drainQueueLocked(ctx, limit)
}

const maxCurateAttempts = 3

func (c *Curator) failJob(job *CurationJob, scope, key, errMsg string) {
	_ = c.store.FailJob(job, errMsg)
	if job.Attempts >= maxCurateAttempts {
		c.emitEvent("curator_failed", scope, key, errMsg)
	}
}

func (c *Curator) waitRetryBackoff(ctx context.Context, retryIdx int) error {
	if retryIdx < 0 {
		return nil
	}
	base := 100 * time.Millisecond
	maxD := 2 * time.Second
	if c != nil {
		if c.retryBaseDelay > 0 {
			base = c.retryBaseDelay
		}
		if c.retryMaxDelay > 0 {
			maxD = c.retryMaxDelay
		}
	}
	backoff := min(base<<min(retryIdx, 5), maxD)
	half := backoff / 2
	delay := half
	if half > 0 {
		delay += time.Duration(rand.Int64N(int64(half) + 1))
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Curator) drainQueueLocked(ctx context.Context, limit int) ([]CurateActionReport, error) {
	cfg := c.currentConfig()
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.Model == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	var reports []CurateActionReport
	processed := 0
	var claimErr string
	failedByJob := map[int64]string{}
	var failedOrder []int64

	recordFailure := func(job *CurationJob, scope, key, errMsg string) {
		c.failJob(job, scope, key, errMsg)
		failedByJob[job.ID] = errMsg
		failedOrder = append(failedOrder, job.ID)
	}

	for range limit {
		if ctx.Err() != nil {
			break
		}
		job, err := c.store.ClaimNextJob()
		if err != nil {
			claimErr = err.Error()
			break
		}
		if job == nil {
			break
		}
		if job.Attempts > 1 {
			if bErr := c.waitRetryBackoff(ctx, job.Attempts-2); bErr != nil {
				recordFailure(job, "", fmt.Sprintf("job-%d", job.ID), bErr.Error())
				claimErr = bErr.Error()
				break
			}
		}
		cand, err := c.store.GetByID(job.MemoryID)
		if err != nil {
			recordFailure(job, "", fmt.Sprintf("job-%d", job.ID), err.Error())
			continue
		}
		if cand == nil || cand.Status != "active" {
			_ = c.store.CompleteJob(job)
			delete(failedByJob, job.ID)
			continue
		}
		prompt, err := c.buildCandidatePrompt(*cand)
		if err != nil {
			recordFailure(job, cand.Scope, cand.Key, err.Error())
			continue
		}
		dec, err := c.callDecisionLLM(ctx, cfg, prompt)
		if err != nil {
			recordFailure(job, cand.Scope, cand.Key, err.Error())
			reports = append(reports, CurateActionReport{MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "error", Error: err.Error()})
			continue
		}
		rep, err := c.applyDecision(*cand, cfg, dec)
		if err != nil {
			recordFailure(job, cand.Scope, cand.Key, err.Error())
			reports = append(reports, CurateActionReport{MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "error", Error: err.Error()})
			continue
		}
		_ = c.store.CompleteJob(job)
		delete(failedByJob, job.ID)
		processed++
		reports = append(reports, rep)
	}
	lastErr := claimErr
	if lastErr == "" {
		for _, id := range slices.Backward(failedOrder) {
			if msg, ok := failedByJob[id]; ok {
				lastErr = msg
				break
			}
		}
	}
	if processed > 0 || lastErr != "" {
		c.recordRunStats(processed, lastErr)
	}
	return reports, nil
}

// RunPending executes curation on queued jobs (or previews active items if dryRun is true).
func (c *Curator) RunPending(ctx context.Context, limit int, dryRun, includeAll bool) ([]CurateActionReport, error) {
	cfg := c.currentConfig()
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.Model == "" {
		return nil, newMemoryErr("curator is not configured or is disabled (run `fleet memory curator setup`)", 400)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	if dryRun {
		return c.dryRunEvaluate(ctx, cfg, limit, includeAll)
	}
	c.drainMu.Lock()
	defer c.drainMu.Unlock()
	_, _ = c.store.ResetFailedJobs()
	if includeAll {
		if _, err := c.store.EnqueueAllActive([]string{"preference", "feedback"}); err != nil {
			return nil, err
		}
	}
	return c.drainQueueLocked(ctx, limit)
}

func (c *Curator) dryRunEvaluate(ctx context.Context, cfg CuratorConfig, limit int, includeAll bool) ([]CurateActionReport, error) {
	var cands []Item
	var err error
	if includeAll {
		cands, err = c.store.List(SearchFilter{Kind: "feedback", Limit: limit})
		if err == nil && len(cands) < limit {
			prefs, pErr := c.store.List(SearchFilter{Kind: "preference", Limit: limit - len(cands)})
			if pErr == nil {
				cands = append(cands, prefs...)
			}
		}
	} else {
		// Evaluate active items whose IDs are currently in curation_jobs without claiming them.
		cands, err = c.store.QueuedCandidates(limit)
	}
	if err != nil {
		return nil, err
	}
	reports := make([]CurateActionReport, 0, len(cands))
	for _, cand := range cands {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return reports, ctxErr
		}
		prompt, pErr := c.buildCandidatePrompt(cand)
		if pErr != nil {
			return reports, pErr
		}
		dec, llmErr := c.callDecisionLLM(ctx, cfg, prompt)
		if llmErr != nil {
			reports = append(reports, CurateActionReport{MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "error", Error: llmErr.Error()})
			continue
		}
		ts, tk, _, _, _, _ := normalizeDecisionFields(cand, dec)
		if dec.Action == "promote_global" {
			ts = "global"
		}
		reports = append(reports, CurateActionReport{
			MemoryScope: cand.Scope,
			MemoryKey:   cand.Key,
			Action:      dec.Action,
			TargetScope: ts,
			TargetKey:   tk,
			Applied:     false,
			Reason:      dec.Reason,
		})
	}
	return reports, nil
}
