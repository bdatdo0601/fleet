package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
)

type codeCatalogEntry struct {
	Name        string
	Namespace   string
	Method      string
	CallPath    string
	Description string
	Parameters  map[string]any
	DirectOnly  bool
}

type inactiveMCPServerHint struct {
	Name        string   `json:"name"`
	Transport   string   `json:"transport,omitempty"`
	Skills      []string `json:"skills,omitempty"`
	Description string   `json:"description,omitempty"`
	ActivateBy  string   `json:"activate_by"`
}

func sanitizeCodeIdent(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "tool"
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
		if isAlphaNum {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "tool"
	}
	if out[0] >= '0' && out[0] <= '9' {
		return "_" + out
	}
	return out
}

func splitToolNamespace(name string) (ns, method, callPath string) {
	if def, ok := builtInToolIndex[name]; ok && def.CodeNamespace != "" {
		ns = def.CodeNamespace
		method = cmp.Or(def.CodeMethod, defaultCodeMethod(ns, name))
		return ns, method, ns + "." + method
	}
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if srv, tool, hasTool := strings.Cut(rest, "__"); hasTool {
			sID := sanitizeCodeIdent(srv)
			tID := sanitizeCodeIdent(tool)
			ns = "mcp." + sID
			return ns, tID, ns + "." + tID
		}
	}
	if rest, ok := strings.CutPrefix(name, "custom__"); ok && rest != "" {
		tID := sanitizeCodeIdent(rest)
		return "custom", tID, "custom." + tID
	}
	for _, p := range toolNamespacePrefixes {
		if rest, ok := strings.CutPrefix(name, p.prefix); ok && rest != "" {
			return p.ns, rest, p.ns + "." + rest
		}
	}
	return "util", name, "util." + name
}

func isExcludedFromCodeCatalog(name string) bool {
	return builtInToolIndex[name].CodeExcluded
}

func isDirectOnlyCodeTool(name string) bool {
	return builtInToolIndex[name].DirectOnly
}

func (e *Engine) buildCodeCatalogForTurn(ctx context.Context, channelID, topicID, sandboxMode string, disableHostTools bool) []codeCatalogEntry {
	specs := e.buildDirectToolSpecsForTurn(ctx, channelID, topicID, sandboxMode, disableHostTools)
	entries := make([]codeCatalogEntry, 0, len(specs))
	for _, sp := range specs {
		name := sp.Function.Name
		if name == "" || isExcludedFromCodeCatalog(name) {
			continue
		}
		ns, method, callPath := splitToolNamespace(name)
		entries = append(entries, codeCatalogEntry{
			Name:        name,
			Namespace:   ns,
			Method:      method,
			CallPath:    callPath,
			Description: sp.Function.Description,
			Parameters:  sp.Function.Parameters,
			DirectOnly:  isDirectOnlyCodeTool(name),
		})
	}
	return entries
}

var flatNamespacePrefixes = []string{
	"mcp_admin", "custom_admin", "action_admin", "fleet", "vault",
	"host", "sandbox", "skill", "config", "creds", "timer", "ui", "util",
}

func resolvePrefixedCatalogEntry(entries []codeCatalogEntry, low string) (codeCatalogEntry, bool) {
	ns, method, hasDot := strings.Cut(low, ".")
	if !hasDot || ns == "" || method == "" {
		return codeCatalogEntry{}, false
	}
	for _, ent := range entries {
		if strings.EqualFold(ent.Namespace, ns) && strings.EqualFold(ent.Name, method) {
			return ent, true
		}
	}
	if ns == "fleet" && strings.HasPrefix(method, "topic_") {
		for _, ent := range entries {
			if ent.Namespace == "util" && strings.EqualFold(ent.Method, method) {
				return ent, true
			}
		}
	}
	return codeCatalogEntry{}, false
}

