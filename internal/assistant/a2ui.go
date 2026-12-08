package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	a2uiVersion        = "v0.9"
	a2uiBasicCatalogID = "https://a2ui.org/specification/v0_9/basic_catalog.json"
	a2uiFleetCatalogID = "https://fleet.local/a2ui/v0_9/fleet_catalog.json"
	a2uiMaxComponents  = 120
)

var a2uiCanonicalComponents = map[string]string{
	"column":          "Column",
	"row":             "Row",
	"card":            "Card",
	"list":            "List",
	"tabs":            "Tabs",
	"divider":         "Divider",
	"modal":           "Modal",
	"text":            "Text",
	"icon":            "Icon",
	"image":           "Image",
	"button":          "Button",
	"textfield":       "TextField",
	"text_field":      "TextField",
	"checkbox":        "CheckBox",
	"check_box":       "CheckBox",
	"choicepicker":    "ChoicePicker",
	"choice_picker":   "ChoicePicker",
	"slider":          "Slider",
	"datetimeinput":   "DateTimeInput",
	"date_time":       "DateTimeInput",
	"date_time_input": "DateTimeInput",
	"badge":           "Badge",
	"metric":          "Metric",
	"table":           "Table",
	"keyvalue":        "KeyValue",
	"key_value":       "KeyValue",
}

var a2uiInputComponents = map[string]bool{
	"TextField":     true,
	"CheckBox":      true,
	"ChoicePicker":  true,
	"Slider":        true,
	"DateTimeInput": true,
	"Modal":         true,
	"Tabs":          true,
}

var reA2UITemplateExpr = regexp.MustCompile(`\{\{\s*([^}]+?)\s*\}\}`)

type a2uiActionButton struct {
	Label  string
	Prompt string
}

func normalizeA2UIComponentName(raw string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(raw))
	key = strings.ReplaceAll(key, "-", "_")
	canon, ok := a2uiCanonicalComponents[key]
	return canon, ok
}

func isAllowedA2UICatalogID(id string) bool {
	trimmed := strings.TrimSpace(id)
	return trimmed == "" || trimmed == a2uiFleetCatalogID || trimmed == a2uiBasicCatalogID
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strArg(m, k); s != "" {
			return s
		}
	}
	return ""
}

func unwrapA2UIArgs(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	if _, hasComp := args["components"]; hasComp {
		return args
	}
	if _, hasMsgs := args["messages"]; hasMsgs {
		return args
	}
	if nested, ok := args["data"].(map[string]any); ok {
		merged := maps.Clone(nested)
		if title := strArg(args, "title"); title != "" && strArg(merged, "title") == "" {
			merged["title"] = title
		}
		if summary := strArg(args, "summary"); summary != "" && strArg(merged, "summary") == "" {
			merged["summary"] = summary
		}
		return merged
	}
	return args
}

func applyA2UIMessagesEnvelope(msgs []any, surfaceID, catalogID, rootID string, dataModel map[string]any, rawComponents []any) (string, string, string, []any, error) {
	for _, item := range msgs {
		msg, ok := item.(map[string]any)
		if !ok {
			return "", "", "", nil, newErr("a2ui messages entries must be JSON objects", http.StatusBadRequest)
		}
		if cs, ok := mapField(msg, "createSurface", "beginRendering"); ok {
			surfaceID = cmp.Or(firstNonEmptyString(cs, "surfaceId", "surface_id"), surfaceID)
			catalogID = cmp.Or(firstNonEmptyString(cs, "catalogId", "catalog_id"), catalogID)
			rootID = cmp.Or(strArg(cs, "root"), rootID)
		}
		if uc, ok := mapField(msg, "updateComponents", "surfaceUpdate"); ok {
			if sid := firstNonEmptyString(uc, "surfaceId", "surface_id"); sid != "" && surfaceID == "surface-1" {
				surfaceID = sid
			}
			if comps, ok := uc["components"].([]any); ok {
				rawComponents = append(rawComponents, comps...)
			}
		}
		if dm, ok := mapField(msg, "updateDataModel", "dataModelUpdate"); ok {
			applyA2UIDataModelUpdate(dataModel, dm)
		}
	}
	return surfaceID, catalogID, rootID, rawComponents, nil
}

