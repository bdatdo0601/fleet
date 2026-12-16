package uidsl

import (
	"cmp"
	"strings"
)

func unwrapA2UIExpressTag(src string) string {
	trimmed := strings.TrimSpace(src)
	if len(trimmed) < len("<a2ui></a2ui>") {
		return trimmed
	}
	if strings.EqualFold(trimmed[:6], "<a2ui>") && strings.EqualFold(trimmed[len(trimmed)-7:], "</a2ui>") {
		return strings.TrimSpace(trimmed[6 : len(trimmed)-7])
	}
	return trimmed
}

func isDSLPointerChar(ch byte) bool {
	return isDSLIdentCont(ch) || ch == '/' || ch == '~' || ch == '.'
}

func scanDSLPointer(src string, i, line int) (dslToken, int, int, bool, error) {
	j := i + 2
	for j < len(src) {
		if src[j] == '/' && j+1 < len(src) && src[j+1] == '/' {
			break
		}
		if !isDSLPointerChar(src[j]) {
			break
		}
		j++
	}
	return dslToken{kind: dslTokPointer, val: src[i+1 : j], line: line}, j, line, true, nil
}

func dslBoundPath(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	p := strArg(m, "path")
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}

func dslBoundOrStr(v any) any {
	if _, ok := dslBoundPath(v); ok {
		return v
	}
	return dslStr(v)
}

func (c *dslCompiler) buildExpressOrMediaComponent(name string, pos []any, named map[string]any) (any, bool, error) {
	switch name {
	case "list":
		v, err := c.buildList(pos, named)
		return v, true, err
	case "icon":
		v, err := c.buildIcon(pos, named)
		return v, true, err
	case "image":
		v, err := c.buildImage(pos, named)
		return v, true, err
	case "event":
		v, err := c.buildEvent(pos, named)
		return v, true, err
	default:
		return nil, false, nil
	}
}

func (c *dslCompiler) buildList(pos []any, named map[string]any) (string, error) {
	if tmplMap, ok := named["children"].(map[string]any); ok {
		cid := firstNonEmptyString(tmplMap, "componentId", "component_id")
		path := firstNonEmptyString(tmplMap, "path", "dataBinding")
		if cid == "" || path == "" {
			return "", newErr("List template children requires componentId and path")
		}
		return c.b.add("List", map[string]any{"children": map[string]any{"componentId": cid, "path": path}}), nil
	}
	rawPath := dslPosOrNamed(pos, 1, named, "path", "databinding", "data_binding")
	if rawPath != nil {
		path, ok := dslBoundPath(rawPath)
		if !ok {
			if s := dslStr(rawPath); strings.HasPrefix(s, "/") {
				path = s
				ok = true
			}
		}
		if ok {
			cid := dslStr(dslPosOrNamed(pos, 0, named, "componentid", "component_id", "template", "child", "children"))
			if !c.b.hasComponent(cid) {
				return "", newErr("List template requires a valid child component")
			}
			return c.b.add("List", map[string]any{"children": map[string]any{"componentId": cid, "path": path}}), nil
		}
	}
	raw := dslPosOrNamed(pos, 0, named, "children")
	if raw == nil && len(pos) > 1 {
		raw = pos
	}
	children, err := dslChildList(raw)
	if err != nil {
		return "", err
	}
	return c.b.add("List", map[string]any{"children": stringSliceToAny(children)}), nil
}

func (c *dslCompiler) buildIcon(pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "name", "icon")
	name := dslBoundOrStr(raw)
	if _, isPtr := dslBoundPath(name); !isPtr && dslStr(name) == "" {
		return "", newErr("Icon requires a name")
	}
	return c.b.add("Icon", map[string]any{"name": name}), nil
}

func (c *dslCompiler) buildImage(pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "url", "src")
	url := dslBoundOrStr(raw)
	if _, isPtr := dslBoundPath(url); !isPtr && dslStr(url) == "" {
		return "", newErr("Image requires a url")
	}
	props := map[string]any{"url": url}
	if altRaw := dslPosOrNamed(pos, 1, named, "alt"); altRaw != nil {
		alt := dslBoundOrStr(altRaw)
		if _, isPtr := dslBoundPath(alt); isPtr || dslStr(alt) != "" {
			props["alt"] = alt
		}
	}
	return c.b.add("Image", props), nil
}