func resolveFlatAliasCatalogEntry(entries []codeCatalogEntry, low string) (codeCatalogEntry, bool) {
	for _, nsPrefix := range flatNamespacePrefixes {
		rest, ok := strings.CutPrefix(low, nsPrefix+"_")
		if !ok || rest == "" {
			continue
		}
		dotted := nsPrefix + "." + rest
		for _, ent := range entries {
			if strings.EqualFold(ent.CallPath, dotted) || (strings.EqualFold(ent.Namespace, nsPrefix) && strings.EqualFold(ent.Name, rest)) {
				return ent, true
			}
		}
	}
	return codeCatalogEntry{}, false
}

func resolveCatalogEntry(entries []codeCatalogEntry, ref string) (codeCatalogEntry, bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(ref), "tools.")
	if clean == "" {
		return codeCatalogEntry{}, false
	}
	for _, ent := range entries {
		if ent.Name == clean || ent.CallPath == clean {
			return ent, true
		}
	}
	low := strings.ToLower(clean)
	for _, ent := range entries {
		if strings.ToLower(ent.Name) == low || strings.ToLower(ent.CallPath) == low {
			return ent, true
		}
	}
	if ent, ok := resolvePrefixedCatalogEntry(entries, low); ok {
		return ent, true
	}
	return resolveFlatAliasCatalogEntry(entries, low)
}

var preferredPositionalParamOrder = []string{
	"query",
	"name",
	"path",
	"topic_id",
	"agent_id",
	"id",
	"dir",
	"output_id",
}

func resolvePositionalToolArgs(ent codeCatalogEntry, argsMap map[string]any, posArgs []any) error {
	if len(posArgs) == 0 {
		return nil
	}
	propNames := schemaPropNames(ent.Parameters)
	if len(posArgs) > 1 {
		return fmt.Errorf("%s expects keyword arguments (%s), got %d positional arguments", ent.CallPath, strings.Join(propNames, ", "), len(posArgs))
	}
	reqSet := schemaRequiredSet(ent.Parameters)
	var missingReq []string
	for k := range reqSet {
		if _, exists := argsMap[k]; !exists {
			missingReq = append(missingReq, k)
		}
	}
	sort.Strings(missingReq)
	if len(missingReq) == 1 {
		argsMap[missingReq[0]] = posArgs[0]
		return nil
	}
	if len(missingReq) == 0 {
		if len(propNames) == 1 {
			if _, exists := argsMap[propNames[0]]; !exists {
				argsMap[propNames[0]] = posArgs[0]
				return nil
			}
		}
		for _, cand := range preferredPositionalParamOrder {
			if slices.Contains(propNames, cand) {
				if _, exists := argsMap[cand]; !exists {
					argsMap[cand] = posArgs[0]
					return nil
				}
			}
		}
	}
	if len(propNames) == 0 {
		return fmt.Errorf("%s takes no positional arguments", ent.CallPath)
	}
	return fmt.Errorf("%s expects keyword arguments (available: %s)", ent.CallPath, strings.Join(propNames, ", "))
}

