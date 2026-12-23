package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	DefaultOpenAIURL = "https://api.openai.com/v1"

	DefaultReflectTokenThreshold = 12000
	DefaultDecayInterval         = time.Hour
)

// ReflectorConfig holds worker settings. The assistant owns models and credentials.
type ReflectorConfig struct {
	Enabled               bool   `json:"enabled"`
	ReflectTokenThreshold int    `json:"reflect_token_threshold,omitempty"`
	UpdatedAt             string `json:"updated_at,omitempty"`
}

// ReflectorModels is the non-secret view of the assistant's memory roles.
type ReflectorModels struct {
	Configured     bool   `json:"configured"`
	Provider       string `json:"provider"`
	BaseURL        string `json:"base_url"`
	Model          string `json:"model"`
	ObserverModel  string `json:"observer_model,omitempty"`
	APIKeyHint     string `json:"api_key_hint"`
	ZDR            bool   `json:"zdr"`
	DataCollection string `json:"data_collection,omitempty"`
}

// ReflectorStatus reports non-secret configuration, backlog counts, and health metrics.
type ReflectorStatus struct {
	ReflectorModels
	Enabled                 bool   `json:"enabled"`
	ReflectTokenThreshold   int    `json:"reflect_token_threshold"`
	PendingJobs             int    `json:"pending_jobs"`
	FailedJobs              int    `json:"failed_jobs"`
	UnreflectedObservations int    `json:"unreflected_observations"`
	UnreflectedTokens       int    `json:"unreflected_tokens"`
	LastRunAt               string `json:"last_run_at,omitempty"`
	LastDecayAt             string `json:"last_decay_at,omitempty"`
	LastError               string `json:"last_error,omitempty"`
	ProcessedCount          int    `json:"processed_count"`
}

// ObserveInput supplies raw transcript text (from an Assistant topic or coding-agent session) for Observer compression.
type ObserveInput struct {
	Scope      string
	SourceKind string // assistant_topic | agent_session
	SourceID   string
	AfterSeq   int64
	ThroughSeq int64
	Transcript string
}

// ReflectReport summarizes one Reflector consolidation pass on a scope.
type ReflectReport struct {
	Scope               string   `json:"scope"`
	ObservationsRead    int      `json:"observations_read"`
	NodesCreated        int      `json:"nodes_created"`
	NodesUpdated        int      `json:"nodes_updated"`
	ContradictionsFound int      `json:"contradictions_found"`
	WikiCandidates      []string `json:"wiki_candidates,omitempty"`
	Error               string   `json:"error,omitempty"`
}

