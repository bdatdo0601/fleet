package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/slackerplugin"
	"github.com/bdatdo0601/fleet/internal/system"
)

const maxPluginBundleBytes = 128 << 20 // 128 MiB

var (
	pluginInstallAgentFn   = defaultServerInstallPluginAgent
	pluginRestartAgentFn   = defaultServerRestartPluginAgent
	pluginUninstallAgentFn = defaultServerUninstallPluginAgent
	pluginOnboardRunner    plugins.CmdRunner
	pluginReleaseFetcher   *plugins.ReleaseFetcher
)

// PluginDoctorEntry describes the health check result for one plugin on the lighthouse.
type PluginDoctorEntry struct {
	Name          string                       `json:"name"`
	Subdomain     string                       `json:"subdomain,omitempty"`
	HealthURL     string                       `json:"health_url,omitempty"`
	StatusCode    int                          `json:"status_code,omitempty"`
	Healthy       bool                         `json:"healthy"`
	Error         string                       `json:"error,omitempty"`
	ReleaseTag    string                       `json:"release_tag,omitempty"`
	Prerequisites []plugins.PrerequisiteResult `json:"prerequisites,omitempty"`
}

// PluginUpdateEntry describes the update outcome for one plugin on the lighthouse.
type PluginUpdateEntry struct {
	Name          string                   `json:"name"`
	OldTag        string                   `json:"old_tag,omitempty"`
	NewTag        string                   `json:"new_tag,omitempty"`
	Updated       bool                     `json:"updated"`
	SkippedReason string                   `json:"skipped_reason,omitempty"`
	Plugin        *plugins.InstalledPlugin `json:"plugin,omitempty"`
	Error         string                   `json:"error,omitempty"`
}

type pluginManager struct {
	fleet    *core.Fleet
	storeMgr *pluginStoreManager
	bridge   *AssistantBridge
	logW     io.Writer
	opsMu    sync.Mutex
	sync     pluginSyncState
}

func (m *pluginManager) notifyAssistantPluginsChanged(ctx context.Context) {
	if m == nil {
		return
	}
	if m.fleet != nil {
		if m.fleet.PluginStreams != nil {
			m.fleet.PluginStreams.Reload()
		}
		m.fleet.NotifyEdgeStateChanged()
	}
	if m.bridge == nil {
		return
	}
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = m.bridge.ReloadPlugins(reqCtx)
}

func shouldManagePluginUserAgent(stateDir string, inst plugins.InstalledPlugin) bool {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || system.IsRoot() {
		return false
	}
	if filepath.Clean(stateDir) != filepath.Clean(paths.StateDir()) {
		return false
	}
	return inst.Manifest.Service != nil && len(inst.Manifest.Service.Command) > 0
}

func shouldUseCorePluginDaemon(name string) bool {
	if !plugins.IsCoreBootPlugin(name) {
		return false
	}
	return system.DaemonInstalled(paths.PluginLabelFor(name)) || system.DaemonInstalled(paths.SyncLabel)
}

func requestCorePluginDaemonAction(stateDir, name, action string) error {
	req, err := core.RequestPluginDaemonSync(stateDir, name, action, "server_"+action)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := core.WaitForPluginDaemonStatus(ctx, stateDir, req.ID, 20*time.Second)
	if err != nil {
		return err
	}
	if st != nil && !st.OK {
		return fmt.Errorf("core plugin daemon %s failed for %s: %s", action, name, cmp.Or(st.Error, "unknown error"))
	}
	return nil
}

func defaultServerInstallPluginAgent(stateDir string, inst plugins.InstalledPlugin) error {
	if !shouldManagePluginUserAgent(stateDir, inst) {
		return nil
	}
	if shouldUseCorePluginDaemon(inst.Manifest.Name) {
		return requestCorePluginDaemonAction(stateDir, inst.Manifest.Name, core.PluginDaemonActionReconcile)
	}
	binPath := paths.InstalledBinaryPath()
	if _, err := os.Stat(binPath); err != nil {
		if exe, eErr := os.Executable(); eErr == nil {
			binPath = exe
		}
	}
	return system.InstallUserAgent(system.AgentOpts{
		Label:     paths.PluginLabelFor(inst.Manifest.Name),
		Args:      []string{binPath, "plugin", "run", "--state-dir", stateDir, inst.Manifest.Name},
		LogPath:   paths.PluginLogPath(stateDir, inst.Manifest.Name),
		WorkDir:   inst.Dir,
		KeepAlive: true,
	})
}