func collectInactiveMCPHints(cfg Config, activeServers map[string]bool, skills []Skill, queryTokens []string) []inactiveMCPServerHint {
	bindings := make(map[string][]string)
	descByServer := make(map[string][]string)
	for _, sk := range skills {
		for _, srvName := range sk.MCPServers {
			bindings[srvName] = appendUniqueString(bindings[srvName], sk.Name)
			if desc := strings.TrimSpace(sk.Description); desc != "" {
				descByServer[srvName] = appendUniqueString(descByServer[srvName], desc)
			}
		}
	}
	var out []inactiveMCPServerHint
	for _, raw := range cfg.MCPServers {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name == "" || !srv.Enabled || srv.LoadMode != MCPLoadModeOnDemand {
			continue
		}
		if activeServers[srv.Name] {
			continue
		}
		bound := bindings[srv.Name]
		descs := descByServer[srv.Name]
		if len(queryTokens) > 0 {
			hay := strings.ToLower(srv.Name + " " + srv.Transport + " " + strings.Join(bound, " ") + " " + strings.Join(descs, " ") + " mcp")
			matched := false
			for _, tok := range queryTokens {
				if strings.Contains(hay, tok) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, inactiveMCPServerHint{
			Name:        srv.Name,
			Transport:   srv.Transport,
			Skills:      bound,
			Description: truncateText(strings.Join(descs, "; "), 160),
			ActivateBy:  fmt.Sprintf("mcp_admin.activate(name=%q)", srv.Name),
		})
	}
	return out
}

func scoreCatalogEntry(ent codeCatalogEntry, tokens []string) int {
	if len(tokens) == 0 {
		return 1
	}
	nameLow := strings.ToLower(ent.Name + " " + ent.CallPath)
	nsLow := strings.ToLower(ent.Namespace)
	descLow := strings.ToLower(ent.Description)
	paramLow := strings.ToLower(strings.Join(schemaPropNames(ent.Parameters), " "))
	score := 0
	for _, tok := range tokens {
		switch {
		case strings.Contains(nameLow, tok):
			score += 5
		case strings.Contains(nsLow, tok):
			score += 3
		case strings.Contains(paramLow, tok):
			score += 2
		case strings.Contains(descLow, tok):
			score += 1
		}
	}
	return score
}

func schemaPropNames(params map[string]any) []string {
	props, _ := params["properties"].(map[string]any)
	if len(props) == 0 {
		return nil
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func schemaRequiredSet(params map[string]any) map[string]bool {
	reqSet := make(map[string]bool)
	switch raw := params["required"].(type) {
	case []string:
		for _, r := range raw {
			reqSet[r] = true
		}
	case []any:
		for _, r := range raw {
			if s, ok := r.(string); ok {
				reqSet[s] = true
			}
		}
	}
	return reqSet
}

func normalizeCodeLang(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ts", "typescript", "js", "javascript":
		return "ts"
	default:
		return "python"
	}
}

func formatCompactSignature(ent codeCatalogEntry, lang string) string {
	props, _ := ent.Parameters["properties"].(map[string]any)
	names := schemaPropNames(ent.Parameters)
	reqSet := schemaRequiredSet(ent.Parameters)
	if normalizeCodeLang(lang) == "ts" {
		if len(names) == 0 {
			return fmt.Sprintf("await %s(): Promise<any>", ent.CallPath)
		}
		fields := make([]string, 0, len(names))
		for _, k := range names {
			pm, _ := props[k].(map[string]any)
			opt := "?"
			if reqSet[k] {
				opt = ""
			}
			fields = append(fields, fmt.Sprintf("%s%s: %s", k, opt, jsonSchemaToTSType(pm)))
		}
		return fmt.Sprintf("await %s({ %s }): Promise<any>", ent.CallPath, strings.Join(fields, ", "))
	}
	if len(names) == 0 {
		return fmt.Sprintf("%s()", ent.CallPath)
	}
	args := make([]string, 0, len(names))
	for _, k := range names {
		pm, _ := props[k].(map[string]any)
		pyType := jsonSchemaToPythonType(pm)
		if reqSet[k] {
			args = append(args, fmt.Sprintf("%s: %s", k, pyType))
		} else {
			args = append(args, fmt.Sprintf("%s: %s | None = None", k, pyType))
		}
	}
	return fmt.Sprintf("%s(%s)", ent.CallPath, strings.Join(args, ", "))
}

func jsonSchemaToPythonType(prop map[string]any) string {
	if len(prop) == 0 {
		return "Any"
	}
	t, _ := prop["type"].(string)
	switch t {
	case "string":
		return "str"
	case "integer":
		return "int"
	case "number":
		return "float"
	case "boolean":
		return "bool"
	case "array":
		items, _ := prop["items"].(map[string]any)
		return "list[" + jsonSchemaToPythonType(items) + "]"
	case "object":
		return "dict[str, Any]"
	default:
		return "Any"
	}
}

func jsonSchemaToTSType(prop map[string]any) string {
	if len(prop) == 0 {
		return "unknown"
	}
	t, _ := prop["type"].(string)
	switch t {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	case "array":
		items, _ := prop["items"].(map[string]any)
		return jsonSchemaToTSType(items) + "[]"
	case "object":
		return "Record<string, unknown>"
	default:
		return "unknown"
	}
}

func toPascalIdent(raw string) string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		b.WriteString(strings.ToUpper(p[:1]) + p[1:])
	}
	out := b.String()
	if out == "" {
		return "Tool"
	}
	return out
}