func normalizeA2UIComponents(rawComponents []any, dataModel map[string]any) ([]map[string]any, map[string]map[string]any, string, error) {
	normalized := make([]map[string]any, 0, len(rawComponents))
	byID := make(map[string]map[string]any, len(rawComponents))
	firstID := ""
	for i, item := range rawComponents {
		rawComp, ok := item.(map[string]any)
		if !ok {
			return nil, nil, "", newErr(fmt.Sprintf("a2ui component[%d] must be an object", i), http.StatusBadRequest)
		}
		comp := maps.Clone(rawComp)
		id := strArg(comp, "id")
		if id == "" {
			return nil, nil, "", newErr(fmt.Sprintf("a2ui component[%d] is missing non-empty id", i), http.StatusBadRequest)
		}
		if _, dup := byID[id]; dup {
			return nil, nil, "", newErr(fmt.Sprintf("duplicate a2ui component id %q", id), http.StatusBadRequest)
		}
		rawType := firstNonEmptyString(comp, "component", "type")
		canonType, ok := normalizeA2UIComponentName(rawType)
		if !ok {
			return nil, nil, "", newErr(fmt.Sprintf("unsupported a2ui component %q on %q", rawType, id), http.StatusBadRequest)
		}
		comp["id"] = id
		comp["component"] = canonType
		delete(comp, "type")
		if canonType == "Image" {
			if err := validateA2UIImageComponent(comp, dataModel); err != nil {
				return nil, nil, "", err
			}
		}
		firstID = cmp.Or(firstID, id)
		byID[id] = comp
		normalized = append(normalized, comp)
	}
	return normalized, byID, firstID, nil
}

func validateA2UIGraph(rootID string, normalized []map[string]any, byID map[string]map[string]any) error {
	if _, ok := byID[rootID]; !ok {
		return newErr(fmt.Sprintf("a2ui root component %q not found in components", rootID), http.StatusBadRequest)
	}
	adj := make(map[string][]string, len(normalized))
	for _, comp := range normalized {
		id := comp["id"].(string)
		refs, err := collectA2UIChildRefs(comp)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if _, exists := byID[ref]; !exists {
				return newErr(fmt.Sprintf("a2ui component %q references missing child %q", id, ref), http.StatusBadRequest)
			}
		}
		adj[id] = refs
	}
	if cycle := findA2UICycle(rootID, adj, byID); cycle != "" {
		return newErr(fmt.Sprintf("a2ui component cycle detected involving %q", cycle), http.StatusBadRequest)
	}
	return nil
}

func buildRenderA2UIPayload(rawArgs map[string]any) (WidgetPayload, error) {
	args := unwrapA2UIArgs(rawArgs)
	title := strArg(args, "title")
	summary := strArg(args, "summary")
	surfaceID := cmp.Or(firstNonEmptyString(args, "surfaceId", "surface_id"), "surface-1")
	catalogID := cmp.Or(firstNonEmptyString(args, "catalogId", "catalog_id"), a2uiFleetCatalogID)
	rootID := strArg(args, "root")

	dataModel := map[string]any{}
	if dm, ok := args["dataModel"].(map[string]any); ok {
		dataModel = maps.Clone(dm)
	} else if dm, ok := args["data_model"].(map[string]any); ok {
		dataModel = maps.Clone(dm)
	}

	var rawComponents []any
	if list, ok := args["components"].([]any); ok {
		rawComponents = append(rawComponents, list...)
	}
	if msgs, ok := args["messages"].([]any); ok {
		var err error
		surfaceID, catalogID, rootID, rawComponents, err = applyA2UIMessagesEnvelope(msgs, surfaceID, catalogID, rootID, dataModel, rawComponents)
		if err != nil {
			return WidgetPayload{}, err
		}
	}

	if !isAllowedA2UICatalogID(catalogID) {
		return WidgetPayload{}, newErr(fmt.Sprintf("unsupported a2ui catalogId %q", catalogID), http.StatusBadRequest)
	}
	if len(rawComponents) == 0 {
		if dsl := strArg(args, "dsl"); dsl != "" {
			return compileUIDSL(dsl, title, summary)
		}
		return WidgetPayload{}, newErr("render_a2ui requires a non-empty components array (or updateComponents message)", http.StatusBadRequest)
	}
	if len(rawComponents) > a2uiMaxComponents {
		return WidgetPayload{}, newErr(fmt.Sprintf("render_a2ui exceeds max %d components (got %d)", a2uiMaxComponents, len(rawComponents)), http.StatusBadRequest)
	}

	normalized, byID, firstID, err := normalizeA2UIComponents(rawComponents, dataModel)
	if err != nil {
		return WidgetPayload{}, err
	}
	if rootID == "" {
		if _, hasDefaultRoot := byID["root"]; hasDefaultRoot {
			rootID = "root"
		} else {
			rootID = firstID
		}
	}
	if err := validateA2UIGraph(rootID, normalized, byID); err != nil {
		return WidgetPayload{}, err
	}

	surfaceData := map[string]any{
		"version":    a2uiVersion,
		"surfaceId":  surfaceID,
		"catalogId":  catalogID,
		"root":       rootID,
		"components": normalized,
	}
	if len(dataModel) > 0 {
		surfaceData["dataModel"] = dataModel
	}
	summary = cmp.Or(summary, summarizeA2UISurface(surfaceData))

	return WidgetPayload{
		Kind:    "a2ui",
		Title:   title,
		Summary: summary,
		Data:    surfaceData,
	}, nil
}