func defaultServerRestartPluginAgent(stateDir string, inst plugins.InstalledPlugin) error {
	if !shouldManagePluginUserAgent(stateDir, inst) {
		return nil
	}
	if shouldUseCorePluginDaemon(inst.Manifest.Name) {
		return requestCorePluginDaemonAction(stateDir, inst.Manifest.Name, core.PluginDaemonActionRestart)
	}
	label := paths.PluginLabelFor(inst.Manifest.Name)
	if system.UserAgentLoaded(label) {
		return system.StartUserAgent(label)
	}
	return defaultServerInstallPluginAgent(stateDir, inst)
}

func defaultServerUninstallPluginAgent(stateDir, name string) error {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || system.IsRoot() {
		return nil
	}
	if filepath.Clean(stateDir) != filepath.Clean(paths.StateDir()) {
		return nil
	}
	if shouldUseCorePluginDaemon(name) {
		return requestCorePluginDaemonAction(stateDir, name, core.PluginDaemonActionUninstall)
	}
	return system.UninstallUserAgent(paths.PluginLabelFor(name))
}

func mapPluginErr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*core.FleetError](err); ok {
		return err
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "is not installed"):
		return &core.FleetError{Msg: msg, Status: http.StatusNotFound}
	case strings.Contains(msg, "already claimed"):
		return &core.FleetError{Msg: msg, Status: http.StatusConflict}
	case strings.Contains(msg, "invalid "),
		strings.Contains(msg, "is required"),
		strings.Contains(msg, "missing "),
		strings.Contains(msg, "escapes"),
		strings.Contains(msg, "unsupported"),
		strings.Contains(msg, "exceeds"),
		strings.Contains(msg, "parse plugin manifest"),
		strings.Contains(msg, "must target loopback"),
		strings.Contains(msg, "is reserved"),
		strings.Contains(msg, "does not declare"):
		return &core.FleetError{Msg: msg, Status: http.StatusBadRequest}
	default:
		return err
	}
}

func detectFleetDomain(fleet *core.Fleet) string {
	if envDom := strings.TrimSpace(os.Getenv("FLEET_DOMAIN")); envDom != "" {
		return envDom
	}
	if fleet != nil {
		if cfg, err := fleet.TLSConfig(); err == nil && cfg != nil && strings.TrimSpace(cfg.Domain) != "" {
			return strings.TrimSpace(cfg.Domain)
		}
	}
	return ""
}

func registerPluginRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	storeMgr *pluginStoreManager,
	bridge *AssistantBridge,
	logW io.Writer,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mgr := &pluginManager{
		fleet:    fleet,
		storeMgr: storeMgr,
		bridge:   bridge,
		logW:     logW,
	}
	if fleet != nil && fleet.OnPluginUpdateCheck == nil {
		fleet.OnPluginUpdateCheck = mgr.triggerCheck
	}
	mux.HandleFunc("GET /v1/plugins", route(false, mgr.handleList))
	mux.HandleFunc("GET /v1/plugins/doctor", route(false, mgr.handleDoctor))
	mux.HandleFunc("GET /v1/plugins/{name}", route(false, mgr.handleGet))
	mux.HandleFunc("GET /v1/plugins/{name}/config", route(true, mgr.handleGetConfig))
	mux.HandleFunc("PUT /v1/plugins/{name}/config", route(true, mgr.handlePutConfig))
	mux.HandleFunc("POST /v1/plugins/install", route(true, mgr.handleInstall))
	mux.HandleFunc("POST /v1/plugins/setup", route(true, mgr.handleSetup))
	mux.HandleFunc("POST /v1/plugins/update", route(true, mgr.handleUpdate))
	mux.HandleFunc("POST /v1/plugins/check", route(true, mgr.handleCheck))
	mux.HandleFunc("POST /v1/plugins/{name}/restart", route(true, mgr.handleRestart))
	mux.HandleFunc("DELETE /v1/plugins/{name}", route(true, mgr.handleRemove))
}