func formatToolInterface(ent codeCatalogEntry, lang string) string {
	props, _ := ent.Parameters["properties"].(map[string]any)
	names := schemaPropNames(ent.Parameters)
	reqSet := schemaRequiredSet(ent.Parameters)
	var b strings.Builder

	if normalizeCodeLang(lang) == "ts" {
		ifaceName := toPascalIdent(ent.Name) + "Input"
		if len(names) == 0 {
			fmt.Fprintf(&b, "/** %s */\ndeclare function %s(): Promise<any>;", ent.Description, ent.CallPath)
			return b.String()
		}
		fmt.Fprintf(&b, "interface %s {\n", ifaceName)
		for _, k := range names {
			pm, _ := props[k].(map[string]any)
			desc, _ := pm["description"].(string)
			if desc != "" {
				fmt.Fprintf(&b, "  /** %s */\n", desc)
			}
			opt := "?"
			if reqSet[k] {
				opt = ""
			}
			fmt.Fprintf(&b, "  %s%s: %s;\n", k, opt, jsonSchemaToTSType(pm))
		}
		fmt.Fprintf(&b, "}\n/** %s */\ndeclare function %s(args: %s): Promise<any>;", ent.Description, ent.CallPath, ifaceName)
		return b.String()
	}

	className := toPascalIdent(ent.Name) + "Input"
	if len(names) == 0 {
		fmt.Fprintf(&b, "def %s() -> Any:\n    \"\"\"%s\"\"\"", ent.CallPath, ent.Description)
		return b.String()
	}
	fmt.Fprintf(&b, "class %s(TypedDict, total=False):\n", className)
	for _, k := range names {
		pm, _ := props[k].(map[string]any)
		desc, _ := pm["description"].(string)
		reqTag := ""
		if reqSet[k] {
			reqTag = " [required]"
		}
		pyType := jsonSchemaToPythonType(pm)
		if desc != "" || reqTag != "" {
			fmt.Fprintf(&b, "    %s: %s  #%s %s\n", k, pyType, reqTag, desc)
		} else {
			fmt.Fprintf(&b, "    %s: %s\n", k, pyType)
		}
	}
	fmt.Fprintf(&b, "\n%s  # %s", formatCompactSignature(ent, "python"), ent.Description)
	return b.String()
}

const maxInlineInterfaces = 10

