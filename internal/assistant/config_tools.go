package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// ModelUpdate specifies optional persistent model-slot and routing updates for Engine.UpdateModels.
type ModelUpdate struct {
	DefaultChat *string
	Fast        *string
	Frontier    *string
	Observer    *string
	Reflector   *string
	UI          *string
	Decision    *string
	RoutingMode *string
}

var allowedConfigPatchKeys = map[string]bool{
	"enabled":                   true,
	"zdr":                       true,
	"data_collection":           true,
	"auto_write_dirs":           true,
	"git_auto_commit":           true,
	"observer_threshold_tokens": true,
	"observer_idle_minutes":     true,
	"reflector_threshold_bytes": true,
	"models":                    true,
	"local_llm":                 true,
	"embeddings":                true,
	"transcribe":                true,
	"routing":                   true,
	"topics":                    true,
	"events":                    true,
	"notifications":             true,
	"discord":                   true,
	"sandbox":                   true,
	"hitl":                      true,
}

type preparedConfigPatch struct {
	next           Config
	changes        []string
	probeModels    []string
	probeDecision  string
	discordChanged bool
	vaultChanged   bool
	channelModel   *string
}

func resolveModelSlotInput(raw string, aliases map[string]string, localEnabled bool) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", newErr("model value cannot be empty", http.StatusBadRequest)
	}
	if strings.ContainsAny(clean, " \t\r\n") {
		return "", newErr(fmt.Sprintf("invalid model %q: whitespace is not allowed", raw), http.StatusBadRequest)
	}
	aliasKey := strings.ToLower(strings.TrimPrefix(clean, "/"))
	if mapped, ok := aliases[aliasKey]; ok {
		clean = strings.TrimSpace(mapped)
	} else if mapped, ok := DefaultAliases()[aliasKey]; ok {
		clean = strings.TrimSpace(mapped)
	}
	if strings.EqualFold(clean, "auto") {
		return "", newErr(`"auto" is not a concrete model slug; set routing.mode (hybrid|gate|auto|off) instead and pick a concrete model`, http.StatusBadRequest)
	}
	if replacement, deprecated := legacyAliasUpgrades[clean]; deprecated {
		return "", newErr(fmt.Sprintf("model %q is deprecated; use %q or another active model", clean, replacement), http.StatusBadRequest)
	}
	prov, modelPart, ok := strings.Cut(clean, "/")
	if !ok || strings.TrimSpace(prov) == "" || strings.TrimSpace(modelPart) == "" {
		return "", newErr(fmt.Sprintf("invalid model %q (expected a configured alias like haiku/sonnet/mini/sol/gemini/neon or a provider/model slug)", raw), http.StatusBadRequest)
	}
	if strings.EqualFold(prov, "local") {
		if !localEnabled {
			return "", newErr("local LLM is disabled; enable local_llm.enabled first", http.StatusBadRequest)
		}
		clean = "local/" + strings.TrimSpace(modelPart)
	}
	return clean, nil
}

func resolveChannelModelInput(raw string, aliases map[string]string, localEnabled bool) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", nil
	}
	if strings.EqualFold(clean, "auto") {
		return "auto", nil
	}
	return resolveModelSlotInput(clean, aliases, localEnabled)
}

func resolveRoutingModeInput(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case RoutingModeHybrid, RoutingModeGate, RoutingModeAuto, RoutingModeOff:
		return mode, nil
	default:
		return "", newErr(fmt.Sprintf("invalid routing.mode %q (expected hybrid, gate, auto, or off)", raw), http.StatusBadRequest)
	}
}

func validateTopLevelPatchKeys(patch map[string]any) error {
	seenLower := make(map[string]string, len(patch))
	for rawKey := range patch {
		k := strings.ToLower(strings.TrimSpace(rawKey))
		if prev, dup := seenLower[k]; dup {
			return newErr(fmt.Sprintf("duplicate config key %q (conflicts with %q)", rawKey, prev), http.StatusBadRequest)
		}
		seenLower[k] = rawKey
		// json.Decoder matches field names case-insensitively, so a non-canonical key would bypass exact-key guards.
		if rawKey != k {
			return newErr(fmt.Sprintf("config key %q must be lowercase with no surrounding spaces; use %q", rawKey, k), http.StatusBadRequest)
		}
		switch k {
		case "api_key":
			return newErr("plaintext api_key cannot be set via assistant_config_update; store the key in 1Password and use api_key_op_ref", http.StatusForbidden)
		case "auto_approve", "base_url", "api_key_op_ref", "vault_path", "host_access":
			return newErr(fmt.Sprintf("%s cannot be modified via assistant_config_update; change it in Assistant Settings or CLI", k), http.StatusForbidden)
		case "mcp_servers":
			return newErr("mcp_servers must be managed via mcp_configure and mcp_remove", http.StatusBadRequest)
		case "credentials":
			return newErr("credentials policies cannot be modified via assistant_config_update", http.StatusForbidden)
		case "verify_models", "channel_model":
			continue
		default:
			if !allowedConfigPatchKeys[k] {
				return newErr(fmt.Sprintf("unknown or unsupported assistant config key %q (call assistant_config_get to see valid sections)", rawKey), http.StatusBadRequest)
			}
		}
	}
	return nil
}

