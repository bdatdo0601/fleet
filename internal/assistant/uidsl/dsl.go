package uidsl

import (
	"cmp"
	"fmt"
	"maps"
	"strings"
)

type dslCompiler struct {
	b    *uiGraphBuilder
	vars map[string]any
}

type dslTabSpec struct {
	title any
	child string
}

// CompileUIDSL parses and compiles OpenUI-style compact DSL or A2UI Express source into a validated A2UI WidgetPayload.
func CompileUIDSL(dsl, title, summary string) (WidgetPayload, error) {
	trimmed := unwrapA2UIExpressTag(dsl)
	if trimmed == "" {
		return WidgetPayload{}, newErr("UI DSL source is empty")
	}
	toks, err := tokenizeUIDSL(trimmed)
	if err != nil {
		return WidgetPayload{}, err
	}
	stmts, err := (&dslParser{toks: toks}).parseProgram()
	if err != nil {
		return WidgetPayload{}, err
	}
	if len(stmts) == 0 {
		return WidgetPayload{}, newErr("UI DSL produced no statements")
	}
	c := &dslCompiler{
		b:    newUIGraphBuilder(),
		vars: map[string]any{},
	}
	var lastVal any
	for _, st := range stmts {
		val, eErr := c.eval(st.expr)
		if eErr != nil {
			return WidgetPayload{}, eErr
		}
		if st.assignPtr != "" {
			if st.assignPtr == "/" {
				if m, ok := val.(map[string]any); ok {
					maps.Copy(c.b.dataModel, m)
				}
			} else {
				setA2UIPointer(c.b.dataModel, st.assignPtr, val)
			}
			continue
		}
		if st.assign != "" {
			c.vars[st.assign] = val
		}
		lastVal = val
	}
	if rootVal, ok := c.vars["root"]; ok {
		lastVal = rootVal
	}
	rootID, ok := lastVal.(string)
	if !ok || strings.TrimSpace(rootID) == "" {
		return WidgetPayload{}, newErr("UI DSL root expression must resolve to a component")
	}
	return c.b.buildSurface(rootID, cmp.Or(title, "Interactive View"), summary)
}

func (c *dslCompiler) eval(expr dslExpr) (any, error) {
	switch e := expr.(type) {
	case dslLiteralExpr:
		return e.val, nil
	case dslIdentExpr:
		if v, ok := c.vars[e.name]; ok {
			return v, nil
		}
		return nil, newErr(fmt.Sprintf("undefined identifier %q in UI DSL", e.name))
	case dslPointerExpr:
		return map[string]any{"path": e.path}, nil
	case dslListExpr:
		out := make([]any, 0, len(e.items))
		for _, item := range e.items {
			v, err := c.eval(item)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case dslMapExpr:
		out := make(map[string]any, len(e.entries))
		for _, ent := range e.entries {
			v, err := c.eval(ent.val)
			if err != nil {
				return nil, err
			}
			out[ent.key] = v
		}
		return out, nil
	case dslCallExpr:
		return c.evalCall(e)
	default:
		return nil, newErr("unsupported UI DSL expression")
	}
}

func (c *dslCompiler) evalCall(call dslCallExpr) (any, error) {
	pos := make([]any, 0, len(call.pos))
	for _, arg := range call.pos {
		v, err := c.eval(arg)
		if err != nil {
			return nil, err
		}
		pos = append(pos, v)
	}
	named := make(map[string]any, len(call.named))
	for _, arg := range call.named {
		v, err := c.eval(arg.val)
		if err != nil {
			return nil, err
		}
		named[strings.ToLower(arg.key)] = v
	}
	key := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(call.name), "-", "_"))
	return c.buildComponent(key, pos, named)
}

func (c *dslCompiler) buildComponent(name string, pos []any, named map[string]any) (any, error) {
	if v, ok, err := c.buildExpressOrMediaComponent(name, pos, named); ok {
		return v, err
	}
	switch name {
	case "column", "row":
		return c.buildContainer(name, pos, named)
	case "card":
		return c.buildCard(pos, named)
	case "tab", "section":
		return c.buildTab(pos, named)
	case "tabs", "accordion":
		return c.buildSections(name, pos, named)
	case "chart", "progress", "callout", "codeblock", "code_block":
		return c.buildCatalogNode(name, pos, named), nil
	case "divider":
		return c.b.add("Divider", map[string]any{}), nil
	case "text":
		return c.buildText(pos, named), nil
	case "badge":
		return c.buildBadge(pos, named), nil
	case "metric":
		return c.buildMetric(pos, named), nil
	case "keyvalue", "key_value":
		return c.buildKeyValue(pos, named)
	case "table":
		return c.buildTable(pos, named)
	case "textfield", "text_field", "textarea", "text_area":
		return c.buildTextField(name, pos, named)
	case "select", "multiselect", "multi_select", "choicepicker", "choice_picker":
		return c.buildChoicePicker(name, pos, named)
	case "checkbox", "check_box":
		return c.buildCheckBox(pos, named)
	case "slider":
		return c.buildSlider(pos, named)
	case "dateinput", "date_input", "datetimeinput", "date_time_input":
		return c.buildDateInput(name, pos, named)
	case "button":
		return c.buildButton(pos, named)
	case "form":
		return c.buildForm(pos, named)
	default:
		return nil, newErr(fmt.Sprintf("unsupported UI DSL component %q", name))
	}
}

