package toolplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/codemode"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/vault"
)

// Opts configures a Tool Plane Service instance.
type Opts struct {
	StateRoot        string
	VaultRoot        string
	Memory           *memory.Store
	Events           *events.Bus
	OPTokenPath      string
	BaseURL          string
	JevGuard         *JevGuard
	Runner           codemode.Runner
	OnCatalogChanged func()
	SessionWait      time.Duration
}

// Service is the unified Fleet Tool Plane owned by `fleet serve`.
// It operates standalone without `fleet-assistant`.
type Service struct {
	stateRoot        string
	packsDir         string
	dataDir          string
	store            *Store
	policy           *PolicyEngine
	approvals        *ApprovalHub
	secretProxy      *SecretProxy
	op               *OnePasswordClient
	jev              *JevGuard
	mcp              *MCPCaller
	runner           codemode.Runner
	vault            *vault.Vault
	memory           *memory.Store
	events           *events.Bus
	httpClient       *http.Client
	onCatalogChanged func()
	sessionWait      time.Duration

	mu          sync.RWMutex
	packs       map[string]Pack
	tools       map[string]ToolDef
	pluginCache map[string][]Pack
}

// Open initializes the Tool Plane, its SQLite store, Obsidian vault, Cedar engine, and initial catalog.
func Open(opts Opts) (*Service, error) {
	root := opts.StateRoot
	if root == "" {
		root = paths.StateDir()
	}
	tpDir := paths.ToolPlaneDir(root)
	packsDir := paths.ToolPlanePacksDir(root)
	dataDir := paths.ToolPlaneDataDir(root)
	for _, d := range []string{tpDir, packsDir, dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	store, err := OpenStore(paths.ToolPlaneDBPath(root))
	if err != nil {
		return nil, err
	}
	vRoot := opts.VaultRoot
	if vRoot == "" {
		vRoot = paths.VaultDir(root)
	}
	v, vErr := vault.OpenVault(vRoot)
	if vErr != nil {
		_ = store.Close()
		return nil, vErr
	}
	opPath := opts.OPTokenPath
	if opPath == "" {
		opPath = paths.OPServiceAccountTokenPath(root)
	}
	wait := max(opts.SessionWait,
		// non-blocking by default unless caller passes wait_sec
		0)
	svc := &Service{
		stateRoot:        root,
		packsDir:         packsDir,
		dataDir:          dataDir,
		store:            store,
		policy:           NewPolicyEngine(),
		approvals:        NewApprovalHub(store, opts.BaseURL),
		op:               &OnePasswordClient{TokenPath: opPath},
		jev:              opts.JevGuard,
		mcp:              &MCPCaller{},
		runner:           opts.Runner,
		vault:            v,
		memory:           opts.Memory,
		events:           opts.Events,
		onCatalogChanged: opts.OnCatalogChanged,
		sessionWait:      wait,
		packs:            make(map[string]Pack),
		tools:            make(map[string]ToolDef),
		pluginCache:      make(map[string][]Pack),
	}
	svc.secretProxy = NewSecretProxy(svc.ResolveAccountSecret)
	_ = svc.ReloadCatalog(context.Background())
	return svc, nil
}

// Close closes Tool Plane resources.
func (svc *Service) Close() error {
	if svc == nil || svc.store == nil {
		return nil
	}
	return svc.store.Close()
}

// Store returns the underlying SQLite store.
func (svc *Service) Store() *Store { return svc.store }

// Vault returns the primary Obsidian vault owned by Tool Plane.
func (svc *Service) Vault() *vault.Vault { return svc.vault }

// Approvals returns the unified HITL ApprovalHub.
func (svc *Service) Approvals() *ApprovalHub { return svc.approvals }

// SecretProxy returns the opaque fltsec_ Fetch Proxy.
func (svc *Service) SecretProxy() *SecretProxy { return svc.secretProxy }

// OnePassword returns the first-class in-memory 1Password client.
func (svc *Service) OnePassword() *OnePasswordClient { return svc.op }

// SetBaseURL sets the mesh HTTPS base URL used in browser approval links.
func (svc *Service) SetBaseURL(baseURL string) {
	if svc != nil && svc.approvals != nil {
		svc.approvals.SetBaseURL(baseURL)
	}
}

// SetOnCatalogChanged sets the callback invoked whenever packs, plugins, or Cedar policies change.
func (svc *Service) SetOnCatalogChanged(fn func()) {
	if svc == nil {
		return
	}
	svc.mu.Lock()
	svc.onCatalogChanged = fn
	svc.mu.Unlock()
}

// ReloadCatalog rebuilds the unified Skill Pack catalog and recompiles Cedar policies.
func (svc *Service) ReloadCatalog(ctx context.Context) error {
	packs := make(map[string]Pack)
	tools := make(map[string]ToolDef)

	addPack := func(pk Pack) {
		pk.Slug = NormalizePackSlug(pk.Slug)
		if pk.Slug == "" {
			return
		}
		pk.ToolCount = len(pk.Tools)
		pk.ReadOnly = allToolsReadOnly(pk.Tools)
		packs[pk.Slug] = pk
		for _, t := range pk.Tools {
			t.Pack = pk.Slug
			tools[t.ID] = t
		}
	}

	// 1. Built-in packs
	for _, pk := range svc.registerBuiltinPacks() {
		addPack(pk)
	}

	// 2. Installed daemon plugins (Manifest v2 EffectivePacks)
	if installed, err := plugins.LoadAll(svc.stateRoot); err == nil {
		for _, inst := range installed {
			for _, pk := range svc.buildPluginPacks(ctx, inst) {
				addPack(pk)
			}
		}
	}

	// 3. Stored Bundle / OpenAPI / GraphQL / MCP packs from DB + disk
	if recs, err := svc.store.ListPackRecords(); err == nil {
		for _, rec := range recs {
			if rec.Runtime == RuntimeBuiltin || rec.Runtime == RuntimeDaemon {
				continue
			}
			svc.hydrateDiskPack(&rec)
			addPack(rec)
		}
	}

	// 4. Recompile Cedar policies
	packList := make([]Pack, 0, len(packs))
	for _, pk := range packs {
		packList = append(packList, pk)
	}
	grants, _ := svc.store.ListGrants()
	rules, _ := svc.store.ListPolicies()
	compileErr := svc.policy.Rebuild(packList, grants, rules)

	svc.mu.Lock()
	svc.packs = packs
	svc.tools = tools
	cb := svc.onCatalogChanged
	svc.mu.Unlock()

	if cb != nil {
		go cb()
	}
	return compileErr
}

func (svc *Service) buildPluginPacks(ctx context.Context, inst plugins.InstalledPlugin) []Pack {
	pDefs := inst.Manifest.EffectivePacks()
	if len(pDefs) == 0 {
		return nil
	}
	out := make([]Pack, 0, len(pDefs))
	for _, pm := range pDefs {
		if !plugins.SupportsCurrentOS(pm.OS) {
			continue
		}
		pk := Pack{
			Slug:        pm.Slug,
			Description: pm.Description,
			Runtime:     RuntimeDaemon,
			PluginName:  inst.Manifest.Name,
			Enabled:     true,
			TrustStatus: "trusted",
			Endpoint:    pm.Endpoint,
			Exposure: ExposureSpec{
				Profile: pm.Exposure.Profile,
				Tags: TagSelector{
					Any: pm.Exposure.Tags.Any,
					All: pm.Exposure.Tags.All,
					Not: pm.Exposure.Tags.Not,
				},
				Repos: pm.Exposure.Repos,
			},
			Approval: ApprovalDefaultSpec{
				Default:              pm.Approval.Default,
				RequireApprovalTools: pm.Approval.RequireApprovalTools,
			},
			Files: make(map[string]string),
		}
		if pk.Description == "" {
			pk.Description = inst.Manifest.Description
		}
		// Load SKILL.md and reference files from skill_dir
		if pm.SkillDir != "" {
			sDir := filepath.Join(inst.Dir, filepath.FromSlash(pm.SkillDir))
			if raw, err := os.ReadFile(filepath.Join(sDir, "SKILL.md")); err == nil {
				pk.SkillContent = string(raw)
			}
			pk.SkillName = extractSkillFrontmatterName(pk.SkillContent, filepath.Base(filepath.FromSlash(pm.SkillDir)))
		}
		// Discover live tools from daemon /mcp endpoint (non-fatal if plugin offline during boot)
		if pm.Endpoint != "" && ctx != nil {
			dCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			if remoteTools, err := svc.mcp.ListTools(dCtx, pm.Endpoint, PrincipalHeaders(Principal{Kind: PrincipalAdmin, ID: "discovery"})); err == nil {
				for _, rt := range remoteTools {
					if !matchAnyGlob(pm.MatchTools, rt.Name) {
						continue
					}
					effect := EffectMutation
					if rt.Annotations.ReadOnlyHint != nil && *rt.Annotations.ReadOnlyHint {
						effect = EffectQuery
					}
					destr := rt.Annotations.DestructiveHint != nil && *rt.Annotations.DestructiveHint
					pk.Tools = append(pk.Tools, ToolDef{
						ID:          pm.Slug + "." + rt.Name,
						Pack:        pm.Slug,
						Name:        rt.Name,
						RemoteName:  rt.Name,
						Description: rt.Description,
						Effect:      effect,
						Destructive: destr,
						InputSchema: rt.InputSchema,
					})
				}
			}
			cancel()
		}
		out = append(out, pk)
	}
	return out
}

func (svc *Service) hydrateDiskPack(pk *Pack) {
	packDir := filepath.Join(svc.packsDir, pk.Slug)
	if raw, err := os.ReadFile(filepath.Join(packDir, "SKILL.md")); err == nil {
		pk.SkillContent = string(raw)
		pk.SkillName = extractSkillFrontmatterName(pk.SkillContent, pk.Slug)
	}
	if _, err := os.Stat(filepath.Join(packDir, "ui", "index.html")); err == nil {
		pk.HasUI = true
	}
	if _, err := os.Stat(filepath.Join(svc.dataDir, pk.Slug+".db")); err == nil {
		pk.HasSQLite = true
	}
	switch pk.Runtime {
	case RuntimeOpenAPI:
		if tools, err := LoadOpenAPIFromFile(*pk, filepath.Join(packDir, "tools", "openapi.json")); err == nil {
			pk.Tools = tools
		}
	case RuntimeGraphQL:
		if tools, err := LoadGraphQLFromFile(*pk, filepath.Join(packDir, "tools", "schema.graphql")); err == nil {
			pk.Tools = tools
		}
	case RuntimeBundle:
		if rawMF, err := os.ReadFile(filepath.Join(packDir, "pack.json")); err == nil {
			var mf BundleManifest
			if json.Unmarshal(rawMF, &mf) == nil {
				pk.Tools = mf.Tools
				if pk.HasSQLite {
					pk.Tools = append(pk.Tools,
						ToolDef{ID: pk.Slug + ".sql_query", Pack: pk.Slug, Name: "sql", Description: "Read-only SQL query on pack SQLite", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"query": strSchema("SELECT SQL")}, "query")},
						ToolDef{ID: pk.Slug + ".sql_exec", Pack: pk.Slug, Name: "sql", Description: "Writable SQL statement on pack SQLite", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"query": strSchema("SQL statement")}, "query")},
					)
				}
			}
		}
	}
}