var forbiddenNestedConfigKeys = []struct {
	section string
	keys    []string
}{
	{section: "embeddings", keys: []string{"api_key"}},
	{section: "discord", keys: []string{"authorized_user_id", "auto_approve", "bot_token_op_ref", "guild_id"}},
	{section: "transcribe", keys: []string{"command"}},
	{section: "events", keys: []string{"inbox", "trust_rules"}},
	{section: "sandbox", keys: []string{"untrusted_allow_network", "python_bin", "bun_bin"}},
}

func lowercasePatchKeysRecursive(v any) (any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		if arr, isArr := v.([]any); isArr {
			out := make([]any, len(arr))
			for i, elem := range arr {
				norm, err := lowercasePatchKeysRecursive(elem)
				if err != nil {
					return nil, err
				}
				out[i] = norm
			}
			return out, nil
		}
		return v, nil
	}
	out := make(map[string]any, len(m))
	for rawKey, val := range m {
		lowerKey := strings.ToLower(strings.TrimSpace(rawKey))
		if _, exists := out[lowerKey]; exists {
			return nil, newErr(fmt.Sprintf("duplicate nested config key %q", rawKey), http.StatusBadRequest)
		}
		normVal, err := lowercasePatchKeysRecursive(val)
		if err != nil {
			return nil, err
		}
		out[lowerKey] = normVal
	}
	return out, nil
}

func validateNestedForbiddenKeys(patch map[string]any) error {
	normAny, err := lowercasePatchKeysRecursive(patch)
	if err != nil {
		return err
	}
	normPatch, _ := normAny.(map[string]any)
	for _, spec := range forbiddenNestedConfigKeys {
		sub, ok := normPatch[spec.section].(map[string]any)
		if !ok {
			continue
		}
		for _, k := range spec.keys {
			if _, has := sub[k]; has {
				return newErr(spec.section+"."+k+" cannot be changed via assistant_config_update", http.StatusForbidden)
			}
		}
	}
	if err := validateOptionalOPRefValue(normPatch["api_key_op_ref"], "api_key_op_ref"); err != nil {
		return err
	}
	if notif, ok := normPatch["notifications"].(map[string]any); ok {
		if err := validateOptionalOPRefValue(notif["discord_webhook_op_ref"], "notifications.discord_webhook_op_ref"); err != nil {
			return err
		}
		if refs, ok := notif["discord_channel_op_refs"].(map[string]any); ok {
			for ch, raw := range refs {
				if err := validateOptionalOPRefValue(raw, fmt.Sprintf("notifications.discord_channel_op_refs[%q]", ch)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateOptionalOPRefValue(raw any, label string) error {
	if raw == nil {
		return nil
	}
	if s, ok := raw.(string); ok {
		if clean := strings.TrimSpace(s); clean != "" && !strings.HasPrefix(clean, "op://") {
			return newErr(label+" must be an op:// 1Password reference", http.StatusBadRequest)
		}
	}
	return nil
}

func effectiveLocalEnabled(cur Config, patch map[string]any) bool {
	if llm, ok := patch["local_llm"].(map[string]any); ok {
		if en, ok := llm["enabled"].(bool); ok {
			return en
		}
	}
	return cur.LocalLLM.Enabled
}

func effectiveAliasesForPatch(cur Config, modelsPatch map[string]any) (map[string]string, error) {
	aliases := DefaultAliases()
	maps.Copy(aliases, cur.Models.Aliases)
	rawAliases, has := modelsPatch["aliases"]
	if !has {
		return aliases, nil
	}
	am, ok := rawAliases.(map[string]any)
	if !ok {
		return nil, newErr("models.aliases must be an object mapping alias names to model slugs", http.StatusBadRequest)
	}
	for k, v := range am {
		ck := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(k, "/")))
		if ck == "" {
			return nil, newErr("models.aliases key cannot be empty", http.StatusBadRequest)
		}
		if v == nil {
			delete(aliases, ck)
			continue
		}
		sv, ok := v.(string)
		if !ok {
			return nil, newErr(fmt.Sprintf("models.aliases[%q] must be a string or null", k), http.StatusBadRequest)
		}
		sv = strings.TrimSpace(sv)
		if sv == "" {
			delete(aliases, ck)
			continue
		}
		aliases[ck] = sv
	}
	return aliases, nil
}

func normalizeModelsPatch(cur Config, patch map[string]any, localEnabled bool) (map[string]any, []string, string, error) {
	rawModels, has := patch["models"]
	if !has {
		return nil, nil, "", nil
	}
	mp, ok := rawModels.(map[string]any)
	if !ok {
		return nil, nil, "", newErr("models must be an object", http.StatusBadRequest)
	}
	aliases, err := effectiveAliasesForPatch(cur, mp)
	if err != nil {
		return nil, nil, "", err
	}
	cleanPatch := make(map[string]any, len(mp))
	maps.Copy(cleanPatch, mp)

	var probeModels []string
	var probeDecision string
	chatSlots := []string{"default_chat", "fast", "frontier", "observer", "reflector"}
	for _, slot := range chatSlots {
		rawVal, exists := mp[slot]
		if !exists {
			continue
		}
		sv, ok := rawVal.(string)
		if !ok {
			return nil, nil, "", newErr(fmt.Sprintf("models.%s must be a string", slot), http.StatusBadRequest)
		}
		slug, rErr := resolveModelSlotInput(sv, aliases, localEnabled)
		if rErr != nil {
			return nil, nil, "", newErr(fmt.Sprintf("models.%s: %v", slot, rErr), http.StatusBadRequest)
		}
		cleanPatch[slot] = slug
		if !slices.Contains(probeModels, slug) {
			probeModels = append(probeModels, slug)
		}
	}
	if rawDec, exists := mp["decision"]; exists {
		sv, ok := rawDec.(string)
		if !ok {
			return nil, nil, "", newErr("models.decision must be a string", http.StatusBadRequest)
		}
		slug, rErr := resolveModelSlotInput(sv, aliases, localEnabled)
		if rErr != nil {
			return nil, nil, "", newErr(fmt.Sprintf("models.decision: %v", rErr), http.StatusBadRequest)
		}
		cleanPatch["decision"] = slug
		probeDecision = slug
	}
	if err := normalizeOptionalUIModelSlot(mp, aliases, localEnabled, cleanPatch, &probeModels); err != nil {
		return nil, nil, "", err
	}
	return cleanPatch, probeModels, probeDecision, nil
}

func mergeJSONMaps(dst, src map[string]any, deleteEmptyMaps bool) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		if srcMap, ok := v.(map[string]any); ok {
			dstMap, exists := dst[k].(map[string]any)
			if !exists || dstMap == nil {
				dstMap = map[string]any{}
			}
			isStringMap := k == "aliases" || k == "channels" || k == "discord_channel_op_refs" || k == "channel_policies" || k == "domains" || k == "risks"
			mergeJSONMaps(dstMap, srcMap, isStringMap)
			dst[k] = dstMap
			continue
		}
		if deleteEmptyMaps {
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				delete(dst, k)
				continue
			}
		}
		dst[k] = v
	}
}

