package uidsl

import (
	"cmp"
	"fmt"
	"maps"
	"strings"
)

type uiGraphBuilder struct {
	components []any
	dataModel  map[string]any
	nextID     int
	ids        map[string]bool
	compInputs map[string][]string
}

func newUIGraphBuilder() *uiGraphBuilder {
	return &uiGraphBuilder{
		dataModel:  map[string]any{},
		ids:        map[string]bool{},
		compInputs: map[string][]string{},
	}
}

func (b *uiGraphBuilder) add(component string, props map[string]any, fieldNames ...string) string {
	b.nextID++
	id := fmt.Sprintf("c%d", b.nextID)
	comp := map[string]any{
		"id":        id,
		"component": component,
	}
	maps.Copy(comp, props)
	b.components = append(b.components, comp)
	b.ids[id] = true
	if len(fieldNames) > 0 {
		b.compInputs[id] = append([]string(nil), fieldNames...)
	}
	return id
}

func (b *uiGraphBuilder) hasComponent(id string) bool {
	return b != nil && b.ids[id]
}

func (b *uiGraphBuilder) addColumn(children []string) string {
	return b.add("Column", map[string]any{"children": stringSliceToAny(children)})
}

func (b *uiGraphBuilder) addRow(children []string) string {
	return b.add("Row", map[string]any{"children": stringSliceToAny(children)})
}

func (b *uiGraphBuilder) addCard(title, tone string, children []string) string {
	inner := children
	if strings.TrimSpace(title) != "" {
		hdr := b.add("Text", map[string]any{"text": title, "variant": "h4"})
		inner = append([]string{hdr}, children...)
	}
	var childID string
	if len(inner) == 1 {
		childID = inner[0]
	} else {
		childID = b.addColumn(inner)
	}
	props := map[string]any{"child": childID}
	if strings.TrimSpace(tone) != "" {
		props["tone"] = strings.TrimSpace(tone)
	}
	return b.add("Card", props)
}

const maxUIDSLFieldWalkDepth = 64

func (b *uiGraphBuilder) collectFields(ids []string) []string {
	byID := make(map[string]map[string]any, len(b.components))
	for _, raw := range b.components {
		if comp, _ := raw.(map[string]any); comp != nil {
			if cid := strArg(comp, "id"); cid != "" {
				byID[cid] = comp
			}
		}
	}
	seen := map[string]bool{}
	visited := map[string]bool{}
	var out []string
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		if id == "" || depth > maxUIDSLFieldWalkDepth || visited[id] {
			return
		}
		visited[id] = true
		for _, f := range b.compInputs[id] {
			if f != "" && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
		comp := byID[id]
		if comp == nil {
			return
		}
		if c := strArg(comp, "child"); c != "" {
			walk(c, depth+1)
		}
		if ch, ok := comp["children"].([]any); ok {
			for _, item := range ch {
				if cid, ok := item.(string); ok {
					walk(cid, depth+1)
				}
			}
		}
		key := "tabItems"
		if comp["component"] == "Accordion" {
			key = "sections"
		}
		if tabs, ok := comp[key].([]any); ok {
			for _, item := range tabs {
				if tabMap, ok := item.(map[string]any); ok {
					if cid := strArg(tabMap, "child"); cid != "" {
						walk(cid, depth+1)
					}
				}
			}
		}
	}
	for _, id := range ids {
		walk(id, 0)
	}
	return out
}

func (b *uiGraphBuilder) buildSurface(rootID, title, summary string) (WidgetPayload, error) {
	args := map[string]any{
		"title":      title,
		"summary":    summary,
		"root":       rootID,
		"components": b.components,
	}
	if len(b.dataModel) > 0 {
		args["data_model"] = b.dataModel
	}
	return BuildRenderA2UIPayload(args)
}

func stringSliceToAny(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeFieldSlug(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "/"))
	s = strings.ReplaceAll(s, " ", "_")
	return s
}

func bindFieldActionContext(fields []string) map[string]any {
	ctx := make(map[string]any, len(fields))
	for _, f := range fields {
		ctx[f] = map[string]any{"path": "/" + f}
	}
	return ctx
}