func (m *pluginManager) handleList(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
	list, err := plugins.LoadAll(m.fleet.Root)
	if err != nil {
		return err
	}
	if list == nil {
		list = []plugins.InstalledPlugin{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"plugins": list})
	return nil
}

func (m *pluginManager) handleGet(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	inst, err := plugins.LoadOne(m.fleet.Root, r.PathValue("name"))
	if err != nil {
		return mapPluginErr(err)
	}
	relState, _ := plugins.LoadReleaseState(inst.Dir)
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin":  inst,
		"release": relState,
	})
	return nil
}

func (m *pluginManager) handleDoctor(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	var list []plugins.InstalledPlugin
	if name != "" {
		inst, err := plugins.LoadOne(m.fleet.Root, name)
		if err != nil {
			return mapPluginErr(err)
		}
		list = []plugins.InstalledPlugin{inst}
	} else {
		var err error
		list, err = plugins.LoadAll(m.fleet.Root)
		if err != nil {
			return err
		}
	}

	entries := make([]PluginDoctorEntry, 0, len(list))
	allHealthy := true
	shellPath := plugins.CachedLoginShellPath()
	for _, p := range list {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		st := plugins.CheckHealth(ctx, p, nil)
		prereqs := plugins.CheckPrerequisites(ctx, p, plugins.PrereqCheckOpts{Passive: true, ShellPath: shellPath})
		cancel()
		relSt, _ := plugins.LoadReleaseState(p.Dir)
		healthy := st.Healthy
		errMsg := st.Error
		for _, pr := range prereqs {
			if pr.Status == plugins.PrereqStatusMissing && !pr.Optional {
				healthy = false
				if errMsg == "" {
					errMsg = fmt.Sprintf("missing prerequisite %s: %s", pr.ID, pr.Detail)
				}
			}
		}
		if !healthy {
			allHealthy = false
		}
		entries = append(entries, PluginDoctorEntry{
			Name:          st.Name,
			Subdomain:     st.Subdomain,
			HealthURL:     st.HealthURL,
			StatusCode:    st.StatusCode,
			Healthy:       healthy,
			Error:         errMsg,
			ReleaseTag:    relSt.Tag,
			Prerequisites: prereqs,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"healthy": allHealthy,
		"plugins": entries,
	})
	return nil
}

func (m *pluginManager) installFromJSONRequest(w http.ResponseWriter, r *http.Request) (plugins.InstalledPlugin, plugins.ReleaseState, bool, error) {
	var req struct {
		Target    string `json:"target"`
		Domain    string `json:"domain"`
		AppURL    string `json:"app_url"`
		NoService bool   `json:"no_service"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return plugins.InstalledPlugin{}, plugins.ReleaseState{}, false, err
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return plugins.InstalledPlugin{}, plugins.ReleaseState{}, false, &core.FleetError{Msg: "target is required", Status: http.StatusBadRequest}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	switch bName, bTag, isBuiltin := plugins.ParseBuiltinRef(target); {
	case isBuiltin:
		inst, relState, err := plugins.InstallBuiltin(ctx, m.fleet.Root, bName, bTag, plugins.BuiltinInstallOpts{
			Domain:  cmp.Or(strings.TrimSpace(req.Domain), detectFleetDomain(m.fleet)),
			AppURL:  req.AppURL,
			Fetcher: pluginReleaseFetcher,
		})
		return inst, relState, req.NoService, err
	case func() bool { _, _, ok := plugins.ParseSourceRef(target); return ok }():
		inst, relState, err := plugins.InstallFromRelease(ctx, m.fleet.Root, target, pluginReleaseFetcher)
		return inst, relState, req.NoService, err
	default:
		return plugins.InstalledPlugin{}, plugins.ReleaseState{}, false, &core.FleetError{
			Msg:    "local filesystem paths cannot be installed by path over the API; upload a bundle or specify github:owner/repo or a built-in plugin",
			Status: http.StatusBadRequest,
		}
	}
}

func (m *pluginManager) migrateSlackerOnInstall(ctx context.Context, inst plugins.InstalledPlugin, noService bool) plugins.InstalledPlugin {
	if inst.Manifest.Name != plugins.SlackerPluginName {
		return inst
	}
	migCtx, migCancel := context.WithTimeout(ctx, 30*time.Second)
	migRes, mErr := slackerplugin.MigrateLegacy(migCtx, m.fleet.Root, plugins.PluginDataDir(plugins.SlackerPluginName), inst, pluginOnboardRunner)
	migCancel()
	if mErr != nil || !migRes.Migrated {
		return inst
	}
	if len(migRes.Profiles) > 0 {
		if pErr := plugins.AddManifestSecretsProfiles(m.fleet.Root, plugins.SlackerPluginName, migRes.Profiles...); pErr == nil {
			if updated, lErr := plugins.LoadOne(m.fleet.Root, plugins.SlackerPluginName); lErr == nil {
				inst = updated
			}
		}
	}
	//nolint:contextcheck // launchd helpers manage their own internal bounded command timeout.
	if !noService && system.LaunchdLoaded(paths.SlackerLabel) {
		//nolint:contextcheck // launchd helpers manage their own internal bounded command timeout.
		_ = system.UninstallDaemon(paths.SlackerLabel)
	}
	return inst
}

func (m *pluginManager) handleInstall(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	m.opsMu.Lock()
	defer m.opsMu.Unlock()

	mediaType := ""
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			return &core.FleetError{Msg: "invalid Content-Type header", Status: http.StatusBadRequest}
		}
		mediaType = strings.ToLower(mt)
	}

	var inst plugins.InstalledPlugin
	var relState plugins.ReleaseState
	var noService bool

	if mediaType == "application/gzip" || mediaType == "application/x-gzip" {
		qNoSvc := strings.TrimSpace(r.URL.Query().Get("no_service"))
		noService = qNoSvc == "1" || strings.EqualFold(qNoSvc, "true")
		if r.ContentLength > maxPluginBundleBytes {
			return &core.FleetError{Msg: "plugin bundle too large", Status: http.StatusRequestEntityTooLarge}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPluginBundleBytes)
		var err error
		inst, err = plugins.InstallFromBundle(m.fleet.Root, r.Body)
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				return &core.FleetError{Msg: "plugin bundle too large", Status: http.StatusRequestEntityTooLarge}
			}
			return mapPluginErr(err)
		}
	} else {
		var err error
		inst, relState, noService, err = m.installFromJSONRequest(w, r)
		if err != nil {
			return mapPluginErr(err)
		}
	}

	inst = m.migrateSlackerOnInstall(r.Context(), inst, noService)

	if m.storeMgr != nil {
		m.storeMgr.close(inst.Manifest.Name)
	}
	if m.fleet.Events != nil {
		_ = m.fleet.Events.DeleteWebhookCursor(inst.Manifest.Name)
		_ = m.fleet.Events.DeletePluginStreamCursors(inst.Manifest.Name)
	}
	if !noService {
		if err := pluginInstallAgentFn(m.fleet.Root, inst); err != nil {
			return fmt.Errorf("install LaunchAgent: %w", err)
		}
	}
	m.notifyAssistantPluginsChanged(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin":  inst,
		"release": relState,
	})
	return nil
}

func (m *pluginManager) handleSetup(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	m.opsMu.Lock()
	defer m.opsMu.Unlock()

	var req struct {
		Target         string            `json:"target"`
		Vault          string            `json:"vault"`
		Item           string            `json:"item"`
		Profile        string            `json:"profile"`
		SetupAWS       bool              `json:"setup_aws"`
		ForceRotate    bool              `json:"force_rotate"`
		Overrides      map[string]string `json:"overrides"`
		StartService   bool              `json:"start_service"`
		InstallPrereqs []string          `json:"install_prerequisites,omitempty"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return &core.FleetError{Msg: "target is required", Status: http.StatusBadRequest}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()

	inst, rErr := m.resolveSetupPlugin(ctx, target)
	if rErr != nil {
		return rErr
	}

	var sum plugins.OnboardSummary
	if inst.Manifest.Secrets != nil || len(inst.Manifest.Prerequisites) == 0 {
		var err error
		sum, err = plugins.OnboardSecrets(ctx, m.fleet.Root, inst, plugins.OnboardOpts{
			Vault:       req.Vault,
			Item:        req.Item,
			Profile:     req.Profile,
			SetupAWS:    req.SetupAWS,
			ForceRotate: req.ForceRotate,
			Interactive: false,
			Overrides:   req.Overrides,
			Runner:      pluginOnboardRunner,
		})
		if err != nil {
			if missingErr, ok := errors.AsType[*plugins.MissingRequiredFieldsError](err); ok {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
					"error":          missingErr.Error(),
					"missing_fields": missingErr.Fields,
				})
				return nil
			}
			return mapPluginErr(err)
		}
	}

	checkOpts := plugins.PrereqCheckOpts{
		Passive: true,
		Runner:  pluginOnboardRunner,
	}
	prereqs, pErr := plugins.SetupPrerequisites(ctx, inst, plugins.PrereqSetupOpts{
		PrereqCheckOpts: checkOpts,
		Interactive:     false,
		InstallIDs:      req.InstallPrereqs,
	})
	if pErr != nil {
		return mapPluginErr(pErr)
	}

	if inst.Dir != "" && (strings.TrimSpace(req.Vault) != "" || strings.TrimSpace(req.Item) != "") {
		if uErr := plugins.UpdateManifestSecretsTarget(m.fleet.Root, inst.Manifest.Name, req.Vault, req.Item); uErr != nil {
			return fmt.Errorf("persist secrets target override: %w", uErr)
		}
	}
	if inst.Dir != "" && sum.Profile != "" {
		if pErr := plugins.AddManifestSecretsProfiles(m.fleet.Root, inst.Manifest.Name, sum.Profile); pErr != nil {
			return fmt.Errorf("persist secrets profile: %w", pErr)
		}
	}
	if req.StartService && inst.Dir != "" {
		if refreshed, rErr := plugins.LoadOne(m.fleet.Root, inst.Manifest.Name); rErr == nil {
			inst = refreshed
		}
		if sErr := pluginInstallAgentFn(m.fleet.Root, inst); sErr != nil {
			return fmt.Errorf("install LaunchAgent: %w", sErr)
		}
		m.notifyAssistantPluginsChanged(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary":       sum,
		"prerequisites": prereqs,
	})
	return nil
}

