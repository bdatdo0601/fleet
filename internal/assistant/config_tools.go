package assistant

import (
	"bytes"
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
	Extraction  *string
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
	next            Config
	changes         []string
	probeModels     []string
	probeDecision   string
	probeExtraction string
	discordChanged  bool
	vaultChanged    bool
	channelModel    *string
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

func normalizeModelsPatch(cur Config, patch map[string]any, localEnabled bool) (map[string]any, []string, string, string, error) {
	rawModels, has := patch["models"]
	if !has {
		return nil, nil, "", "", nil
	}
	mp, ok := rawModels.(map[string]any)
	if !ok {
		return nil, nil, "", "", newErr("models must be an object", http.StatusBadRequest)
	}
	aliases, err := effectiveAliasesForPatch(cur, mp)
	if err != nil {
		return nil, nil, "", "", err
	}
	cleanPatch := make(map[string]any, len(mp))
	maps.Copy(cleanPatch, mp)

	var probeModels []string
	var probeDecision string
	var probeExtraction string
	chatSlots := []string{"default_chat", "fast", "frontier", "observer", "reflector"}
	for _, slot := range chatSlots {
		rawVal, exists := mp[slot]
		if !exists {
			continue
		}
		sv, ok := rawVal.(string)
		if !ok {
			return nil, nil, "", "", newErr(fmt.Sprintf("models.%s must be a string", slot), http.StatusBadRequest)
		}
		slug, rErr := resolveModelSlotInput(sv, aliases, localEnabled)
		if rErr != nil {
			return nil, nil, "", "", newErr(fmt.Sprintf("models.%s: %v", slot, rErr), http.StatusBadRequest)
		}
		cleanPatch[slot] = slug
		if !slices.Contains(probeModels, slug) {
			probeModels = append(probeModels, slug)
		}
	}
	if rawDec, exists := mp["decision"]; exists {
		sv, ok := rawDec.(string)
		if !ok {
			return nil, nil, "", "", newErr("models.decision must be a string", http.StatusBadRequest)
		}
		slug, rErr := resolveModelSlotInput(sv, aliases, localEnabled)
		if rErr != nil {
			return nil, nil, "", "", newErr(fmt.Sprintf("models.decision: %v", rErr), http.StatusBadRequest)
		}
		cleanPatch["decision"] = slug
		probeDecision = slug
	}
	var eErr error
	probeExtraction, eErr = normalizeOptionalExtractionModelSlot(mp, aliases, localEnabled, cleanPatch)
	if eErr != nil {
		return nil, nil, "", "", eErr
	}
	if err := normalizeOptionalUIModelSlot(mp, aliases, localEnabled, cleanPatch, &probeModels); err != nil {
		return nil, nil, "", "", err
	}
	return cleanPatch, probeModels, probeDecision, probeExtraction, nil
}

func normalizeOptionalExtractionModelSlot(mp map[string]any, aliases map[string]string, localEnabled bool, cleanPatch map[string]any) (string, error) {
	rawExt, exists := mp["extraction"]
	if !exists {
		return "", nil
	}
	if rawExt == nil {
		cleanPatch["extraction"] = "off"
		return "", nil
	}
	sv, ok := rawExt.(string)
	if !ok {
		return "", newErr("models.extraction must be a string", http.StatusBadRequest)
	}
	clean := strings.TrimSpace(sv)
	if clean == "" || strings.EqualFold(clean, "off") {
		cleanPatch["extraction"] = "off"
		return "", nil
	}
	slug, rErr := resolveModelSlotInput(clean, aliases, localEnabled)
	if rErr != nil {
		return "", newErr(fmt.Sprintf("models.extraction: %v", rErr), http.StatusBadRequest)
	}
	cleanPatch["extraction"] = slug
	return slug, nil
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

	modelsPatch, probeModels, probeDecision, probeExtraction, err := normalizeModelsPatch(cur, configPatch, localEnabled)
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
		next:            next,
		changes:         summarizePatchChanges(summaryInput, ""),
		probeModels:     probeModels,
		probeDecision:   probeDecision,
		probeExtraction: probeExtraction,
		discordChanged:  configPatch["discord"] != nil,
		vaultChanged:    configPatch["vault_path"] != nil,
		channelModel:    chModelPtr,
	}, nil
}

func (e *Engine) probeCandidateModels(ctx context.Context, cfgForProbe Config, probeModels []string, probeDecision, probeExtraction string) error {
	if e.llm == nil || (len(probeModels) == 0 && probeDecision == "" && probeExtraction == "") {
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
	if probeExtraction != "" && strings.TrimSpace(rtCfg.APIKey) != "" {
		probeCfg := rtCfg
		probeCfg.Models.Extraction = probeExtraction
		pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		pCtx = telemetry.WithInferenceMeta(pCtx, telemetry.InferenceMeta{
			Lane:   "probe",
			Module: "probes",
			Stream: "probes.config_verify",
		})
		_, pErr := e.llm.ExtractFields(pCtx, probeCfg, "ping item", map[string]ExtractionFieldSpec{
			"item": {Type: "text", Instructions: "Ping value"},
		})
		cancel()
		if pErr != nil {
			return newErr(fmt.Sprintf("extraction model verification failed for %q: %v (pass verify_models=false to save without probing)", probeExtraction, pErr), http.StatusBadRequest)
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
		if err := e.probeCandidateModels(ctx, prep.next, prep.probeModels, prep.probeDecision, prep.probeExtraction); err != nil {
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
	if upd.Extraction != nil {
		models["extraction"] = *upd.Extraction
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