func buildActionButtonsRow(b *uiGraphBuilder, rawActions []any) (string, bool) {
	var btnIDs []string
	for _, raw := range rawActions {
		actMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		label := firstNonEmptyString(actMap, "label", "title", "text")
		prompt := firstNonEmptyString(actMap, "prompt", "value", "message")
		if label == "" && prompt == "" {
			continue
		}
		props := map[string]any{
			"label":   cmp.Or(label, truncateText(prompt, 40)),
			"variant": cmp.Or(strArg(actMap, "variant"), "secondary"),
			"action":  map[string]any{"prompt": cmp.Or(prompt, label)},
		}
		btnIDs = append(btnIDs, b.add("Button", props))
	}
	if len(btnIDs) == 0 {
		return "", false
	}
	return b.addRow(btnIDs), true
}

// BuildAskFormPayload compiles an ask_form schema into a validated A2UI WidgetPayload.
func BuildAskFormPayload(args map[string]any) (WidgetPayload, error) {
	title := strArg(args, "title")
	if title == "" {
		return WidgetPayload{}, newErr("ask_form requires a non-empty title")
	}
	rawFields, ok := args["fields"].([]any)
	if !ok || len(rawFields) == 0 {
		return WidgetPayload{}, newErr("ask_form requires a non-empty fields array")
	}
	b := newUIGraphBuilder()
	var children []string
	if desc := strArg(args, "description"); desc != "" {
		children = append(children, b.add("Text", map[string]any{"text": desc, "variant": "caption", "markdown": true}))
	}
	var fieldNames []string
	for i, item := range rawFields {
		fm, ok := item.(map[string]any)
		if !ok {
			return WidgetPayload{}, newErr(fmt.Sprintf("ask_form fields[%d] must be an object", i))
		}
		cid, name, err := compileFormFieldMap(b, fm, i)
		if err != nil {
			return WidgetPayload{}, err
		}
		children = append(children, cid)
		fieldNames = append(fieldNames, name)
	}
	actionName := cmp.Or(strArg(args, "action_name"), "form_submit")
	submitLabel := cmp.Or(strArg(args, "submit_label"), "Submit")
	submitID := b.add("Button", map[string]any{
		"label":   submitLabel,
		"variant": "primary",
		"action": map[string]any{
			"event": map[string]any{
				"name":    actionName,
				"context": bindFieldActionContext(fieldNames),
			},
		},
	})
	btnRow := []string{submitID}
	if cancelLabel := strArg(args, "cancel_label"); cancelLabel != "" {
		btnRow = append(btnRow, b.add("Button", map[string]any{
			"label":   cancelLabel,
			"variant": "ghost",
			"action":  map[string]any{"prompt": cancelLabel},
		}))
	}
	children = append(children, b.addRow(btnRow))
	rootID := b.addCard(title, "", children)
	summary := cmp.Or(strArg(args, "summary"), fmt.Sprintf("%s (%d fields)", title, len(fieldNames)))
	return b.buildSurface(rootID, title, summary)
}