func dslPosOrNamed(pos []any, idx int, named map[string]any, keys ...string) any {
	if idx >= 0 && idx < len(pos) {
		return pos[idx]
	}
	for _, k := range keys {
		if v, ok := named[k]; ok {
			return v
		}
	}
	return nil
}

func dslStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

func dslChildList(raw any) ([]string, error) {
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, newErr("empty child component ID in UI DSL")
		}
		return []string{v}, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, newErr("children list must contain component expressions")
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, newErr("expected component or list of components in UI DSL")
	}
}

func (c *dslCompiler) buildContainer(name string, pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "children")
	if raw == nil && len(pos) > 1 {
		raw = pos
	}
	children, err := dslChildList(raw)
	if err != nil {
		return "", err
	}
	if name == "row" {
		return c.b.addRow(children), nil
	}
	return c.b.addColumn(children), nil
}

func (c *dslCompiler) buildCard(pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "children", "child")
	if raw == nil {
		return "", newErr("Card requires child components")
	}
	children, err := dslChildList(raw)
	if err != nil {
		return "", err
	}
	return c.b.addCard(dslStr(named["title"]), dslStr(named["tone"]), children), nil
}

func (c *dslCompiler) buildTab(pos []any, named map[string]any) (dslTabSpec, error) {
	tabTitle := dslBoundOrStr(dslPosOrNamed(pos, 0, named, "title", "label"))
	rawChild := dslPosOrNamed(pos, 1, named, "child", "children")
	if tabTitle == "" || rawChild == nil {
		return dslTabSpec{}, newErr("Tab or Section requires a title and child")
	}
	children, err := dslChildList(rawChild)
	if err != nil {
		return dslTabSpec{}, err
	}
	if len(children) == 0 {
		return dslTabSpec{}, newErr("Tab or Section requires a child")
	}
	childID := children[0]
	if len(children) > 1 {
		childID = c.b.addColumn(children)
	}
	return dslTabSpec{title: tabTitle, child: childID}, nil
}

func (c *dslCompiler) buildSections(name string, pos []any, named map[string]any) (string, error) {
	kind, key, itemName := "Tabs", "tabItems", "Tab"
	raw := dslPosOrNamed(pos, 0, named, "tabs", "tabitems")
	if name == "accordion" {
		kind, key, itemName = "Accordion", "sections", "Section"
		raw = dslPosOrNamed(pos, 0, named, "sections")
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return "", newErr(kind + " requires a non-empty list of " + itemName + "(...)")
	}
	items := make([]any, 0, len(list))
	for _, item := range list {
		tab, ok := item.(dslTabSpec)
		if !ok {
			return "", newErr(kind + " items must be created with " + itemName + "(title, child)")
		}
		items = append(items, map[string]any{"title": tab.title, "child": tab.child})
	}
	return c.b.add(kind, map[string]any{key: items}), nil
}

func (c *dslCompiler) buildKeyValue(pos []any, named map[string]any) (string, error) {
	items := dslPosOrNamed(pos, 0, named, "items")
	if items == nil {
		return "", newErr("KeyValue requires items")
	}
	return c.b.add("KeyValue", map[string]any{"items": items}), nil
}

func (c *dslCompiler) buildTable(pos []any, named map[string]any) (string, error) {
	cols, ok := dslPosOrNamed(pos, 0, named, "columns").([]any)
	if !ok || len(cols) == 0 {
		return "", newErr("Table requires non-empty columns")
	}
	rows, _ := dslPosOrNamed(pos, 1, named, "rows").([]any)
	if rows == nil {
		rows = []any{}
	}
	props := map[string]any{"columns": cols, "rows": rows}
	if act := dslStr(named["row_action"]); act != "" {
		props["rowAction"] = map[string]any{"prompt": act}
	}
	return c.b.add("Table", props), nil
}