func summarizePatchChanges(patch map[string]any, prefix string) []string {
	keys := make([]string, 0, len(patch))
	for k := range patch {
		if prefix == "" && k == "verify_models" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		full := k
		if prefix != "" {
			full = prefix + "." + k
		}
		v := patch[k]
		if sub, ok := v.(map[string]any); ok && len(sub) > 0 {
			out = append(out, summarizePatchChanges(sub, full)...)
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			out = append(out, full)
			continue
		}
		out = append(out, full+"="+truncateText(string(b), 80))
	}
	return out
}

func applyConfigJSONPatch(cur Config, cleanPatch map[string]any) (Config, error) {
	curBytes, err := json.Marshal(cur)
	if err != nil {
		return Config{}, err
	}
	var baseMap map[string]any
	if err := json.Unmarshal(curBytes, &baseMap); err != nil {
		return Config{}, err
	}
	mergeJSONMaps(baseMap, cleanPatch, false)
	mergedBytes, err := json.Marshal(baseMap)
	if err != nil {
		return Config{}, err
	}
	var next Config
	dec := json.NewDecoder(bytes.NewReader(mergedBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return Config{}, newErr("invalid config patch: "+err.Error(), http.StatusBadRequest)
	}
	// Always preserve protected/secret fields managed outside general config patch.
	next.APIKey = cur.APIKey
	next.APIKeyOPRef = cur.APIKeyOPRef
	next.AutoApprove = cur.AutoApprove
	next.BaseURL = cur.BaseURL
	next.VaultPath = cur.VaultPath
	next.HostAccess = cur.HostAccess
	next.HostAccess.Paths = slices.Clone(cur.HostAccess.Paths)
	next.HostAccess.AllowedReadCommands = slices.Clone(cur.HostAccess.AllowedReadCommands)
	next.MCPServers = cur.MCPServers
	next.Credentials = cur.Credentials
	next.Embeddings.APIKey = cur.Embeddings.APIKey
	next.Discord.AuthorizedUserID = cur.Discord.AuthorizedUserID
	next.Discord.AutoApprove = cur.Discord.AutoApprove
	next.Discord.BotTokenOPRef = cur.Discord.BotTokenOPRef
	next.Discord.GuildID = cur.Discord.GuildID
	next.Transcribe.Command = cur.Transcribe.Command
	next.Events.Inbox = copyEventsConfig(cur.Events).Inbox
	next.Events.TrustRules = slices.Clone(cur.Events.TrustRules)
	next.Sandbox.UntrustedAllowNetwork = cur.Sandbox.UntrustedAllowNetwork
	next.Sandbox.PythonBin = cur.Sandbox.PythonBin
	next.Sandbox.BunBin = cur.Sandbox.BunBin
	return NormalizeConfig(next), nil
}

func (e *Engine) validatePatchedConfig(next Config, rawPatch map[string]any) error {
	if _, hasBase := rawPatch["base_url"]; hasBase {
		if err := validateHTTPURLField(next.BaseURL, "base_url"); err != nil {
			return err
		}
	}
	if dc, hasDC := rawPatch["data_collection"].(string); hasDC {
		clean := strings.ToLower(strings.TrimSpace(dc))
		if clean != "deny" && clean != "allow" {
			return newErr(fmt.Sprintf("invalid data_collection %q (expected deny or allow)", dc), http.StatusBadRequest)
		}
	}
	if routingPatch, ok := rawPatch["routing"].(map[string]any); ok {
		if rawMode, hasMode := routingPatch["mode"].(string); hasMode {
			if _, err := resolveRoutingModeInput(rawMode); err != nil {
				return err
			}
		}
	}
	if err := ValidateCodeMode(next.Sandbox.CodeMode); err != nil {
		return err
	}
	if err := ValidateHostAccessConfig(next.HostAccess, e.stateRoot); err != nil {
		return err
	}
	if err := ValidateLocalLLMConfig(next.LocalLLM); err != nil {
		return err
	}
	if next.Embeddings.Enabled {
		if _, err := memory.NormalizeEmbedConfig(next.Embeddings, memory.EmbedConfig{}); err != nil {
			return newErr(err.Error(), http.StatusBadRequest)
		}
	}
	if err := ValidateDiscordConfig(next.Discord); err != nil {
		return err
	}
	for _, dir := range next.AutoWriteDirs {
		cleanDir := strings.Trim(strings.TrimSpace(filepath.ToSlash(dir)), "/")
		if strings.EqualFold(cleanDir, "_tools") {
			return newErr("_tools cannot be added to auto_write_dirs; manage custom tools via custom_tool_write", http.StatusBadRequest)
		}
	}
	if err := ValidateEventsConfig(next.Events); err != nil {
		return err
	}
	return ValidateHITLPolicyConfig(next.HITL)
}

func resolvePatchedChannelModel(cur Config, rawPatch, modelsPatch map[string]any, localEnabled bool) (*string, error) {
	rawCM, hasCM := rawPatch["channel_model"]
	if !hasCM {
		return nil, nil
	}
	var cmStr string
	if rawCM != nil {
		s, ok := rawCM.(string)
		if !ok {
			return nil, newErr("channel_model must be a string (or empty string to clear override)", http.StatusBadRequest)
		}
		cmStr = s
	}
	aliases := DefaultAliases()
	maps.Copy(aliases, cur.Models.Aliases)
	if modelsPatch != nil {
		if merged, aErr := effectiveAliasesForPatch(cur, modelsPatch); aErr == nil {
			aliases = merged
		}
	}
	resolvedCM, cmErr := resolveChannelModelInput(cmStr, aliases, localEnabled)
	if cmErr != nil {
		return nil, newErr("channel_model: "+cmErr.Error(), http.StatusBadRequest)
	}
	return &resolvedCM, nil
}

func (e *Engine) prepareConfigPatch(cur Config, rawPatch map[string]any) (preparedConfigPatch, error) {
	if len(rawPatch) == 0 {
		return preparedConfigPatch{}, newErr("at least one configuration field is required", http.StatusBadRequest)
	}
	if err := validateTopLevelPatchKeys(rawPatch); err != nil {
		return preparedConfigPatch{}, err
	}
	if err := validateNestedForbiddenKeys(rawPatch); err != nil {
		return preparedConfigPatch{}, err
	}
	localEnabled := effectiveLocalEnabled(cur, rawPatch)
	configPatch := make(map[string]any, len(rawPatch))
	for k, v := range rawPatch {
		if k == "verify_models" || k == "channel_model" {
			continue
		}
		configPatch[k] = v
	}

	modelsPatch, probeModels, probeDecision, err := normalizeModelsPatch(cur, configPatch, localEnabled)
	if err != nil {
		return preparedConfigPatch{}, err
	}
	if modelsPatch != nil {
		configPatch["models"] = modelsPatch
	}

	chModelPtr, err := resolvePatchedChannelModel(cur, rawPatch, modelsPatch, localEnabled)
	if err != nil {
		return preparedConfigPatch{}, err
	}
	if chModelPtr != nil && *chModelPtr != "" && !strings.EqualFold(*chModelPtr, "auto") && !slices.Contains(probeModels, *chModelPtr) {
		probeModels = append(probeModels, *chModelPtr)
	}

	if len(configPatch) == 0 && chModelPtr == nil {
		return preparedConfigPatch{}, newErr("at least one configuration field is required", http.StatusBadRequest)
	}

	next := cur
	if len(configPatch) > 0 {
		next, err = applyConfigJSONPatch(cur, configPatch)
		if err != nil {
			return preparedConfigPatch{}, err
		}
		if err := e.validatePatchedConfig(next, configPatch); err != nil {
			return preparedConfigPatch{}, err
		}
	}

	summaryInput := make(map[string]any, len(configPatch)+1)
	maps.Copy(summaryInput, configPatch)
	if chModelPtr != nil {
		summaryInput["channel_model"] = *chModelPtr
	}
	return preparedConfigPatch{
		next:           next,
		changes:        summarizePatchChanges(summaryInput, ""),
		probeModels:    probeModels,
		probeDecision:  probeDecision,
		discordChanged: configPatch["discord"] != nil,
		vaultChanged:   configPatch["vault_path"] != nil,
		channelModel:   chModelPtr,
	}, nil
}

func (e *Engine) probeCandidateModels(ctx context.Context, cfgForProbe Config, probeModels []string, probeDecision string) error {
	if e.llm == nil || (len(probeModels) == 0 && probeDecision == "") {
		return nil
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		return newErr("failed to resolve runtime credentials for model verification: "+err.Error(), http.StatusBadGateway)
	}
	// Apply candidate transport/local_llm/ZDR flags to the probe config so newly updated settings are honored.
	rtCfg.BaseURL = cfgForProbe.BaseURL
	rtCfg.ZDR = cfgForProbe.ZDR
	rtCfg.DataCollection = cfgForProbe.DataCollection
	rtCfg.LocalLLM = cfgForProbe.LocalLLM
	for _, slug := range probeModels {
		isLocal := len(slug) >= 6 && strings.EqualFold(slug[:6], "local/")
		if !isLocal && strings.TrimSpace(rtCfg.APIKey) == "" {
			continue
		}
		pCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		pCtx = telemetry.WithInferenceMeta(pCtx, telemetry.InferenceMeta{
			Lane:   "probe",
			Module: "probes",
			Stream: "probes.config_verify",
		})
		_, pErr := e.llm.CompleteText(pCtx, rtCfg, slug, "Reply with OK.", "ping", 256)
		cancel()
		if pErr != nil {
			return newErr(fmt.Sprintf("model verification failed for %q: %v (pass verify_models=false to save without probing)", slug, pErr), http.StatusBadRequest)
		}
	}
	if probeDecision != "" && strings.TrimSpace(rtCfg.APIKey) != "" {
		probeCfg := rtCfg
		probeCfg.Models.Decision = probeDecision
		pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		pCtx = telemetry.WithInferenceMeta(pCtx, telemetry.InferenceMeta{
			Lane:   "probe",
			Module: "probes",
			Stream: "probes.config_verify",
		})
		_, pErr := e.llm.Decide(pCtx, probeCfg, "ping", []DecisionQuestion{{
			ID:           "tier",
			Type:         "choice",
			Instructions: "Choose the model tier needed for this request.",
			Criteria: map[string]string{
				"fast":     "Simple ping or greeting",
				"balanced": "Standard assistant turn",
			},
		}})
		cancel()
		if pErr != nil {
			return newErr(fmt.Sprintf("decision model verification failed for %q: %v (pass verify_models=false to save without probing)", probeDecision, pErr), http.StatusBadRequest)
		}
	}
	return nil
}

// PatchConfig validates, optionally probes changed models, and atomically applies a partial assistant config patch.
// It avoids reloading MCP servers or bouncing the Discord Gateway unless discord settings changed.
func (e *Engine) PatchConfig(ctx context.Context, rawPatch map[string]any, verifyModels bool) (ConfigView, []string, error) {
	prep, err := e.prepareConfigPatch(e.Config(), rawPatch)
	if err != nil {
		return ConfigView{}, nil, err
	}
	if verifyModels {
		if err := e.probeCandidateModels(ctx, prep.next, prep.probeModels, prep.probeDecision); err != nil {
			return ConfigView{}, nil, err
		}
	}

	e.configWriteMu.Lock()
	defer e.configWriteMu.Unlock()

	prep, err = e.prepareConfigPatch(e.Config(), rawPatch)
	if err != nil {
		return ConfigView{}, nil, err
	}
	vaultRoot := ResolveVaultRoot(prep.next.VaultPath, e.vaultDir)
	if prep.vaultChanged {
		if _, err := OpenVault(vaultRoot); err != nil {
			return ConfigView{}, nil, err
		}
	}
	if err := SaveConfig(e.configPath, prep.next); err != nil {
		return ConfigView{}, nil, err
	}
	e.cfgMu.Lock()
	e.cfg = prep.next
	if rawPatch["api_key_op_ref"] != nil {
		e.cachedKey = ""
		e.cachedRef = ""
	}
	e.cfgMu.Unlock()

	if prep.discordChanged {
		e.notifyDiscordReload()
	}
	if _, hasEvents := rawPatch["events"]; hasEvents {
		e.notifyInboxReload()
	}
	e.notify()
	view := prep.next.View(vaultRoot)
	e.publishEvent(StreamEvent{
		Type: "config_updated",
		Data: map[string]any{
			"auto_approve":         view.AutoApprove,
			"discord_auto_approve": view.Discord.AutoApprove,
			"default_model":        view.Models.DefaultChat,
			"models":               view.Models,
			"routing_mode":         view.Routing.Mode,
		},
	})
	return view, prep.changes, nil
}

// UpdateModels validates, optionally probes, and atomically persists assistant model/routing updates
// without reloading MCP servers or bouncing the Discord Gateway socket.
func (e *Engine) UpdateModels(ctx context.Context, upd ModelUpdate, verify bool) (ConfigView, error) {
	patch := map[string]any{}
	models := map[string]any{}
	if upd.DefaultChat != nil {
		models["default_chat"] = *upd.DefaultChat
	}
	if upd.Fast != nil {
		models["fast"] = *upd.Fast
	}
	if upd.Frontier != nil {
		models["frontier"] = *upd.Frontier
	}
	if upd.Observer != nil {
		models["observer"] = *upd.Observer
	}
	if upd.Reflector != nil {
		models["reflector"] = *upd.Reflector
	}
	if upd.UI != nil {
		models["ui"] = *upd.UI
	}
	if upd.Decision != nil {
		models["decision"] = *upd.Decision
	}
	if len(models) > 0 {
		patch["models"] = models
	}
	if upd.RoutingMode != nil {
		patch["routing"] = map[string]any{"mode": *upd.RoutingMode}
	}
	if len(patch) == 0 {
		return ConfigView{}, newErr("at least one model slot or routing_mode is required", http.StatusBadRequest)
	}
	view, _, err := e.PatchConfig(ctx, patch, verify)
	return view, err
}

func configToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec(
			"assistant_config_get",
			"Inspect the assistant's current live configuration and settings from assistant.json (secret-free: models, aliases, recommended model defaults, routing, observer/reflector intervals, topics, events/quiet hours, ingress_rules, triage, local_llm, embeddings, transcribe, sandbox, host_access, vaults, notifications, discord, auto_approve, zdr, and current channel model override), plus current _agent/memory/STREAM_PREFS.md preferences.",
			schemaObj(map[string]any{}),
		),
		makeToolSpec(
			"assistant_config_update",
			"Modify the assistant's own persistent configuration and settings in assistant.json (always use this instead of host_* or fleet_spawn_agent; direct user chat only; approval-gated unless auto-approve is on). Pass only the top-level sections/fields to change (partial deep merge — omitted fields are preserved). Model slots accept configured aliases (e.g. haiku, sonnet, mini, inkling, sol, opus, gemini, neon, ember, local) or full provider/model slugs, and newly selected models are verified live before saving unless verify_models=false. Plaintext secrets, credentials policies, and discord.authorized_user_id cannot be changed here; use mcp_configure/mcp_remove for MCP servers.",
			schemaObj(map[string]any{
				"models": map[string]any{
					"type":        "object",
					"description": "Model slots (default_chat, fast, frontier, observer, reflector, decision) and/or aliases map (set alias to null or \"\" to remove)",
					"properties": map[string]any{
						"default_chat": strProp("Default balanced chat model (alias or provider/model slug)"),
						"fast":         strProp("Fast utility model (alias or provider/model slug)"),
						"frontier":     strProp("Frontier escalation model (alias or provider/model slug)"),
						"observer":     strProp("Observational Memory observer model (alias or provider/model slug)"),
						"reflector":    strProp("Observational Memory reflector model (alias or provider/model slug)"),
						"ui":           strProp("Optional UI subagent model for render_ui (alias, provider/model, or local/<model>; empty = Fast model)"),
						"decision":     strProp("OpenRouter Decisions API routing model slug"),
						"aliases":      map[string]any{"type": "object", "description": "Slash alias -> model slug overrides"},
					},
				},
				"routing": map[string]any{
					"type":        "object",
					"description": "Auto frontier routing settings (mode: hybrid|gate|auto|off, borderline_prob, gate_prob, grant_max_turns, grant_max_cost_usd, grant_idle_minutes, daily_soft_cap_usd, decision_timeout_ms)",
				},
				"enabled":                   boolProp("Enable/disable always-on scheduler"),
				"zdr":                       boolProp("Enforce OpenRouter Zero Data Retention"),
				"data_collection":           strProp("OpenRouter data collection policy: deny or allow"),
				"observer_threshold_tokens": intProp("Unobserved token threshold before running Observer"),
				"observer_idle_minutes":     intProp("Idle minutes before flushing Observer (0 disables)"),
				"reflector_threshold_bytes": intProp("Observations size threshold before running Reflector"),
				"git_auto_commit":           boolProp("Auto-commit assistant vault changes"),
				"auto_write_dirs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Primary vault auto-writable directories"},
				"topics":                    map[string]any{"type": "object", "description": "Topic routing/auto-archive settings (auto_archive_minutes, auto_archive_prob, smart_continue_prob)"},
				"events":                    map[string]any{"type": "object", "description": "Event router, quiet hours, triage sweep, ingress rules, proactive briefings/notes, and SQS/pull inbox settings (enabled, quiet_hours_start, quiet_hours_end, timezone, waiting_dwell_minutes, escalation_cooldown_minutes, channel_routes, ingress_rules, triage, proactive). trust_rules and inbox require Settings/CLI."},
				"local_llm":                 map[string]any{"type": "object", "description": "Local Ollama/MLX LLM settings (enabled, base_url, model, keep_alive, num_ctx)"},
				"embeddings":                map[string]any{"type": "object", "description": "Semantic vault embeddings settings (enabled, provider, base_url, model, keep_alive)"},
				"transcribe":                map[string]any{"type": "object", "description": "Local whisper audio transcription settings (enabled, command, model_path, language, auto_transcribe)"},
				"sandbox":                   map[string]any{"type": "object", "description": "Code workspace settings (enabled, code_mode: code_only|hybrid|off, code_approval_timeout_sec: 15-600, max_timeout_sec: 15-1800, retention_days: 0-365 (default 7, 0 disables auto cleanup), max_file_mb)"},
				"notifications":             map[string]any{"type": "object", "description": "Outbound notification settings (enabled, fleet_base_url, discord_webhook_op_ref, discord_channel_op_refs, notify_approvals, min_priority)"},
				"discord":                   map[string]any{"type": "object", "description": "Discord bot settings (enabled, category_name, auto_sync_channels, channels, allow_approvals, auto_approve, mirror_web_turns, silent_web_mirrors, async_ping_min_seconds, fleet_base_url)"},
				"channel_model":             strProp("Optional per-channel model override for the current channel (alias, provider/model, \"auto\", or \"\" to clear override and use global default_chat)"),
				"verify_models":             boolProp("Probe newly selected models before saving (default true)"),
			}),
		),
		makeToolSpec(
			"assistant_config_alerts",
			"Inspect or update smart alerting, per-channel Discord ping/notification policies, quiet hours, EDF triage settings (max_pending_digests, triage_notes), incremental ingress rules (add/update/remove), and _agent/memory/STREAM_PREFS.md directly from user chat (applies immediately in trusted direct user chat).",
			schemaObj(map[string]any{
				"action":                      strProp("get, set_channel, remove_channel, set_global, set_quiet_hours, add_ingress_rule, update_ingress_rule, remove_ingress_rule, or set_stream_prefs (default get)"),
				"channel_id":                  strProp("Target Fleet channel ID (e.g. general, work) or \"default\" for default_policy"),
				"discord_ping":                strProp("Discord notification mode (controlled via flags: 4096): opt_in (default, sacred) | smart | always | action_only | urgent_only | never"),
				"channel_notify":              strProp("Per-channel Discord notification override: smart | silent | loud | off"),
				"allow_quiet_hours_bypass":    boolProp("Allow urgent alerts in this channel to bypass quiet hours"),
				"mention_on_urgent":           boolProp("Tag the user (<@user_id>) when an urgent alert fires in this channel"),
				"notes":                       strProp("Natural-language hint for System-1 Smart Ping Gate (e.g. \"Only ping if CI fails on main or needs my approval\")"),
				"smart_ping_gate":             boolProp("Enable/disable System-1 LLM gating on smart discord_ping decisions"),
				"read_receipt_grace_seconds":  intProp("Seconds to wait for a Web Console read receipt before pushing Discord/webhook alerts when actively viewing (0-30, default 3)"),
				"quiet_hours_start":           strProp("Quiet hours start HH:MM (24h)"),
				"quiet_hours_end":             strProp("Quiet hours end HH:MM (24h)"),
				"timezone":                    strProp("IANA timezone, Local, or UTC"),
				"waiting_dwell_minutes":       intProp("Minutes before stuck waiting_* sessions alert"),
				"escalation_cooldown_minutes": intProp("Cooldown minutes between repeat escalations"),
				"triage_notes":                strProp("Natural-language guidance injected into built-in Jev event-to-topic triage"),
				"digest_ping":                 boolProp("Always ping on scheduled digest notifications"),
				"async_ping_min_seconds":      intProp("Minimum turn seconds before web/chat async completion pings Discord"),
				"silent_web_mirrors":          boolProp("Suppress notifications on web/chat Discord mirrors"),
				"agent_notify_states":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Actionable agent.transition target states for default routing (working, idle, waiting_permission, waiting_question, waiting_process, closed; default [idle, waiting_permission, waiting_question])"},
				"max_pending_digests":         intProp("Flush triage immediately when this many unreviewed open digests accumulate (1-100, default 10)"),
				"rule_id":                     strProp("Ingress rule ID (for add_ingress_rule, update_ingress_rule, remove_ingress_rule)"),
				"rule_name":                   strProp("Human-friendly label for an ingress rule"),
				"match_query":                 strProp("Deterministic filter expression or field:value terms for an ingress rule (e.g. 'type:github.push' or 'source == \"github\" && severity == \"warn\"')"),
				"sink":                        strProp("Ingress rule sink: noise | digest | escalate"),
				"priority":                    strProp("Ingress rule priority: normal | urgent | immediate | fast | bursty | low"),
				"rule_enabled":                boolProp("Enable/disable ingress rule (for add_ingress_rule / update_ingress_rule)"),
				"expires_at":                  strProp("Optional RFC3339 expiry timestamp for temporary noise/mute ingress rule"),
				"hours":                       intProp("Optional convenience duration in hours to compute expires_at on add_ingress_rule / update_ingress_rule"),
				"reason":                      strProp("Reason note for an ingress rule"),
				"stream_prefs":                strProp("Full replacement text for _agent/memory/STREAM_PREFS.md"),
				"stream_prefs_append":         strProp("Single preference bullet/rule to append to _agent/memory/STREAM_PREFS.md (e.g. 'Prefer digest briefings once daily unless urgent')"),
				"channel_routes":              map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Ordered channel routing rules: [{event_prefix, source, subject, repo, channel_id}]"},
				"ingress_rules":               map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Full replacement ordered deterministic ingress rules: [{id, name, enabled, match_query, sink (noise|digest|escalate), channel_id, priority, expires_at, reason}]"},
				"triage":                      map[string]any{"type": "object", "description": "EDF Triage config (enabled, max_pending_digests, fast_debounce_seconds, fast_max_wait_seconds, bursty_debounce_seconds, bursty_max_wait_seconds, low_debounce_seconds, low_max_wait_seconds, briefing_merge_minutes, respect_quiet_hours, model, digest_model, briefing_model)"},
			}),
		),
		hitlPolicyToolSpec(),
	}
}