func compileFormFieldMap(b *uiGraphBuilder, fm map[string]any, idx int) (string, string, error) {
	name := normalizeFieldSlug(firstNonEmptyString(fm, "name", "id", "key"))
	if name == "" {
		return "", "", newErr(fmt.Sprintf("ask_form fields[%d] requires a non-empty name", idx))
	}
	label := cmp.Or(strArg(fm, "label"), name)
	ftype := strings.ToLower(cmp.Or(strArg(fm, "type"), "text"))
	ftype = strings.ReplaceAll(ftype, "-", "_")
	ptr := map[string]any{"path": "/" + name}

	switch ftype {
	case "text", "short_text", "string", "textarea", "long_text", "number", "int", "float", "password", "secret":
		variant := "shortText"
		switch ftype {
		case "textarea", "long_text":
			variant = "longText"
		case "number", "int", "float":
			variant = "number"
		case "password", "secret":
			variant = "obscured"
		}
		setFieldDefault(b.dataModel, name, fm["default"], "")
		props := map[string]any{"label": label, "value": ptr, "variant": variant}
		if ph := strArg(fm, "placeholder"); ph != "" {
			props["placeholder"] = ph
		}
		if rows := intArg(fm, "rows", 0); rows > 0 && variant == "longText" {
			props["rows"] = rows
		}
		return b.add("TextField", props, name), name, nil

	case "select", "choice", "radio", "multiselect", "multi_select", "choices":
		opts, ok := fm["options"].([]any)
		if !ok || len(opts) == 0 {
			return "", "", newErr(fmt.Sprintf("ask_form field %q (%s) requires non-empty options", name, ftype))
		}
		multi := ftype == "multiselect" || ftype == "multi_select" || ftype == "choices"
		variant := "singleSelection"
		var fallback any = ""
		if multi {
			variant = "multipleSelection"
			fallback = []any{}
		}
		setFieldDefault(b.dataModel, name, fm["default"], fallback)
		return b.add("ChoicePicker", map[string]any{
			"label":    label,
			"options":  opts,
			"value":    ptr,
			"variant":  variant,
			"multiple": multi,
		}, name), name, nil

	case "checkbox", "bool", "boolean", "toggle":
		setFieldDefault(b.dataModel, name, fm["default"], false)
		return b.add("CheckBox", map[string]any{"label": label, "value": ptr}, name), name, nil

	case "slider", "range":
		minVal := numOrDefault(fm["min"], 0)
		maxVal := numOrDefault(fm["max"], 100)
		stepVal := numOrDefault(fm["step"], 1)
		setFieldDefault(b.dataModel, name, fm["default"], minVal)
		return b.add("Slider", map[string]any{
			"label": label,
			"value": ptr,
			"min":   minVal,
			"max":   maxVal,
			"step":  stepVal,
		}, name), name, nil

	case "date", "time", "datetime":
		setFieldDefault(b.dataModel, name, fm["default"], "")
		return b.add("DateTimeInput", map[string]any{
			"label":      label,
			"value":      ptr,
			"enableDate": ftype != "time",
			"enableTime": ftype == "time" || ftype == "datetime",
		}, name), name, nil

	default:
		return "", "", newErr(fmt.Sprintf("unsupported ask_form field type %q on %q", ftype, name))
	}
}

func setFieldDefault(dm map[string]any, name string, rawDefault, fallback any) {
	if rawDefault != nil {
		dm[name] = rawDefault
		return
	}
	dm[name] = fallback
}

func numOrDefault(raw any, fallback float64) float64 {
	switch v := raw.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return fallback
	}
}

// BuildRenderTablePayload compiles a render_table schema into a validated A2UI WidgetPayload.
func BuildRenderTablePayload(args map[string]any) (WidgetPayload, error) {
	cols, ok := args["columns"].([]any)
	if !ok || len(cols) == 0 {
		return WidgetPayload{}, newErr("render_table requires a non-empty columns array")
	}
	rows, _ := args["rows"].([]any)
	if rows == nil {
		rows = []any{}
	}
	title := cmp.Or(strArg(args, "title"), "Table")
	b := newUIGraphBuilder()
	var children []string
	if desc := strArg(args, "description"); desc != "" {
		children = append(children, b.add("Text", map[string]any{"text": desc, "variant": "caption", "markdown": true}))
	}
	tblProps := map[string]any{"columns": cols, "rows": rows}
	if rowPrompt := strArg(args, "row_action_prompt"); rowPrompt != "" {
		tblProps["rowAction"] = map[string]any{"prompt": rowPrompt}
	}
	children = append(children, b.add("Table", tblProps))
	if rawActions, ok := args["actions"].([]any); ok {
		if rowID, hasRow := buildActionButtonsRow(b, rawActions); hasRow {
			children = append(children, rowID)
		}
	}
	rootID := b.addCard(title, "", children)
	summary := cmp.Or(strArg(args, "summary"), fmt.Sprintf("%s (%d rows)", title, len(rows)))
	return b.buildSurface(rootID, title, summary)
}