func (e *Engine) execToolsSearch(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	channelID := "general"
	topicID := ""
	sandboxMode := ""
	if tctx != nil {
		channelID = cmp.Or(strings.TrimSpace(tctx.ChannelID), "general")
		topicID = tctx.TopicID
		sandboxMode = tctx.SandboxMode
	}
	query := strings.ToLower(strings.TrimSpace(strArg(args, "query")))
	nsFilter := strings.ToLower(strings.TrimSpace(strArg(args, "namespace")))
	lang := normalizeCodeLang(strArg(args, "lang"))
	limit := min(max(intArg(args, "limit", 15), 1), 40)
	includeInterfaces := boolArg(args, "include_interfaces")

	entries := e.buildCodeCatalogForTurn(ctx, channelID, topicID, sandboxMode, toolCtxDisablesHostTools(tctx))
	nsCounts := make(map[string]int)
	for _, ent := range entries {
		nsCounts[ent.Namespace]++
	}

	tokens := strings.Fields(query)
	type scoredEntry struct {
		entry codeCatalogEntry
		score int
	}
	var matched []scoredEntry
	for _, ent := range entries {
		if nsFilter != "" && strings.ToLower(ent.Namespace) != nsFilter && !strings.HasPrefix(strings.ToLower(ent.Namespace), nsFilter+".") {
			continue
		}
		sc := scoreCatalogEntry(ent, tokens)
		if sc <= 0 {
			continue
		}
		matched = append(matched, scoredEntry{entry: ent, score: sc})
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		return matched[i].entry.CallPath < matched[j].entry.CallPath
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}

	toolsOut := make([]map[string]any, 0, len(matched))
	for i, m := range matched {
		item := map[string]any{
			"name":        m.entry.Name,
			"call_path":   m.entry.CallPath,
			"namespace":   m.entry.Namespace,
			"description": truncateText(m.entry.Description, 240),
			"signature":   formatCompactSignature(m.entry, lang),
		}
		if includeInterfaces && i < maxInlineInterfaces {
			item["interface"] = formatToolInterface(m.entry, lang)
		}
		if m.entry.DirectOnly {
			item["direct_only"] = true
			item["note"] = "Call this tool directly at top level instead of inside code_exec."
		}
		toolsOut = append(toolsOut, item)
	}

	res := map[string]any{
		"lang":       lang,
		"total":      len(entries),
		"namespaces": nsCounts,
		"tools":      toolsOut,
	}
	var skills []Skill
	if v, err := e.vault(); err == nil && v != nil {
		skills, _ = v.ListSkills()
	}
	effectiveCfg := e.Config()
	effectiveCfg.MCPServers = e.effectiveMCPServersForConfig(effectiveCfg)
	if hints := collectInactiveMCPHints(effectiveCfg, e.activeMCPServerSet(channelID, topicID), skills, tokens); len(hints) > 0 {
		res["inactive_mcp_servers"] = hints
	}
	return res, nil
}

func (e *Engine) execToolsInfo(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	names := strSliceArg(args, "names")
	if single := strArg(args, "name"); single != "" {
		names = append(names, single)
	}
	if len(names) == 0 {
		return nil, newErr("names array is required", http.StatusBadRequest)
	}
	channelID := "general"
	topicID := ""
	sandboxMode := ""
	if tctx != nil {
		channelID = cmp.Or(strings.TrimSpace(tctx.ChannelID), "general")
		topicID = tctx.TopicID
		sandboxMode = tctx.SandboxMode
	}
	lang := normalizeCodeLang(strArg(args, "lang"))
	entries := e.buildCodeCatalogForTurn(ctx, channelID, topicID, sandboxMode, toolCtxDisablesHostTools(tctx))

	var interfaces []map[string]any
	var notFound []string
	seen := make(map[string]bool)
	for _, ref := range names {
		ent, ok := resolveCatalogEntry(entries, ref)
		if !ok {
			notFound = append(notFound, ref)
			continue
		}
		if seen[ent.Name] {
			continue
		}
		seen[ent.Name] = true
		item := map[string]any{
			"name":        ent.Name,
			"call_path":   ent.CallPath,
			"namespace":   ent.Namespace,
			"description": ent.Description,
			"interface":   formatToolInterface(ent, lang),
		}
		if ent.DirectOnly {
			item["direct_only"] = true
			item["note"] = "Call this tool directly at top level instead of inside code_exec."
		}
		interfaces = append(interfaces, item)
	}
	res := map[string]any{
		"lang":       lang,
		"interfaces": interfaces,
	}
	if len(notFound) > 0 {
		res["not_found"] = notFound
	}
	return res, nil
}

func appendUniqueStringSliceItem(dst []string, val string) []string {
	if slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}