func (e *Engine) dispatchConfigTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "assistant_config_get":
		return e.execAssistantConfigGetTool(tctx), nil
	case "assistant_config_update":
		return e.execAssistantConfigUpdateTool(ctx, args, rawArgs, tctx)
	case "assistant_config_alerts":
		return e.execAssistantConfigAlertsTool(ctx, args, tctx)
	case "assistant_hitl_policy":
		return e.execAssistantHITLPolicyTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown assistant config tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execAssistantConfigGetTool(tctx *toolExecContext) map[string]any {
	view := e.ConfigView()
	defModels := DefaultConfig().Models
	var chModel string
	if tctx != nil && tctx.ChannelID != "" && e.store != nil {
		if ch, err := e.store.GetChannel(tctx.ChannelID); err == nil && ch != nil {
			chModel = strings.TrimSpace(ch.Model)
		}
	}
	out := map[string]any{
		"config":       view,
		"stream_prefs": e.loadLearnedStreamPrefs(),
		"recommended_model_defaults": map[string]string{
			"default_chat": defModels.DefaultChat,
			"fast":         defModels.Fast,
			"frontier":     defModels.Frontier,
			"decision":     defModels.Decision,
			"observer":     defModels.Observer,
			"reflector":    defModels.Reflector,
		},
	}
	if tctx != nil && tctx.ChannelID != "" {
		out["channel_id"] = tctx.ChannelID
		out["channel_model"] = chModel
	}
	return out
}