func extractSkillFrontmatterName(content, fallback string) string {
	trimmed := strings.TrimSpace(content)
	if after, ok := strings.CutPrefix(trimmed, "---"); ok {
		rest := after
		rest = strings.TrimPrefix(rest, "\r\n")
		rest = strings.TrimPrefix(rest, "\n")
		if fm, _, ok := strings.Cut(rest, "\n---"); ok {
			for line := range strings.SplitSeq(fm, "\n") {
				k, val, found := strings.Cut(strings.TrimSpace(line), ":")
				if !found || !strings.EqualFold(strings.TrimSpace(k), "name") {
					continue
				}
				if name := strings.Trim(strings.TrimSpace(val), `"'`); name != "" {
					return name
				}
			}
		}
	}
	return strings.TrimSpace(fallback)
}

func matchAnyGlob(patterns []string, name string) bool {
	if len(patterns) == 0 {
		return true
	}
	low := strings.ToLower(name)
	for _, pat := range patterns {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "*" || p == low {
			return true
		}
		if matched, _ := filepath.Match(p, low); matched {
			return true
		}
	}
	return false
}

// ListPacks returns compact PackSummaries filtered by Cedar for principal.
func (svc *Service) ListPacks(p Principal) []PackSummary {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	out := make([]PackSummary, 0, len(svc.packs))
	for _, pk := range svc.packs {
		if !pk.Enabled {
			continue
		}
		if !svc.policy.CanDiscover(p, pk, ToolDef{Pack: pk.Slug, Effect: EffectQuery}) {
			continue
		}
		out = append(out, PackSummary{
			Slug:        pk.Slug,
			Title:       pk.Title,
			Description: pk.Description,
			Runtime:     string(pk.Runtime),
			PluginName:  pk.PluginName,
			SkillName:   pk.SkillName,
			ToolCount:   pk.ToolCount,
			ReadOnly:    pk.ReadOnly,
			Repos:       pk.Exposure.Repos,
			SHA256:      pk.SHA256,
			HasUI:       pk.HasUI,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// ListAllPacks returns full Pack records for the Admin Web UI.
func (svc *Service) ListAllPacks() []Pack {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	out := make([]Pack, 0, len(svc.packs))
	for _, pk := range svc.packs {
		out = append(out, pk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// ReadPack returns SKILL.md (or a companion file) plus authorized tool signatures for principal.
func (svc *Service) ReadPack(p Principal, slug, file string) (map[string]any, error) {
	svc.mu.RLock()
	pk, ok := svc.packs[NormalizePackSlug(slug)]
	svc.mu.RUnlock()
	if !ok {
		return nil, newErr(404, "pack_not_found", fmt.Sprintf("pack %q not found", slug))
	}
	if !svc.policy.CanDiscover(p, pk, ToolDef{Pack: pk.Slug, Effect: EffectQuery}) {
		return nil, newErr(403, "forbidden", fmt.Sprintf("pack %q is not accessible to this caller", slug))
	}
	content := pk.SkillContent
	if f := strings.TrimSpace(file); f != "" && f != "SKILL.md" {
		if txt, exists := pk.Files[f]; exists {
			content = txt
		} else {
			return nil, newErr(404, "file_not_found", fmt.Sprintf("file %q not found in pack %q", f, slug))
		}
	}
	authTools := make([]ToolDef, 0, len(pk.Tools))
	for _, t := range pk.Tools {
		if svc.policy.CanDiscover(p, pk, t) {
			authTools = append(authTools, t)
		}
	}
	return map[string]any{
		"slug":        pk.Slug,
		"description": pk.Description,
		"runtime":     pk.Runtime,
		"content":     content,
		"tools":       authTools,
		"has_ui":      pk.HasUI,
	}, nil
}

// SearchTools searches authorized tools across packs.
func (svc *Service) SearchTools(p Principal, query, packFilter string, limit int) []ToolDef {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	pf := NormalizePackSlug(packFilter)
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	var hits []ToolDef
	for _, t := range svc.tools {
		if pf != "" && t.Pack != pf {
			continue
		}
		pk := svc.packs[t.Pack]
		if !pk.Enabled || !svc.policy.CanDiscover(p, pk, t) {
			continue
		}
		if len(terms) > 0 {
			hay := strings.ToLower(t.ID + " " + t.Pack + " " + t.Description)
			matched := true
			for _, term := range terms {
				if !strings.Contains(hay, term) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
		}
		hits = append(hits, t)
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].ID < hits[j].ID })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// DescribeTools returns full ToolDefs for 1..20 authorized tool IDs.
func (svc *Service) DescribeTools(p Principal, ids []string) []ToolDef {
	if len(ids) > 20 {
		ids = ids[:20]
	}
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	out := make([]ToolDef, 0, len(ids))
	for _, id := range ids {
		t, ok := svc.tools[strings.TrimSpace(id)]
		if !ok {
			continue
		}
		pk := svc.packs[t.Pack]
		if pk.Enabled && svc.policy.CanDiscover(p, pk, t) {
			out = append(out, t)
		}
	}
	return out
}

// EvaluateSecurityGate runs Cedar (+ optional Jev guard) and returns the three-way decision.
func (svc *Service) EvaluateSecurityGate(ctx context.Context, p Principal, toolID string, args, targetDev map[string]any) PolicyDecision {
	svc.mu.RLock()
	t, ok := svc.tools[toolID]
	pk := svc.packs[t.Pack]
	svc.mu.RUnlock()
	if !ok {
		// Synthetic tool descriptor for cross-machine session actions (fleet.spawn, fleet.message)
		t = ToolDef{ID: toolID, Pack: "fleet", Effect: EffectMutation}
		pk = Pack{Slug: "fleet", Runtime: RuntimeBuiltin, Exposure: ExposureSpec{Profile: "any"}}
	}
	dec := svc.policy.Evaluate(p, pk, t, args, targetDev)
	if dec.Decision == DecisionDeny {
		return dec
	}
	jcfg := svc.store.LoadJevConfig()
	if svc.jev != nil && jcfg.ShouldInspect(toolID) {
		jr := svc.jev.Assess(ctx, jcfg, p, toolID, args)
		dec.JevLabel = jr.Label
		dec.JevProb = jr.Prob
		if jr.Failed {
			dec.Decision = DecisionAsk
			dec.Reason = "jev risk check unavailable (fail-closed): " + jr.Error
			return dec
		}
		if jr.Suspicious >= jcfg.SuspiciousThreshold {
			dec.Decision = DecisionAsk
			dec.WebOnly = true
			dec.Reason = fmt.Sprintf("jev flagged suspicious input (p=%.2f)", jr.Suspicious)
			return dec
		}
		if jr.Label != "safe_routine" || jr.Prob < jcfg.SafeThreshold {
			dec.Decision = DecisionAsk
			dec.Reason = fmt.Sprintf("jev requested review (%s p=%.2f)", jr.Label, jr.Prob)
		}
	}
	return dec
}

// Simulate previews Cedar decisions for the Web UI Access Simulator.
func (svc *Service) Simulate(p Principal, toolID string, args, targetDev map[string]any) PolicyDecision {
	svc.mu.RLock()
	t, ok := svc.tools[toolID]
	pk := svc.packs[t.Pack]
	svc.mu.RUnlock()
	if !ok {
		t = ToolDef{ID: toolID, Pack: "fleet", Effect: EffectMutation}
		pk = Pack{Slug: "fleet", Runtime: RuntimeBuiltin, Exposure: ExposureSpec{Profile: "any"}}
	}
	return svc.policy.Evaluate(p, pk, t, args, targetDev)
}

// CallTool enforces Cedar + Jev, handles HITL approvals, executes the tool, and records audit logs.
// CallToolOptions configures non-interactive execution behavior on CallToolWithOptions.
type CallToolOptions struct {
	NoAsk bool
}

func (svc *Service) CallTool(ctx context.Context, p Principal, toolID string, args map[string]any) (any, error) {
	return svc.CallToolWithOptions(ctx, p, toolID, args, CallToolOptions{})
}

// CallToolWithOptions evaluates Cedar/Jev gates and executes toolID, rejecting DecisionAsk without creating an Approval when opts.NoAsk is true.
func (svc *Service) CallToolWithOptions(ctx context.Context, p Principal, toolID string, args map[string]any, opts CallToolOptions) (any, error) {
	started := time.Now()
	svc.mu.RLock()
	t, ok := svc.tools[strings.TrimSpace(toolID)]
	pk := svc.packs[t.Pack]
	svc.mu.RUnlock()
	if !ok {
		return nil, newErr(404, "tool_not_found", fmt.Sprintf("tool %q not found", toolID))
	}
	if !pk.Enabled {
		return nil, newErr(403, "pack_disabled", fmt.Sprintf("pack %q is disabled", pk.Slug))
	}
	if args == nil {
		args = map[string]any{}
	}
	dec := svc.EvaluateSecurityGate(ctx, p, t.ID, args, nil)
	if dec.Decision == DecisionDeny {
		_ = svc.store.RecordAudit(AuditEntry{PrincipalKind: p.Kind, PrincipalID: p.ID, Device: p.Device, SessionID: p.SessionID, Grant: p.Grant, ToolID: t.ID, Pack: pk.Slug, Decision: DecisionDeny, DurationMs: time.Since(started).Milliseconds(), Error: dec.Reason})
		return nil, newErr(403, "denied", dec.Reason)
	}
	if dec.Decision == DecisionAsk {
		if opts.NoAsk {
			_ = svc.store.RecordAudit(AuditEntry{PrincipalKind: p.Kind, PrincipalID: p.ID, Device: p.Device, SessionID: p.SessionID, Grant: p.Grant, ToolID: t.ID, Pack: pk.Slug, Decision: DecisionAsk, JevLabel: dec.JevLabel, JevProb: dec.JevProb, DurationMs: time.Since(started).Milliseconds(), Error: "not_auto_allowed"})
			return nil, newErr(403, "not_auto_allowed", dec.Reason)
		}
		argsBytes, _ := json.Marshal(args)
		apr, err := svc.approvals.Create(Approval{
			PrincipalKind: p.Kind,
			PrincipalID:   p.ID,
			Device:        p.Device,
			SessionID:     p.SessionID,
			ChannelID:     p.Channel,
			TopicID:       p.TopicID,
			RunID:         p.RunID,
			ToolID:        t.ID,
			Pack:          pk.Slug,
			ArgsJSON:      string(argsBytes),
			Summary:       fmt.Sprintf("%s invokes %s", p.ID, t.ID),
			Reason:        dec.Reason,
			MatchedRules:  dec.MatchedPolicies,
			JevLabel:      dec.JevLabel,
			JevProb:       dec.JevProb,
			WebOnly:       dec.WebOnly,
		})
		if err != nil {
			return nil, err
		}
		_ = svc.store.RecordAudit(AuditEntry{PrincipalKind: p.Kind, PrincipalID: p.ID, Device: p.Device, SessionID: p.SessionID, Grant: p.Grant, ToolID: t.ID, Pack: pk.Slug, Decision: DecisionAsk, JevLabel: dec.JevLabel, JevProb: dec.JevProb})
		return nil, &ApprovalRequiredError{Approval: apr}
	}
	res, err := svc.dispatchAuthorizedTool(ctx, p, pk, t, args)
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	_ = svc.store.RecordAudit(AuditEntry{PrincipalKind: p.Kind, PrincipalID: p.ID, Device: p.Device, SessionID: p.SessionID, Grant: p.Grant, ToolID: t.ID, Pack: pk.Slug, Decision: DecisionAllow, JevLabel: dec.JevLabel, JevProb: dec.JevProb, DurationMs: time.Since(started).Milliseconds(), Error: errStr})
	return res, err
}

func (svc *Service) dispatchAuthorizedTool(ctx context.Context, p Principal, pk Pack, t ToolDef, args map[string]any) (any, error) {
	switch pk.Runtime {
	case RuntimeBuiltin:
		return svc.invokeBuiltinTool(ctx, p, t, args)
	case RuntimeDaemon, RuntimeMCP:
		remoteName := t.RemoteName
		if remoteName == "" {
			remoteName = t.Name
		}
		hdrs := PrincipalHeaders(p)
		if pk.Runtime == RuntimeMCP && svc.secretProxy != nil {
			u, pErr := url.Parse(strings.TrimSpace(pk.Endpoint))
			if pErr != nil || u.Hostname() == "" {
				return nil, newErr(400, "invalid_endpoint", "invalid MCP endpoint URL")
			}
			var allowHosts []string
			if pk.AccountRef != "" {
				if prov, ok, _ := svc.lookupProviderForAccount(pk.AccountRef); ok {
					allowHosts = prov.AllowedHosts
				}
			}
			if _, cErr := svc.secretProxy.checkHost(ctx, u, allowHosts); cErr != nil {
				return nil, cErr
			}
		}
		if pk.AccountRef != "" {
			if secret, prov, err := svc.ResolveAccountSecret(ctx, pk.AccountRef); err == nil {
				if prov.Placement == "" || strings.EqualFold(prov.Placement, "bearer") {
					hdrs["Authorization"] = "Bearer " + secret
				} else if strings.HasPrefix(strings.ToLower(prov.Placement), "header:") {
					hdrs[strings.TrimSpace(prov.Placement[len("header:"):])] = secret
				}
			}
		}
		return svc.mcp.CallTool(ctx, pk.Endpoint, hdrs, remoteName, args)
	case RuntimeBundle:
		return svc.invokeBundleTool(ctx, p, pk, t, args)
	case RuntimeOpenAPI:
		return svc.invokeOpenAPITool(ctx, pk, t, args)
	case RuntimeGraphQL:
		return svc.invokeGraphQLTool(ctx, pk, t, args)
	default:
		return nil, newErr(400, "unsupported_runtime", string(pk.Runtime))
	}
}

type humanApprovedCtxKey struct{}

func withHumanApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, humanApprovedCtxKey{}, true)
}

func isHumanApproved(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(humanApprovedCtxKey{}).(bool)
	return v
}

func principalOwnsApproval(p Principal, apr Approval) bool {
	if p.Kind == PrincipalAdmin {
		return true
	}
	if p.Kind != apr.PrincipalKind {
		return false
	}
	if apr.PrincipalID != "" && p.ID != apr.PrincipalID {
		return false
	}
	if apr.Device != "" && p.Device != apr.Device {
		return false
	}
	if apr.SessionID != "" && p.SessionID != apr.SessionID {
		return false
	}
	return true
}

// ResumeRequest executes a previously approved request_id, strictly trusting only the
// persisted server-side browser/Passkey decision (ignoring any client-supplied approval payload).
func (svc *Service) ResumeRequest(ctx context.Context, p Principal, requestID string) (any, error) {
	apr, ok, err := svc.approvals.Get(requestID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newErr(404, "not_found", fmt.Sprintf("approval %q not found", requestID))
	}
	if !principalOwnsApproval(p, apr) {
		return nil, newErr(403, "approval_forbidden", "caller does not own this approval request")
	}
	switch apr.Status {
	case "pending":
		return nil, &ApprovalRequiredError{Approval: apr}
	case "denied":
		return nil, newErr(403, "approval_denied", "approval was denied: "+apr.DecisionNote)
	case "executing":
		return nil, newErr(409, "already_executing", "approval is already executing")
	case "failed":
		return nil, newErr(409, "approval_failed", "approval previously failed: "+apr.ResultJSON)
	case "consumed":
		var cached any
		if json.Unmarshal([]byte(apr.ResultJSON), &cached) == nil {
			return cached, nil
		}
		return map[string]any{"status": "consumed"}, nil
	case "approved":
		claimed, cErr := svc.approvals.ClaimApproved(apr.ID)
		if cErr != nil {
			return nil, cErr
		}
		if !claimed {
			return nil, newErr(409, "already_executing", "approval was already claimed")
		}
		var args map[string]any
		_ = json.Unmarshal([]byte(apr.ArgsJSON), &args)
		if apr.ToolID == "codemode.exec" || apr.ToolID == "code_exec" {
			lang, _ := args["lang"].(string)
			code, _ := args["code"].(string)
			timeout := time.Duration(intFrom(args, "timeout_sec", 0)) * time.Second
			res, execErr := codemode.Execute(ctx, svc.runner, codemode.ExecRequest{
				Lang:       lang,
				Code:       code,
				Offline:    true,
				Ephemeral:  true,
				StateRoot:  svc.stateRoot,
				Timeout:    timeout,
				Dispatcher: svc.newBridgeDispatcher(p),
			})
			if execErr != nil {
				_ = svc.approvals.MarkFailed(apr.ID, execErr.Error())
				return nil, execErr
			}
			resBytes, _ := json.Marshal(res)
			_ = svc.approvals.MarkConsumed(apr.ID, string(resBytes))
			return res, nil
		}
		svc.mu.RLock()
		t, found := svc.tools[apr.ToolID]
		pk := svc.packs[t.Pack]
		svc.mu.RUnlock()
		if !found {
			_ = svc.approvals.MarkFailed(apr.ID, "tool no longer registered: "+apr.ToolID)
			return nil, newErr(404, "tool_not_found", "tool no longer registered: "+apr.ToolID)
		}
		res, execErr := svc.dispatchAuthorizedTool(withHumanApproved(ctx), p, pk, t, args)
		if execErr != nil {
			_ = svc.approvals.MarkFailed(apr.ID, execErr.Error())
			return nil, execErr
		}
		resBytes, _ := json.Marshal(res)
		_ = svc.approvals.MarkConsumed(apr.ID, string(resBytes))
		return res, nil
	default:
		return nil, newErr(409, "invalid_status", "unexpected approval status "+apr.Status)
	}
}

func (svc *Service) evaluateCodeExecGate(ctx context.Context, p Principal, lang, code string) PolicyDecision {
	if !svc.policy.CanCodeExec(p) {
		return PolicyDecision{
			Decision: DecisionDeny,
			Reason:   "code_exec is not permitted for this principal or grant",
		}
	}
	args := map[string]any{"lang": lang, "code": code}
	// Check custom Cedar invoke rules targeting codemode.exec or code_exec.
	for _, tid := range []string{"codemode.exec", "code_exec"} {
		pk := Pack{Slug: "codemode", Runtime: RuntimeBuiltin, Exposure: ExposureSpec{Profile: "any"}}
		td := ToolDef{ID: tid, Pack: "codemode", Effect: EffectMutation}
		if allowInv, reasons := svc.policy.authorize(p, "invoke", pk, td, args, nil); !allowInv {
			return PolicyDecision{
				Decision:        DecisionDeny,
				MatchedPolicies: reasons,
				Reason:          "denied by Cedar invoke policy for " + tid,
			}
		}
	}
	dec := PolicyDecision{Decision: DecisionAllow, Reason: "allowed by Cedar code_exec policy"}
	jcfg := svc.store.LoadJevConfig()
	if svc.jev != nil && (jcfg.ShouldInspect("code_exec") || jcfg.ShouldInspect("codemode.exec")) {
		jr := svc.jev.Assess(ctx, jcfg, p, "code_exec", args)
		dec.JevLabel = jr.Label
		dec.JevProb = jr.Prob
		if jr.Failed {
			dec.Decision = DecisionAsk
			dec.Reason = "jev risk check unavailable (fail-closed): " + jr.Error
			return dec
		}
		if jr.Suspicious >= jcfg.SuspiciousThreshold {
			dec.Decision = DecisionAsk
			dec.WebOnly = true
			dec.Reason = fmt.Sprintf("jev flagged suspicious code_exec input (p=%.2f)", jr.Suspicious)
			return dec
		}
		if jr.Label != "safe_routine" || jr.Prob < jcfg.SafeThreshold {
			dec.Decision = DecisionAsk
			dec.Reason = fmt.Sprintf("jev requested review for code_exec (%s p=%.2f)", jr.Label, jr.Prob)
		}
	}
	return dec
}

// ExecCode executes Python 3 or Bun TypeScript inside Seatbelt/bwrap bound strictly to caller Principal.
func (svc *Service) ExecCode(ctx context.Context, p Principal, lang, code string, timeout time.Duration) (codemode.ExecResult, error) {
	dec := svc.evaluateCodeExecGate(ctx, p, lang, code)
	if dec.Decision == DecisionDeny {
		return codemode.ExecResult{}, newErr(403, "code_exec_denied", dec.Reason)
	}
	if dec.Decision == DecisionAsk {
		argsBytes, _ := json.Marshal(map[string]any{"lang": lang, "code": code, "timeout_sec": int(timeout.Seconds())})
		apr, err := svc.approvals.Create(Approval{
			PrincipalKind: p.Kind,
			PrincipalID:   p.ID,
			Device:        p.Device,
			SessionID:     p.SessionID,
			ChannelID:     p.Channel,
			TopicID:       p.TopicID,
			RunID:         p.RunID,
			ToolID:        "codemode.exec",
			Pack:          "codemode",
			ArgsJSON:      string(argsBytes),
			Summary:       fmt.Sprintf("%s executes %s code_exec", p.ID, lang),
			Reason:        dec.Reason,
			MatchedRules:  dec.MatchedPolicies,
			JevLabel:      dec.JevLabel,
			JevProb:       dec.JevProb,
			WebOnly:       dec.WebOnly,
		})
		if err != nil {
			return codemode.ExecResult{}, err
		}
		return codemode.ExecResult{}, &ApprovalRequiredError{Approval: apr}
	}
	return codemode.Execute(ctx, svc.runner, codemode.ExecRequest{
		Lang:       lang,
		Code:       code,
		Offline:    true,
		Ephemeral:  true,
		StateRoot:  svc.stateRoot,
		Timeout:    timeout,
		Dispatcher: svc.newBridgeDispatcher(p),
	})
}

func (svc *Service) lookupProviderForAccount(accountID string) (Provider, bool, error) {
	acc, ok, err := svc.store.GetAccount(accountID)
	if err != nil || !ok {
		return Provider{}, false, err
	}
	return svc.store.GetProvider(acc.ProviderID)
}

func (svc *Service) newBridgeDispatcher(p Principal) codemode.Dispatcher {
	return &tpDispatcher{svc: svc, principal: p}
}

type tpDispatcher struct {
	svc       *Service
	principal Principal
}

func (d *tpDispatcher) Search(_ context.Context, query, namespace, _ string, limit int) (any, error) {
	return d.svc.SearchTools(d.principal, query, namespace, limit), nil
}

func (d *tpDispatcher) Info(_ context.Context, names []string, _ string) (any, error) {
	return d.svc.DescribeTools(d.principal, names), nil
}

func (d *tpDispatcher) ReadSkill(_ context.Context, slug, file string) (any, error) {
	return d.svc.ReadPack(d.principal, slug, file)
}

func (d *tpDispatcher) Fetch(ctx context.Context, req codemode.FetchRequest) (codemode.FetchResponse, error) {
	return d.svc.secretProxy.HandleFetch(ctx, req)
}

func (d *tpDispatcher) Call(ctx context.Context, tool string, args map[string]any, pause func() func()) (any, error) {
	res, err := d.svc.CallTool(ctx, d.principal, tool, args)
	if err != nil {
		if aprErr, ok := errors.AsType[*ApprovalRequiredError](err); ok {
			unpause := pause()
			defer unpause()
			return nil, &codemode.CallError{
				Status:      202,
				Code:        "approval_required",
				Message:     aprErr.Error(),
				ApprovalID:  aprErr.Approval.ID,
				ApprovalURL: aprErr.Approval.ApprovalURL,
				Note:        aprErr.Approval.Reason,
			}
		}
		return nil, err
	}
	return res, nil
}

// RefreshPlugin notifies the Tool Plane that a daemon plugin updated its tools or dynamic skills.
func (svc *Service) RefreshPlugin(ctx context.Context, name string) error {
	_ = name
	return svc.ReloadCatalog(ctx)
}

// DeletePack deletes a non-builtin pack record and removes its directory.
func (svc *Service) DeletePack(ctx context.Context, slug string) error {
	clean := NormalizePackSlug(slug)
	if err := svc.store.DeletePackRecord(clean); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(svc.packsDir, clean))
	return svc.ReloadCatalog(ctx)
}