func (m *pluginManager) resolveSetupPlugin(ctx context.Context, target string) (plugins.InstalledPlugin, error) {
	if bName, _, isBuiltin := plugins.ParseBuiltinRef(target); isBuiltin {
		if existing, lErr := plugins.LoadOne(m.fleet.Root, bName); lErr == nil {
			return existing, nil
		}
		mf, bErr := plugins.BuiltinManifest(bName, "latest", "")
		if bErr != nil {
			return plugins.InstalledPlugin{}, mapPluginErr(bErr)
		}
		return plugins.InstalledPlugin{Manifest: mf}, nil
	}
	if _, _, isGH := plugins.ParseSourceRef(target); isGH {
		mf, mErr := plugins.FetchReleaseManifest(ctx, target, pluginReleaseFetcher)
		if mErr != nil {
			return plugins.InstalledPlugin{}, mapPluginErr(mErr)
		}
		return plugins.InstalledPlugin{Manifest: mf}, nil
	}
	inst, lErr := plugins.LoadOne(m.fleet.Root, target)
	if lErr != nil {
		return plugins.InstalledPlugin{}, mapPluginErr(lErr)
	}
	return inst, nil
}

func (m *pluginManager) applyPluginUpdateResults(ctx context.Context, results []plugins.UpdateResult) []PluginUpdateEntry {
	entries := make([]PluginUpdateEntry, 0, len(results))
	anyUpdated := false
	for _, res := range results {
		entry := PluginUpdateEntry{
			Name:          res.Name,
			OldTag:        res.OldTag,
			NewTag:        res.NewTag,
			Updated:       res.Updated,
			SkippedReason: res.SkippedReason,
		}
		if res.Err != nil {
			entry.Error = res.Err.Error()
		} else if res.Updated {
			anyUpdated = true
			p := res.Plugin
			entry.Plugin = &p
			if m.storeMgr != nil {
				m.storeMgr.close(res.Name)
			}
			if sErr := pluginInstallAgentFn(m.fleet.Root, res.Plugin); sErr != nil {
				entry.Error = fmt.Sprintf("restart plugin %s service: %v", res.Name, sErr)
			}
		}
		entries = append(entries, entry)
	}
	if anyUpdated {
		m.notifyAssistantPluginsChanged(ctx)
	}
	return entries
}