func hasGlobalConfigPatch(args map[string]any) bool {
	for k := range args {
		if k != "verify_models" && k != "channel_model" {
			return true
		}
	}
	return false
}

func (e *Engine) execAssistantConfigUpdateTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("assistant_config_update is only allowed during direct user chat", http.StatusForbidden)
	}
	// Match case-insensitively: json.Decoder folds key case, so "HITL" would still reach Config.HITL.
	for k := range args {
		if strings.EqualFold(strings.TrimSpace(k), "hitl") {
			return nil, newErr("hitl cannot be modified via assistant_config_update; use assistant_hitl_policy or Assistant Settings", http.StatusForbidden)
		}
	}
	prep, err := e.prepareConfigPatch(e.Config(), args)
	if err != nil {
		return nil, err
	}
	verifyModels := true
	if v, ok := args["verify_models"].(bool); ok {
		verifyModels = v
	}
	if err := e.checkToolHITL(tctx, "assistant_config", "assistant_config_update", "Update assistant config ("+strings.Join(prep.changes, ", ")+")", cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}

	var view ConfigView
	if hasGlobalConfigPatch(args) {
		if view, prep.changes, err = e.PatchConfig(ctx, args, verifyModels); err != nil {
			return nil, err
		}
	} else {
		if verifyModels {
			if err := e.probeCandidateModels(ctx, prep.next, prep.probeModels, prep.probeDecision); err != nil {
				return nil, err
			}
		}
		view = e.ConfigView()
	}

	if prep.channelModel != nil {
		if err := e.applyChannelModelUpdate(ctx, tctx.ChannelID, prep.channelModel); err != nil {
			return nil, err
		}
	}

	tctx.Config = e.Config()
	res := map[string]any{
		"status":          "saved",
		"changes":         prep.changes,
		"verified_models": verifyModels && (len(prep.probeModels) > 0 || prep.probeDecision != ""),
		"config":          view,
	}
	if prep.channelModel != nil {
		res["channel_id"] = tctx.ChannelID
		res["channel_model"] = *prep.channelModel
	} else if tctx.ChannelID != "" && e.store != nil {
		if ch, cErr := e.store.GetChannel(tctx.ChannelID); cErr == nil && ch != nil && strings.TrimSpace(ch.Model) != "" {
			res["channel_model_override"] = ch.Model
		}
	}
	return res, nil
}