func mapField(m map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if sub, ok := m[k].(map[string]any); ok {
			return sub, true
		}
	}
	return nil, false
}

func applyA2UIDataModelUpdate(dataModel, dm map[string]any) {
	path := strings.TrimSpace(strArg(dm, "path"))
	val, hasVal := dm["value"]
	if !hasVal {
		if c, ok := dm["contents"]; ok {
			val = c
			hasVal = true
		} else if d, ok := dm["data"]; ok {
			val = d
			hasVal = true
		}
	}
	if !hasVal {
		return
	}
	if path == "" || path == "/" {
		if m, ok := val.(map[string]any); ok {
			maps.Copy(dataModel, m)
		}
		return
	}
	setA2UIPointer(dataModel, path, val)
}

func setA2UIPointer(root map[string]any, ptr string, val any) {
	segs := parseJSONPointerSegments(ptr)
	if len(segs) == 0 {
		return
	}
	cur := root
	for _, seg := range segs[:len(segs)-1] {
		next, ok := cur[seg].(map[string]any)
		if !ok {
			next = make(map[string]any)
			cur[seg] = next
		}
		cur = next
	}
	cur[segs[len(segs)-1]] = val
}

func parseJSONPointerSegments(ptr string) []string {
	clean := strings.TrimSpace(ptr)
	clean = strings.TrimPrefix(clean, "@")
	clean = strings.TrimSpace(clean)
	if !strings.HasPrefix(clean, "/") {
		return nil
	}
	rawParts := strings.Split(clean[1:], "/")
	out := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if part == "" {
			continue
		}
		part = strings.ReplaceAll(part, "~1", "/")
		part = strings.ReplaceAll(part, "~0", "~")
		out = append(out, part)
	}
	return out
}