func (c *dslCompiler) buildTextField(name string, pos []any, named map[string]any) (string, error) {
	field, ptr, err := c.resolveInputBinding(pos, named, "")
	if err != nil {
		return "", newErr(name + " requires a field name or value pointer")
	}
	variant := cmp.Or(dslStr(named["variant"]), "shortText")
	if name == "textarea" || name == "text_area" {
		variant = "longText"
	}
	props := map[string]any{
		"label":   cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "label")), field),
		"value":   map[string]any{"path": ptr},
		"variant": variant,
	}
	if ph := dslStr(named["placeholder"]); ph != "" {
		props["placeholder"] = ph
	}
	return c.b.add("TextField", props, field), nil
}

func (c *dslCompiler) buildChoicePicker(name string, pos []any, named map[string]any) (string, error) {
	multi := name == "multiselect" || name == "multi_select" || boolArg(named, "multiple")
	variant := "singleSelection"
	var fallback any = ""
	if multi {
		variant = "multipleSelection"
		fallback = []any{}
	}
	field, ptr, err := c.resolveInputBinding(pos, named, fallback)
	opts, ok := dslPosOrNamed(pos, 1, named, "options").([]any)
	if err != nil || !ok || len(opts) == 0 {
		return "", newErr(name + " requires field name (or value pointer) and non-empty options")
	}
	return c.b.add("ChoicePicker", map[string]any{
		"label":    cmp.Or(dslStr(dslPosOrNamed(pos, 2, named, "label")), field),
		"options":  opts,
		"value":    map[string]any{"path": ptr},
		"variant":  variant,
		"multiple": multi,
	}, field), nil
}

func (c *dslCompiler) buildCheckBox(pos []any, named map[string]any) (string, error) {
	field, ptr, err := c.resolveInputBinding(pos, named, false)
	if err != nil {
		return "", newErr("CheckBox requires a field name or value pointer")
	}
	return c.b.add("CheckBox", map[string]any{
		"label": cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "label")), field),
		"value": map[string]any{"path": ptr},
	}, field), nil
}

func (c *dslCompiler) buildSlider(pos []any, named map[string]any) (string, error) {
	minVal := numOrDefault(dslPosOrNamed(pos, 1, named, "min"), 0)
	maxVal := numOrDefault(dslPosOrNamed(pos, 2, named, "max"), 100)
	stepVal := numOrDefault(named["step"], 1)
	field, ptr, err := c.resolveInputBinding(pos, named, minVal)
	if err != nil {
		return "", newErr("Slider requires a field name or value pointer")
	}
	return c.b.add("Slider", map[string]any{
		"label": cmp.Or(dslStr(dslPosOrNamed(pos, 3, named, "label")), field),
		"value": map[string]any{"path": ptr},
		"min":   minVal,
		"max":   maxVal,
		"step":  stepVal,
	}, field), nil
}

func (c *dslCompiler) buildDateInput(name string, pos []any, named map[string]any) (string, error) {
	field, ptr, err := c.resolveInputBinding(pos, named, "")
	if err != nil {
		return "", newErr(name + " requires a field name or value pointer")
	}
	enableTime := strings.Contains(name, "datetime") || boolArg(named, "time") || boolArg(named, "enabletime")
	return c.b.add("DateTimeInput", map[string]any{
		"label":      cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "label")), field),
		"value":      map[string]any{"path": ptr},
		"enableDate": true,
		"enableTime": enableTime,
	}, field), nil
}

func (c *dslCompiler) buildForm(pos []any, named map[string]any) (string, error) {
	title := dslStr(dslPosOrNamed(pos, 0, named, "title"))
	rawFields := dslPosOrNamed(pos, 1, named, "fields", "children")
	if rawFields == nil {
		return "", newErr("Form requires field components")
	}
	children, err := dslChildList(rawFields)
	if err != nil {
		return "", err
	}
	collected := c.b.collectFields(children)
	actionName := cmp.Or(dslStr(named["action"]), "form_submit")
	submitLabel := cmp.Or(dslStr(named["submit"]), "Submit")
	submitID := c.b.add("Button", map[string]any{
		"label":   submitLabel,
		"variant": "primary",
		"action": map[string]any{
			"event": map[string]any{
				"name":    actionName,
				"context": bindFieldActionContext(collected),
			},
		},
	})
	btnRow := []string{submitID}
	if cancelLabel := dslStr(named["cancel"]); cancelLabel != "" {
		btnRow = append(btnRow, c.b.add("Button", map[string]any{
			"label":   cancelLabel,
			"variant": "ghost",
			"action":  map[string]any{"prompt": cancelLabel},
		}))
	}
	children = append(children, c.b.addRow(btnRow))
	return c.b.addCard(title, dslStr(named["tone"]), children), nil
}