func (m *pluginManager) handleUpdate(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	m.opsMu.Lock()
	defer m.opsMu.Unlock()

	var req struct {
		Name string `json:"name"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()

	var results []plugins.UpdateResult
	if name := strings.TrimSpace(req.Name); name != "" {
		res, err := plugins.UpdatePlugin(ctx, m.fleet.Root, name, pluginReleaseFetcher)
		if err != nil {
			return mapPluginErr(err)
		}
		results = []plugins.UpdateResult{res}
	} else {
		var err error
		results, err = plugins.UpdateAll(ctx, m.fleet.Root, pluginReleaseFetcher)
		if err != nil {
			return mapPluginErr(err)
		}
	}

	entries := m.applyPluginUpdateResults(r.Context(), results)
	writeJSON(w, http.StatusOK, map[string]any{"results": entries})
	return nil
}

func (m *pluginManager) handleRestart(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	m.opsMu.Lock()
	defer m.opsMu.Unlock()

	inst, err := plugins.LoadOne(m.fleet.Root, r.PathValue("name"))
	if err != nil {
		return mapPluginErr(err)
	}
	if inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		return &core.FleetError{
			Msg:    fmt.Sprintf("plugin %q does not define a runnable service", inst.Manifest.Name),
			Status: http.StatusBadRequest,
		}
	}
	if err := pluginRestartAgentFn(m.fleet.Root, inst); err != nil {
		return fmt.Errorf("restart plugin %s service: %w", inst.Manifest.Name, err)
	}
	m.notifyAssistantPluginsChanged(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"restarted": true,
		"name":      inst.Manifest.Name,
	})
	return nil
}

func (m *pluginManager) handleRemove(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	m.opsMu.Lock()
	defer m.opsMu.Unlock()

	inst, err := plugins.LoadOne(m.fleet.Root, r.PathValue("name"))
	if err != nil {
		return mapPluginErr(err)
	}
	if inst.Manifest.Name == plugins.PocketIDPluginName {
		if cfg, cErr := auth.LoadConfig(m.fleet.Root); cErr == nil && cfg.Enabled && strings.Contains(strings.ToLower(cfg.Issuer), "auth.") {
			return &core.FleetError{
				Msg:    "cannot remove pocket-id while core edge auth uses it; run 'fleet auth disable' first",
				Status: http.StatusConflict,
			}
		}
	}
	if err := pluginUninstallAgentFn(m.fleet.Root, inst.Manifest.Name); err != nil {
		return fmt.Errorf("uninstall LaunchAgent: %w", err)
	}
	if m.storeMgr != nil {
		m.storeMgr.close(inst.Manifest.Name)
	}
	if m.fleet.Events != nil {
		_ = m.fleet.Events.DeleteWebhookCursor(inst.Manifest.Name)
		_ = m.fleet.Events.DeletePluginStreamCursors(inst.Manifest.Name)
	}
	if err := plugins.Remove(m.fleet.Root, inst.Manifest.Name); err != nil {
		return mapPluginErr(err)
	}
	m.notifyAssistantPluginsChanged(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"removed": true,
		"name":    inst.Manifest.Name,
	})
	return nil
}