func resolveA2UIPointer(dataModel map[string]any, ptr string) (any, bool) {
	if len(dataModel) == 0 {
		return nil, false
	}
	segs := parseJSONPointerSegments(ptr)
	if len(segs) == 0 {
		if strings.TrimSpace(ptr) == "/" || strings.TrimSpace(ptr) == "@/" {
			return dataModel, true
		}
		return nil, false
	}
	var cur any = dataModel
	for _, seg := range segs {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[seg]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func resolveA2UIString(val any, dataModel map[string]any) string {
	switch v := val.(type) {
	case nil:
		return ""
	case string:
		trimmed := strings.TrimSpace(v)
		if ptr, ok := extractDynamicPointerString(trimmed); ok {
			if resolved, found := resolveA2UIPointer(dataModel, ptr); found {
				return formatA2UIScalar(resolved)
			}
			return ""
		}
		if strings.Contains(v, "{{") {
			return reA2UITemplateExpr.ReplaceAllStringFunc(v, func(match string) string {
				sub := reA2UITemplateExpr.FindStringSubmatch(match)
				if len(sub) < 2 {
					return ""
				}
				if resolved, found := resolveA2UIPointer(dataModel, sub[1]); found {
					return formatA2UIScalar(resolved)
				}
				return ""
			})
		}
		return v
	case map[string]any:
		if p := strArg(v, "path"); p != "" {
			if resolved, found := resolveA2UIPointer(dataModel, p); found {
				return formatA2UIScalar(resolved)
			}
			if lit, ok := v["literalString"].(string); ok {
				return lit
			}
			return ""
		}
		if lit, ok := v["literalString"].(string); ok {
			return lit
		}
		if lit, ok := v["literal"]; ok {
			return formatA2UIScalar(lit)
		}
		return ""
	default:
		return formatA2UIScalar(v)
	}
}

func extractDynamicPointerString(s string) (string, bool) {
	if !strings.HasPrefix(s, "@") {
		return "", false
	}
	rest := strings.TrimSpace(s[1:])
	if strings.HasPrefix(rest, "/") {
		return rest, true
	}
	return "", false
}

func formatA2UIScalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool, int, int64, float64:
		return fmt.Sprint(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func isSafeA2UIImageURL(raw string) bool {
	u := strings.TrimSpace(raw)
	if u == "" {
		return false
	}
	low := strings.ToLower(u)
	if strings.HasPrefix(low, "data:image/") {
		return true
	}
	if strings.HasPrefix(u, "/v1/assistant/files/") && !strings.Contains(u, "..") {
		return true
	}
	return false
}

func validateA2UIImageComponent(comp, dataModel map[string]any) error {
	rawURL := comp["url"]
	if rawURL == nil {
		rawURL = comp["src"]
	}
	resolved := resolveA2UIString(rawURL, dataModel)
	if resolved == "" {
		if s, ok := rawURL.(string); ok {
			resolved = strings.TrimSpace(s)
		}
	}
	if !isSafeA2UIImageURL(resolved) {
		return newErr(fmt.Sprintf("a2ui Image %q must use data:image/... or /v1/assistant/files/... (external URLs are blocked by offline CSP)", comp["id"]), http.StatusBadRequest)
	}
	return nil
}

func collectA2UIChildRefs(comp map[string]any) ([]string, error) {
	var refs []string
	id := strArg(comp, "id")
	for _, key := range []string{"child", "entryPointChild", "contentChild"} {
		if c := strArg(comp, key); c != "" {
			refs = append(refs, c)
		}
	}
	if ch, ok := comp["children"]; ok && ch != nil {
		switch v := ch.(type) {
		case []any:
			for _, item := range v {
				s, ok := item.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return nil, newErr(fmt.Sprintf("a2ui component %q children must be component ID strings", id), http.StatusBadRequest)
				}
				refs = append(refs, strings.TrimSpace(s))
			}
		case map[string]any:
			cid := firstNonEmptyString(v, "componentId", "component_id")
			if cid == "" {
				return nil, newErr(fmt.Sprintf("a2ui component %q template children requires componentId", id), http.StatusBadRequest)
			}
			refs = append(refs, cid)
		default:
			return nil, newErr(fmt.Sprintf("a2ui component %q has invalid children field", id), http.StatusBadRequest)
		}
	}
	for _, key := range []string{"tabItems", "tabs"} {
		if rawTabs, ok := comp[key].([]any); ok {
			for i, item := range rawTabs {
				tab, ok := item.(map[string]any)
				if !ok {
					return nil, newErr(fmt.Sprintf("a2ui component %q %s[%d] must be an object", id, key, i), http.StatusBadRequest)
				}
				if child := strArg(tab, "child"); child != "" {
					refs = append(refs, child)
				}
			}
		}
	}
	return refs, nil
}

func findA2UICycle(rootID string, adj map[string][]string, byID map[string]map[string]any) string {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(byID))
	var dfs func(string) string
	dfs = func(node string) string {
		state[node] = visiting
		for _, next := range adj[node] {
			switch state[next] {
			case visiting:
				return next
			case unvisited:
				if cyc := dfs(next); cyc != "" {
					return cyc
				}
			}
		}
		state[node] = visited
		return ""
	}
	if cyc := dfs(rootID); cyc != "" {
		return cyc
	}
	for id := range byID {
		if state[id] == unvisited {
			if cyc := dfs(id); cyc != "" {
				return cyc
			}
		}
	}
	return ""
}

func a2uiDataModelMap(data map[string]any) map[string]any {
	dm, _ := data["dataModel"].(map[string]any)
	return dm
}

func a2uiComponentList(data map[string]any) []map[string]any {
	switch raw := data["components"].(type) {
	case []map[string]any:
		return raw
	case []any:
		out := make([]map[string]any, 0, len(raw))
		for _, it := range raw {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func summarizeA2UISurface(data map[string]any) string {
	dm := a2uiDataModelMap(data)
	comps := a2uiComponentList(data)
	if len(comps) == 0 {
		return ""
	}
	var parts []string
	seen := make(map[string]struct{})
	addPart := func(s string) {
		clean := strings.Join(strings.Fields(s), " ")
		if clean == "" {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		parts = append(parts, clean)
	}
	for _, c := range comps {
		if len(parts) >= 4 {
			break
		}
		kind := strArg(c, "component")
		switch kind {
		case "Metric":
			lbl := resolveA2UIString(c["label"], dm)
			val := resolveA2UIString(c["value"], dm)
			if val != "" {
				if lbl != "" {
					addPart(lbl + ": " + val)
				} else {
					addPart(val)
				}
			}
		case "Badge":
			if txt := resolveA2UIString(cmp.Or(c["text"], c["label"]), dm); txt != "" {
				addPart("[" + txt + "]")
			}
		case "Text":
			if txt := resolveA2UIString(c["text"], dm); txt != "" {
				addPart(truncateText(txt, 90))
			}
		case "KeyValue":
			summarizeA2UIKeyValue(c["items"], dm, func(s string) {
				if len(parts) < 4 {
					addPart(s)
				}
			})
		}
	}
	return truncateText(strings.Join(parts, " · "), 240)
}

func summarizeA2UIKeyValue(rawItems any, dm map[string]any, addPart func(string)) {
	switch items := rawItems.(type) {
	case []any:
		for _, item := range items {
			switch it := item.(type) {
			case map[string]any:
				k := resolveA2UIString(cmp.Or(it["key"], it["label"], it["name"]), dm)
				v := resolveA2UIString(it["value"], dm)
				if k != "" && v != "" {
					addPart(k + ": " + v)
				} else if txt := cmp.Or(k, v); txt != "" {
					addPart(truncateText(txt, 90))
				}
			default:
				if txt := resolveA2UIString(item, dm); txt != "" {
					addPart(truncateText(txt, 90))
				}
			}
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(items)) {
			if v := resolveA2UIString(items[k], dm); v != "" {
				addPart(k + ": " + v)
			}
		}
	}
}

func extractA2UIActionButtons(data map[string]any) ([]a2uiActionButton, bool) {
	dm := a2uiDataModelMap(data)
	comps := a2uiComponentList(data)
	if len(comps) == 0 {
		return nil, false
	}
	byID := make(map[string]map[string]any, len(comps))
	hasInputs := false
	for _, c := range comps {
		id := strArg(c, "id")
		if id != "" {
			byID[id] = c
		}
		if a2uiInputComponents[strArg(c, "component")] {
			hasInputs = true
		}
	}
	var buttons []a2uiActionButton
	for _, c := range comps {
		if strArg(c, "component") != "Button" {
			continue
		}
		label := resolveA2UIButtonLabel(c, byID, dm)
		prompt := resolveA2UIActionPrompt(c["action"], dm, label)
		if prompt == "" {
			continue
		}
		if label == "" {
			label = truncateText(prompt, 40)
		}
		buttons = append(buttons, a2uiActionButton{Label: label, Prompt: prompt})
	}
	return buttons, hasInputs
}

func resolveA2UIButtonLabel(c map[string]any, byID map[string]map[string]any, dm map[string]any) string {
	for _, k := range []string{"label", "text", "title"} {
		if s := resolveA2UIString(c[k], dm); strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	if childID := strArg(c, "child"); childID != "" {
		if child, ok := byID[childID]; ok {
			for _, k := range []string{"text", "label"} {
				if s := resolveA2UIString(child[k], dm); strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

func resolveA2UIActionPrompt(rawAction any, dm map[string]any, fallbackLabel string) string {
	switch act := rawAction.(type) {
	case string:
		return strings.TrimSpace(resolveA2UIString(act, dm))
	case map[string]any:
		if p := resolveA2UIString(act["prompt"], dm); strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p)
		}
		if ev, ok := act["event"].(map[string]any); ok {
			if p := resolveA2UIString(ev["prompt"], dm); strings.TrimSpace(p) != "" {
				return strings.TrimSpace(p)
			}
			if ctxMap, ok := ev["context"].(map[string]any); ok {
				if p := resolveA2UIContextPrompt(ctxMap, dm); p != "" {
					return p
				}
			}
			if name := strArg(ev, "name"); name != "" {
				return formatA2UIEventFallbackPrompt(name, ev["context"], dm)
			}
		}
		if ctxMap, ok := act["context"].(map[string]any); ok {
			if p := resolveA2UIContextPrompt(ctxMap, dm); p != "" {
				return p
			}
		}
		if name := strArg(act, "name"); name != "" {
			return formatA2UIEventFallbackPrompt(name, act["context"], dm)
		}
	}
	return strings.TrimSpace(fallbackLabel)
}

func resolveA2UIContextPrompt(ctxMap, dm map[string]any) string {
	if len(ctxMap) == 0 {
		return ""
	}
	if len(ctxMap) == 1 {
		for _, k := range []string{"prompt", "value", "message"} {
			if v, ok := ctxMap[k]; ok {
				if s := strings.TrimSpace(resolveA2UIString(v, dm)); s != "" {
					return s
				}
			}
		}
	}
	if p, ok := ctxMap["prompt"]; ok {
		if s := strings.TrimSpace(resolveA2UIString(p, dm)); s != "" {
			return s
		}
	}
	return ""
}

func formatA2UIEventFallbackPrompt(name string, rawCtx any, dm map[string]any) string {
	ctxMap, _ := rawCtx.(map[string]any)
	if len(ctxMap) == 0 {
		return "[A2UI: " + name + "]"
	}
	keys := make([]string, 0, len(ctxMap))
	for k := range ctxMap {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		val := strings.TrimSpace(resolveA2UIString(ctxMap[k], dm))
		if val != "" {
			parts = append(parts, fmt.Sprintf("%s=%s", k, val))
		}
	}
	if len(parts) == 0 {
		return "[A2UI: " + name + "]"
	}
	return fmt.Sprintf("[A2UI: %s] %s", name, strings.Join(parts, ", "))
}

func extractFencedUIWidgets(e *Engine, content string) (string, []WidgetPayload) {
	if content == "" {
		return "", nil
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	outLines := make([]string, 0, len(lines))
	var extracted []WidgetPayload

	for i := 0; i < len(lines); {
		fenceChar, fenceLen, lang, ok := matchFencedUIBlockOpen(lines[i])
		if !ok {
			outLines = append(outLines, lines[i])
			i++
			continue
		}
		closeIdx := -1
		for j := i + 1; j < len(lines); j++ {
			if isClosingFenceLine(lines[j], fenceChar, fenceLen) {
				closeIdx = j
				break
			}
		}
		if closeIdx == -1 {
			outLines = append(outLines, lines[i])
			i++
			continue
		}
		body := strings.Join(lines[i+1:closeIdx], "\n")
		if wp, parsed := parseRescuedFencedUI(e, lang, body); parsed {
			extracted = append(extracted, wp)
			i = closeIdx + 1
			continue
		}
		outLines = append(outLines, lines[i:closeIdx+1]...)
		i = closeIdx + 1
	}

	if len(extracted) == 0 {
		return strings.TrimSpace(content), nil
	}
	cleaned := collapseExtraBlankLines(strings.Join(outLines, "\n"))
	return strings.TrimSpace(cleaned), extracted
}

func matchFencedUIBlockOpen(line string) (fenceChar byte, fenceLen int, lang string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 {
		return 0, 0, "", false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, "", false
	}
	info := strings.TrimSpace(trimmed[count:])
	if ch == '`' && strings.Contains(info, "`") {
		return 0, 0, "", false
	}
	fields := strings.Fields(info)
	if len(fields) == 0 {
		return 0, 0, "", false
	}
	tag := strings.ToLower(fields[0])
	switch tag {
	case "render_card", "render_a2ui", "a2ui", "render_widget", "ui", "openui":
		return ch, count, tag, true
	default:
		return 0, 0, "", false
	}
}

func isClosingFenceLine(line string, ch byte, minLen int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < minLen {
		return false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	return count >= minLen && strings.TrimSpace(trimmed[count:]) == ""
}

func parseRescuedFencedUI(e *Engine, lang, body string) (WidgetPayload, bool) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return WidgetPayload{}, false
	}
	switch lang {
	case "render_card":
		var args map[string]any
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			return WidgetPayload{}, false
		}
		if e == nil {
			return WidgetPayload{}, false
		}
		wp, err := e.buildRenderCardPayload(args)
		return wp, err == nil
	case "render_a2ui", "a2ui":
		var args map[string]any
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			return WidgetPayload{}, false
		}
		wp, err := buildRenderA2UIPayload(args)
		return wp, err == nil
	case "render_widget":
		var args map[string]any
		if strings.HasPrefix(trimmed, "{") {
			if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
				return WidgetPayload{}, false
			}
		} else {
			args = map[string]any{"title": "Interactive Widget", "html": trimmed}
		}
		wp, err := buildRenderWidgetPayload(args)
		return wp, err == nil
	case "ui", "openui":
		wp, err := compileUIDSL(trimmed, "Interactive View", "")
		return wp, err == nil
	default:
		return WidgetPayload{}, false
	}
}

func collapseExtraBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blanks := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			blanks++
			if blanks <= 1 {
				out = append(out, "")
			}
			continue
		}
		blanks = 0
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