// BuildRenderDashboardPayload compiles a render_dashboard schema into a validated A2UI WidgetPayload.
func BuildRenderDashboardPayload(args map[string]any) (WidgetPayload, error) {
	rawMetrics, _ := args["metrics"].([]any)
	rawSections, _ := args["sections"].([]any)
	if len(rawMetrics) == 0 && len(rawSections) == 0 {
		return WidgetPayload{}, newErr("render_dashboard requires metrics or sections")
	}
	title := cmp.Or(strArg(args, "title"), "Dashboard")
	b := newUIGraphBuilder()
	var rootChildren []string
	if desc := strArg(args, "description"); desc != "" {
		rootChildren = append(rootChildren, b.add("Text", map[string]any{"text": desc, "variant": "caption", "markdown": true}))
	}
	if len(rawMetrics) > 0 {
		var metricIDs []string
		for _, item := range rawMetrics {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			props := map[string]any{
				"label": strArg(m, "label"),
				"value": cmp.Or(m["value"], any("")),
			}
			if d := strArg(m, "delta"); d != "" {
				props["delta"] = d
			}
			if t := strArg(m, "tone"); t != "" {
				props["tone"] = t
			}
			metricIDs = append(metricIDs, b.add("Metric", props))
		}
		if len(metricIDs) > 0 {
			rootChildren = append(rootChildren, b.addRow(metricIDs))
		}
	}
	if len(rawSections) > 0 {
		secNode := buildDashboardSections(b, rawSections, boolArg(args, "tabs"))
		if secNode != "" {
			rootChildren = append(rootChildren, secNode)
		}
	}
	if rawActions, ok := args["actions"].([]any); ok {
		if rowID, hasRow := buildActionButtonsRow(b, rawActions); hasRow {
			rootChildren = append(rootChildren, rowID)
		}
	}
	rootID := b.addColumn(rootChildren)
	summary := cmp.Or(strArg(args, "summary"), fmt.Sprintf("%s (%d metrics, %d sections)", title, len(rawMetrics), len(rawSections)))
	return b.buildSurface(rootID, title, summary)
}

func buildDashboardSectionBody(b *uiGraphBuilder, sec map[string]any) string {
	var bodyChildren []string
	if badges, ok := sec["badges"].([]any); ok && len(badges) > 0 {
		if row := buildBadgeRow(b, badges); row != "" {
			bodyChildren = append(bodyChildren, row)
		}
	}
	if md := firstNonEmptyString(sec, "markdown", "text", "body"); md != "" {
		bodyChildren = append(bodyChildren, b.add("Text", map[string]any{"text": md, "markdown": true}))
	}
	if items, ok := sec["items"]; ok && items != nil {
		bodyChildren = append(bodyChildren, b.add("KeyValue", map[string]any{"items": items}))
	}
	if tbl, ok := sec["table"].(map[string]any); ok {
		if cols, ok := tbl["columns"].([]any); ok && len(cols) > 0 {
			rows, _ := tbl["rows"].([]any)
			if rows == nil {
				rows = []any{}
			}
			bodyChildren = append(bodyChildren, b.add("Table", map[string]any{"columns": cols, "rows": rows}))
		}
	}
	if len(bodyChildren) == 0 {
		return ""
	}
	return b.addColumn(bodyChildren)
}

func buildBadgeRow(b *uiGraphBuilder, badges []any) string {
	var badgeIDs []string
	for _, rawBadge := range badges {
		switch bv := rawBadge.(type) {
		case string:
			badgeIDs = append(badgeIDs, b.add("Badge", map[string]any{"text": bv}))
		case map[string]any:
			badgeIDs = append(badgeIDs, b.add("Badge", map[string]any{
				"text": cmp.Or(strArg(bv, "text"), strArg(bv, "label")),
				"tone": strArg(bv, "tone"),
			}))
		}
	}
	if len(badgeIDs) == 0 {
		return ""
	}
	return b.addRow(badgeIDs)
}

func buildDashboardSections(b *uiGraphBuilder, rawSections []any, useTabs bool) string {
	type builtSec struct {
		title string
		tone  string
		body  string
	}
	var sections []builtSec
	for i, item := range rawSections {
		sec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		bodyID := buildDashboardSectionBody(b, sec)
		if bodyID == "" {
			continue
		}
		secTitle := cmp.Or(strArg(sec, "title"), fmt.Sprintf("Section %d", i+1))
		sections = append(sections, builtSec{title: secTitle, tone: strArg(sec, "tone"), body: bodyID})
	}
	if len(sections) == 0 {
		return ""
	}
	if useTabs && len(sections) >= 2 {
		tabItems := make([]any, 0, len(sections))
		for _, s := range sections {
			tabItems = append(tabItems, map[string]any{"title": s.title, "child": s.body})
		}
		return b.add("Tabs", map[string]any{"tabItems": tabItems})
	}
	cardIDs := make([]string, 0, len(sections))
	for _, s := range sections {
		cardIDs = append(cardIDs, b.addCard(s.title, s.tone, []string{s.body}))
	}
	if len(cardIDs) == 1 {
		return cardIDs[0]
	}
	return b.addColumn(cardIDs)
}