func (c *dslCompiler) resolveInputBinding(pos []any, named map[string]any, fallback any) (fieldSlug, path string, err error) {
	if ptr, ok := dslBoundPath(named["value"]); ok {
		fieldSlug = normalizeFieldSlug(cmp.Or(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")), strings.TrimPrefix(ptr, "/")))
		c.setPointerDefault(ptr, named["default"], fallback)
		return fieldSlug, ptr, nil
	}
	if len(pos) > 0 {
		if ptr, ok := dslBoundPath(pos[0]); ok {
			fieldSlug = normalizeFieldSlug(cmp.Or(dslStr(named["name"]), dslStr(named["id"]), strings.TrimPrefix(ptr, "/")))
			c.setPointerDefault(ptr, named["default"], fallback)
			return fieldSlug, ptr, nil
		}
	}
	fieldSlug = normalizeFieldSlug(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")))
	if fieldSlug == "" {
		return "", "", newErr("missing field name")
	}
	setFieldDefault(c.b.dataModel, fieldSlug, named["default"], fallback)
	return fieldSlug, "/" + fieldSlug, nil
}

func (c *dslCompiler) setPointerDefault(ptr string, rawDefault, fallback any) {
	if rawDefault != nil {
		setA2UIPointer(c.b.dataModel, ptr, rawDefault)
		return
	}
	if _, exists := resolveA2UIPointer(c.b.dataModel, ptr); !exists {
		setA2UIPointer(c.b.dataModel, ptr, fallback)
	}
}

func (c *dslCompiler) buildEvent(pos []any, named map[string]any) (map[string]any, error) {
	evName := dslStr(dslPosOrNamed(pos, 0, named, "name"))
	if evName == "" {
		return nil, newErr("Event requires an event name")
	}
	evObj := map[string]any{"name": evName}
	if ctxMap, ok := dslPosOrNamed(pos, 1, named, "context", "payload", "data").(map[string]any); ok && len(ctxMap) > 0 {
		evObj["context"] = ctxMap
	}
	return map[string]any{"event": evObj}, nil
}

func (c *dslCompiler) buildButton(pos []any, named map[string]any) (string, error) {
	props := map[string]any{
		"variant": cmp.Or(dslStr(named["variant"]), "secondary"),
	}
	if childID := c.resolveButtonChild(pos, named); childID != "" {
		props["child"] = childID
		props["action"] = c.resolveButtonAction(pos, named, "")
		return c.b.add("Button", props), nil
	}
	rawLabel := dslPosOrNamed(pos, 0, named, "label", "text")
	if _, isPtr := dslBoundPath(rawLabel); isPtr {
		props["label"] = rawLabel
		props["action"] = c.resolveButtonAction(pos, named, "")
		return c.b.add("Button", props), nil
	}
	label := dslStr(rawLabel)
	if label == "" {
		return "", newErr("Button requires a label or child component")
	}
	props["label"] = label
	props["action"] = c.resolveButtonAction(pos, named, label)
	return c.b.add("Button", props), nil
}

func (c *dslCompiler) resolveButtonChild(pos []any, named map[string]any) string {
	if rawChild, ok := named["child"]; ok {
		if cid, ok := rawChild.(string); ok && c.b.hasComponent(cid) {
			return cid
		}
		return ""
	}
	if len(pos) > 0 {
		if cid, ok := pos[0].(string); ok && c.b.hasComponent(cid) {
			return cid
		}
	}
	return ""
}

func (c *dslCompiler) resolveButtonAction(pos []any, named map[string]any, fallbackLabel string) map[string]any {
	if actMap, ok := named["action"].(map[string]any); ok && len(actMap) > 0 {
		return actMap
	}
	var fields []string
	if rawFields, ok := named["fields"].([]any); ok {
		for _, item := range rawFields {
			if s := normalizeFieldSlug(dslStr(item)); s != "" {
				fields = append(fields, s)
			}
		}
	}
	if len(fields) > 0 {
		actName := cmp.Or(dslStr(named["action"]), "submit")
		return map[string]any{
			"event": map[string]any{
				"name":    actName,
				"context": bindFieldActionContext(fields),
			},
		}
	}
	if act := dslStr(named["action"]); act != "" {
		return map[string]any{"event": map[string]any{"name": act}}
	}
	promptRaw := dslPosOrNamed(pos, 1, named, "prompt")
	if _, isPtr := dslBoundPath(promptRaw); isPtr {
		return map[string]any{"prompt": promptRaw}
	}
	return map[string]any{"prompt": cmp.Or(dslStr(promptRaw), fallbackLabel)}
}

func (c *dslCompiler) buildText(pos []any, named map[string]any) string {
	txt := dslBoundOrStr(dslPosOrNamed(pos, 0, named, "text"))
	props := map[string]any{"text": txt}
	if v := dslStr(dslPosOrNamed(pos, 1, named, "variant", "usagehint")); v != "" {
		props["variant"] = v
	}
	if md, ok := named["markdown"].(bool); ok {
		props["markdown"] = md
	}
	return c.b.add("Text", props)
}

func (c *dslCompiler) buildBadge(pos []any, named map[string]any) string {
	txt := dslBoundOrStr(dslPosOrNamed(pos, 0, named, "text", "label"))
	props := map[string]any{"text": txt}
	if tone := dslStr(dslPosOrNamed(pos, 1, named, "tone")); tone != "" {
		props["tone"] = tone
	}
	return c.b.add("Badge", props)
}

func (c *dslCompiler) buildMetric(pos []any, named map[string]any) string {
	val := dslPosOrNamed(pos, 1, named, "value")
	if val == nil {
		val = ""
	}
	props := map[string]any{
		"label": dslBoundOrStr(dslPosOrNamed(pos, 0, named, "label")),
		"value": val,
	}
	if deltaRaw := dslPosOrNamed(pos, 2, named, "delta"); deltaRaw != nil {
		if _, isPtr := dslBoundPath(deltaRaw); isPtr {
			props["delta"] = deltaRaw
		} else if delta := dslStr(deltaRaw); delta != "" {
			props["delta"] = delta
		}
	}
	if tone := dslStr(dslPosOrNamed(pos, 3, named, "tone")); tone != "" {
		props["tone"] = tone
	}
	return c.b.add("Metric", props)
}