// WikiGraduationCandidate describes a dense cluster of observations/nodes ready to compile into wiki/*.md.
type WikiGraduationCandidate struct {
	Scope   string `json:"scope"`
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Section string `json:"section"` // concepts | comparisons | entities
	Summary string `json:"summary"`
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

// Reflector manages the unified background Observer, Reflector, and hourly Decay sweep.
type Reflector struct {
	store      *Store
	configPath string
	chat       ReflectorChat

	mu          sync.Mutex
	drainMu     sync.Mutex
	cfg         ReflectorConfig
	lastRunAt   string
	lastDecayAt string
	lastError   string
	processed   int

	onEvent       func(kind, scope, key, detail string)
	onWikiCompile func(ctx context.Context, cand WikiGraduationCandidate)

	notifyCh chan struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	running  bool
}

// NewReflector constructs a Reflector, migrating legacy curator.json into reflector.json if present.
func NewReflector(store *Store, configPath string) *Reflector {
	r := &Reflector{
		store:      store,
		configPath: configPath,
		notifyCh:   make(chan struct{}, 1),
	}
	loadJSONConfigFile(configPath, &r.cfg)
	if _, err := os.Stat(configPath); configPath != "" && os.IsNotExist(err) {
		legacyPath := filepath.Join(filepath.Dir(configPath), "curator.json")
		if _, err := os.Stat(legacyPath); err == nil {
			loadJSONConfigFile(legacyPath, &r.cfg)
			if r.cfg.ReflectTokenThreshold <= 0 {
				r.cfg.ReflectTokenThreshold = DefaultReflectTokenThreshold
			}
			_ = r.saveConfigLocked()
		}
	}
	if r.cfg.ReflectTokenThreshold <= 0 {
		r.cfg.ReflectTokenThreshold = DefaultReflectTokenThreshold
	}
	return r
}

// SetChat connects the worker to the assistant daemon.
func (r *Reflector) SetChat(chat ReflectorChat) {
	r.mu.Lock()
	r.chat = chat
	r.mu.Unlock()
}

// SetOnEvent registers an optional callback for memory lifecycle events.
func (r *Reflector) SetOnEvent(fn func(kind, scope, key, detail string)) {
	r.mu.Lock()
	r.onEvent = fn
	r.mu.Unlock()
}

// SetOnWikiCompile registers an optional callback invoked when Reflector graduates a dense cluster to wiki/.
func (r *Reflector) SetOnWikiCompile(fn func(ctx context.Context, cand WikiGraduationCandidate)) {
	r.mu.Lock()
	r.onWikiCompile = fn
	r.mu.Unlock()
}

func (r *Reflector) emitEvent(kind, scope, key, detail string) {
	r.mu.Lock()
	fn := r.onEvent
	r.mu.Unlock()
	if fn != nil {
		fn(kind, scope, key, detail)
	}
}

func (r *Reflector) saveConfigLocked() error {
	if r.configPath == "" {
		return nil
	}
	data, err := json.MarshalIndent(r.cfg, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(r.configPath, append(data, '\n'), 0o600, nil, nil)
	return err
}

// Config returns a copy of the current ReflectorConfig.
func (r *Reflector) Config() ReflectorConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

// Configure validates, optionally tests, and saves ReflectorConfig.
func (r *Reflector) Configure(ctx context.Context, cfg ReflectorConfig, testFirst bool) (ReflectorStatus, error) {
	if cfg.Enabled && testFirst {
		if _, err := r.callChatJSON(ctx, ReflectorRequest{Action: ReflectorProbe, System: `Return JSON {"ok": true}.`, User: "Health check."}); err != nil {
			return ReflectorStatus{}, newMemoryErr("reflector preflight failed: "+err.Error(), 400)
		}
	}
	r.mu.Lock()
	if cfg.ReflectTokenThreshold <= 0 {
		cfg.ReflectTokenThreshold = r.cfg.ReflectTokenThreshold
	}
	cfg.UpdatedAt = registry.NowISO()
	r.cfg = cfg
	r.lastError = ""
	saveErr := r.saveConfigLocked()
	r.mu.Unlock()
	if saveErr != nil {
		return ReflectorStatus{}, saveErr
	}
	if cfg.Enabled {
		r.Notify()
	}
	return r.Status(ctx), nil
}

// Disable turns off background reflection while preserving the worker threshold.
func (r *Reflector) Disable() (ReflectorStatus, error) {
	r.mu.Lock()
	r.cfg.Enabled = false
	r.cfg.UpdatedAt = registry.NowISO()
	saveErr := r.saveConfigLocked()
	r.mu.Unlock()
	if saveErr != nil {
		return ReflectorStatus{}, saveErr
	}
	return r.Status(context.Background()), nil
}

// Status returns non-secret configuration, backlog counts, and health metrics.
func (r *Reflector) Status(ctx context.Context) ReflectorStatus {
	r.mu.Lock()
	cfg := r.cfg
	lastRun := r.lastRunAt
	lastDecay := r.lastDecayAt
	lastErr := r.lastError
	proc := r.processed
	r.mu.Unlock()

	var pendingJobs, failedJobs, unrefObs, unrefTok int
	if r.store != nil {
		if st, err := r.store.Stats(); err == nil {
			pendingJobs = st.PendingJobs
			failedJobs = st.FailedJobs
			unrefObs = st.UnreflectedObservations
			unrefTok = st.UnreflectedTokens
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	info, err := r.request(ctx, ReflectorRequest{Action: ReflectorInfo})
	if err != nil && cfg.Enabled {
		lastErr = cmp.Or(lastErr, err.Error())
	}
	return ReflectorStatus{
		ReflectorModels:         info.ReflectorModels,
		Enabled:                 cfg.Enabled,
		ReflectTokenThreshold:   cmp.Or(cfg.ReflectTokenThreshold, DefaultReflectTokenThreshold),
		PendingJobs:             pendingJobs,
		FailedJobs:              failedJobs,
		UnreflectedObservations: unrefObs,
		UnreflectedTokens:       unrefTok,
		LastRunAt:               lastRun,
		LastDecayAt:             lastDecay,
		LastError:               lastErr,
		ProcessedCount:          proc,
	}
}

// Start launches the background Reflector + hourly Decay loop.
func (r *Reflector) Start(parent context.Context) {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	r.cancel = cancel
	r.running = true
	r.wg.Add(1)
	r.mu.Unlock()

	go r.loop(ctx)
	r.Notify()
}

// Stop halts the background loop and waits for exit.
func (r *Reflector) Stop() {
	r.mu.Lock()
	if !r.running {
		r.mu.Unlock()
		return
	}
	cancel := r.cancel
	r.cancel = nil
	r.running = false
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	r.wg.Wait()
}

// Notify wakes the background Reflector loop.
func (r *Reflector) Notify() {
	select {
	case r.notifyCh <- struct{}{}:
	default:
	}
}

func (r *Reflector) loop(ctx context.Context) {
	defer r.wg.Done()
	reflectTicker := time.NewTicker(5 * time.Minute)
	decayTicker := time.NewTicker(DefaultDecayInterval)
	defer reflectTicker.Stop()
	defer decayTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-r.notifyCh:
			select {
			case <-ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
			}
			_, _ = r.ReflectPending(ctx, "", false)
		case <-reflectTicker.C:
			_, _ = r.ReflectPending(ctx, "", false)
		case <-decayTicker.C:
			if r.store != nil {
				if _, err := r.store.RunDecaySweep(time.Now().UTC()); err == nil {
					r.mu.Lock()
					r.lastDecayAt = registry.NowISO()
					r.mu.Unlock()
					_, _ = r.store.PruneReflectedObservations(30)
				}
			}
		}
	}
}

// ObserveTranscript compresses a raw Assistant topic or coding-agent session slice into dated observations.
// When the LLM is disabled, it stores a deterministic compact fallback observation so nothing is lost.
func (r *Reflector) ObserveTranscript(ctx context.Context, in ObserveInput) ([]Observation, error) {
	if r == nil || r.store == nil {
		return nil, newMemoryErr("memory store unavailable", 503)
	}
	raw := strings.TrimSpace(in.Transcript)
	if raw == "" || in.ThroughSeq <= in.AfterSeq {
		return nil, nil
	}
	scope := cmp.Or(strings.TrimSpace(in.Scope), "assistant")
	cfg := r.Config()

	var items []observedBullet
	if cfg.Enabled {
		parsed, err := r.callObserverLLM(ctx, scope, raw)
		if err == nil && len(parsed) > 0 {
			items = parsed
		}
	}
	if len(items) == 0 {
		// Deterministic lightweight compression fallback when LLM is off or unavailable.
		summary := TruncateRunes(strings.Join(strings.Fields(raw), " "), 420)
		items = []observedBullet{{
			Priority: "med",
			Body:     summary,
		}}
	}

	var stored []Observation
	for i, b := range items {
		if strings.TrimSpace(b.Body) == "" {
			continue
		}
		after := in.AfterSeq
		through := in.ThroughSeq
		if len(items) > 1 && i > 0 {
			// Keep uniqueness per bullet while preserving monotonic through_seq.
			after = in.AfterSeq + int64(i)
			if after >= through {
				through = after + 1
			}
		}
		obs, inserted, err := r.store.AddObservation(ObservationParams{
			Scope:        scope,
			SourceKind:   cmp.Or(in.SourceKind, "assistant_topic"),
			SourceID:     in.SourceID,
			Priority:     b.Priority,
			ReferencedAt: b.ReferencedAt,
			Body:         b.Body,
			AfterSeq:     after,
			ThroughSeq:   through,
		})
		if err != nil {
			return stored, err
		}
		if inserted {
			stored = append(stored, obs)
		}
	}
	if len(stored) > 0 {
		r.Notify()
	}
	return stored, nil
}

// ReflectPending consolidates unreflected observations into memory_nodes + memory_edges with zero approvals.
// When force is false, only scopes reaching ReflectTokenThreshold (or older than 30m) are reflected.
func (r *Reflector) ReflectPending(ctx context.Context, targetScope string, force bool) ([]ReflectReport, error) {
	if r == nil || r.store == nil {
		return nil, newMemoryErr("memory store unavailable", 503)
	}
	r.drainMu.Lock()
	defer r.drainMu.Unlock()

	cfg := r.Config()
	if !cfg.Enabled && !force {
		return nil, nil
	}
	pol, err := r.store.GetPolicy()
	if err != nil || !pol.Enabled {
		return nil, err
	}

	scopes, err := r.store.UnreflectedScopes()
	if err != nil {
		return nil, err
	}
	threshold := cmp.Or(cfg.ReflectTokenThreshold, DefaultReflectTokenThreshold)
	cutoff := time.Now().UTC().Add(-30 * time.Minute)
	var reports []ReflectReport

	for _, sc := range scopes {
		if targetScope != "" && sc.Scope != targetScope {
			continue
		}
		if !force && sc.TokenEst < threshold {
			if ts, pErr := parseFlexTime(sc.OldestAt); pErr != nil || ts.After(cutoff) {
				continue
			}
		}
		rep := r.reflectScope(ctx, sc.Scope)
		reports = append(reports, rep)
		if rep.Error != "" {
			r.recordError(rep.Error)
		} else {
			r.mu.Lock()
			r.lastRunAt = registry.NowISO()
			r.lastError = ""
			r.processed += rep.NodesCreated + rep.NodesUpdated
			r.mu.Unlock()
		}
	}
	// Drain any pending reflect_scope jobs that now have zero unreflected observations.
	for {
		j, jErr := r.store.ClaimNextJob("reflect_scope")
		if jErr != nil || j == nil {
			break
		}
		_ = r.store.FinishJob(j.ID, j.ClaimGen, nil)
	}
	return reports, nil
}

func (r *Reflector) reflectScope(ctx context.Context, scope string) ReflectReport {
	rep := ReflectReport{Scope: scope}
	unref := true
	obs, err := r.store.ListObservations(ObservationFilter{
		Scope:       scope,
		Unreflected: &unref,
		Limit:       40,
	})
	if err != nil {
		rep.Error = err.Error()
		return rep
	}
	if len(obs) == 0 {
		return rep
	}
	rep.ObservationsRead = len(obs)

	existing, err := r.store.List(SearchFilter{
		Scopes:         []string{scope, "global"},
		IncludeDormant: true,
		Limit:          40,
	})
	if err != nil {
		rep.Error = err.Error()
		return rep
	}

	plan, err := r.callReflectorLLM(ctx, scope, obs, existing)
	if err != nil {
		rep.Error = err.Error()
		return rep
	}

	writes := make([]ReconcileWrite, 0, len(plan.Nodes))
	obsIDs := make([]int64, 0, len(obs))
	for _, o := range obs {
		obsIDs = append(obsIDs, o.ID)
	}
	primaryObsID := obs[0].ID

	for _, n := range plan.Nodes {
		if strings.TrimSpace(n.Key) == "" || strings.TrimSpace(n.Body) == "" {
			continue
		}
		wScope := cmp.Or(strings.TrimSpace(n.Scope), scope)
		links := make([]EdgeInput, 0, len(n.Links))
		for _, lk := range n.Links {
			links = append(links, EdgeInput{
				Rel:         lk.Rel,
				TargetScope: cmp.Or(lk.TargetScope, wScope),
				TargetKey:   lk.TargetKey,
				Reason:      lk.Reason,
			})
		}
		writes = append(writes, ReconcileWrite{
			Scope:      wScope,
			Key:        n.Key,
			Kind:       cmp.Or(n.Kind, "project"),
			Status:     cmp.Or(n.Status, "active"),
			ValidUntil: n.ValidUntil,
			Summary:    n.Summary,
			Body:       n.Body,
			Source:     "reflector",
			Reason:     cmp.Or(n.Reason, "reflected_from_observations"),
			Links:      links,
			Evidence: []AddEvidenceParams{{
				ObservationID: primaryObsID,
				SourceKind:    "observation",
				Excerpt:       TruncateRunes(obs[0].Body, 240),
			}},
		})
	}

	if len(writes) > 0 {
		results, rErr := r.store.Reconcile(writes, "lighthouse", "reflector")
		if rErr != nil {
			rep.Error = rErr.Error()
			return rep
		}
		for _, res := range results {
			switch res.Action {
			case "created":
				rep.NodesCreated++
				r.emitEvent("reflect_created", res.Scope, res.Key, "reflector created node")
			case "updated":
				rep.NodesUpdated++
				r.emitEvent("reflect_updated", res.Scope, res.Key, "reflector updated node")
			case "contradiction":
				rep.ContradictionsFound++
				r.emitEvent("contradiction", res.Scope, res.Key, "reflector flagged conflict with pinned node")
			}
		}
	}

	for _, sup := range plan.Supersede {
		if sup.NewKey == "" || sup.OldKey == "" {
			continue
		}
		nScope := cmp.Or(sup.NewScope, scope)
		oScope := cmp.Or(sup.OldScope, scope)
		_, _ = r.store.AddEdge(nScope, sup.NewKey, "supersedes", oScope, sup.OldKey, 1.0, sup.Reason, "reflector", "")
		_ = r.store.Delete(oScope, sup.OldKey, false, "lighthouse", "reflector", "", cmp.Or(sup.Reason, "superseded_by_"+sup.NewKey))
	}

	r.mu.Lock()
	wikiFn := r.onWikiCompile
	r.mu.Unlock()
	for _, wc := range plan.WikiCandidates {
		if strings.TrimSpace(wc.Slug) == "" {
			continue
		}
		wc.Scope = scope
		rep.WikiCandidates = append(rep.WikiCandidates, wc.Slug)
		if wikiFn != nil {
			wikiFn(ctx, wc)
		}
	}

	_ = r.store.MarkObservationsReflected(obsIDs)
	return rep
}

func (r *Reflector) recordError(msg string) {
	r.mu.Lock()
	r.lastRunAt = registry.NowISO()
	r.lastError = msg
	r.mu.Unlock()
}
