package assistant

import (
	"cmp"
	"encoding/json"
	"maps"
	"sort"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func buildActionDynamicOptions(act ComposerAction, actx actionExtractContext) map[string][]ComposerOption {
	props, _ := act.InputSchema["properties"].(map[string]any)
	out := make(map[string][]ComposerOption)
	for _, k := range schemaPropNames(act.InputSchema) {
		pm, _ := props[k].(map[string]any)
		if pm == nil {
			continue
		}
		src := strings.ToLower(strArg(pm, "x-options-source"))
		switch src {
		case "online_devices":
			opts := make([]ComposerOption, 0, len(actx.Fleet.OnlineDevices))
			for _, dev := range actx.Fleet.OnlineDevices {
				lbl := dev
				if actx.Fleet.LighthouseDevice != "" && strings.EqualFold(dev, actx.Fleet.LighthouseDevice) {
					lbl += " (lighthouse)"
				}
				opts = append(opts, ComposerOption{Label: lbl, Value: dev})
			}
			out[k] = opts
		case "tracked_repos":
			opts := make([]ComposerOption, 0, len(actx.Fleet.Repos))
			for _, r := range actx.Fleet.Repos {
				opts = append(opts, ComposerOption{Label: cmp.Or(r.Repo, r.Path), Value: r.Path})
			}
			out[k] = opts
		case "live_peers":
			opts := make([]ComposerOption, 0, len(actx.Fleet.Peers))
			for _, p := range actx.Fleet.Peers {
				lbl := "@" + cmp.Or(p.Handle, p.SessionID)
				if p.Device != "" {
					lbl += " · " + p.Device
				}
				opts = append(opts, ComposerOption{Label: lbl, Value: p.SessionID})
			}
			out[k] = opts
		case "ongoing_topics":
			opts := make([]ComposerOption, 0, len(actx.Ongoing))
			for _, t := range actx.Ongoing {
				lbl := "$" + t.Slug
				if t.Title != "" {
					lbl += " · " + truncateText(t.Title, 40)
				}
				opts = append(opts, ComposerOption{Label: lbl, Value: t.ID})
				if len(opts) >= 12 {
					break
				}
			}
			out[k] = opts
		}
	}
	return out
}

func buildActionFormSurface(
	act ComposerAction,
	args map[string]any,
	missing, valErrs []string,
	dynOpts map[string][]ComposerOption,
	note string,
) (WidgetPayload, error) {
	helper := strings.TrimSpace(note)
	if helper == "" && len(missing) > 0 {
		helper = "Provide missing field(s): " + strings.Join(missing, ", ")
	}
	if len(valErrs) > 0 {
		if helper != "" {
			helper += " — "
		}
		helper += strings.Join(valErrs, "; ")
	}

	if strings.TrimSpace(act.UIDSL) != "" {
		return buildHydratedUIDSLSurface(act, args, dynOpts, helper)
	}
	return buildSchemaAskFormSurface(act, args, dynOpts, helper)
}

func buildHydratedUIDSLSurface(
	act ComposerAction,
	args map[string]any,
	dynOpts map[string][]ComposerOption,
	helper string,
) (WidgetPayload, error) {
	compiled, err := uidsl.CompileUIDSL(act.UIDSL, act.Label, act.Description)
	if err != nil {
		return buildSchemaAskFormSurface(act, args, dynOpts, helper)
	}
	rawData, _ := compiled.Data.(map[string]any)
	data := cloneJSONObjectMap(rawData)
	dm := uidsl.A2UIDataModelMap(data)
	for k, v := range args {
		if !isEmptyArgValue(v) {
			dm[k] = v
		}
	}
	data["dataModel"] = dm

	comps := uidsl.A2UIComponentList(data)
	if len(dynOpts) > 0 {
		for _, c := range comps {
			kind := strArg(c, "component")
			if kind != "ChoicePicker" && kind != "Select" {
				continue
			}
			valMap, _ := c["value"].(map[string]any)
			path := strArg(valMap, "path")
			field := strings.TrimPrefix(path, "/")
			if opts := dynOpts[field]; len(opts) > 0 {
				c["options"] = composerOptionsToA2UI(opts)
			}
		}
	}
	if helper != "" {
		injectCalloutIntoA2UIData(data, comps, helper)
	}
	if normalized, nErr := uidsl.BuildRenderA2UIPayload(data); nErr == nil {
		return normalized, nil
	}
	return compiled, nil
}

func injectCalloutIntoA2UIData(data map[string]any, comps []map[string]any, helper string) {
	if helper == "" || len(comps) == 0 {
		return
	}
	calloutID := "action_notice"
	calloutComp := map[string]any{
		"id":        calloutID,
		"component": "Callout",
		"title":     "Confirm details",
		"text":      helper,
		"tone":      "info",
	}
	rootID := strArg(data, "root")
	for _, c := range comps {
		if strArg(c, "id") == rootID {
			if colID := strArg(c, "child"); colID != "" {
				for _, child := range comps {
					if strArg(child, "id") == colID {
						if ch, ok := child["children"].([]any); ok {
							child["children"] = append([]any{calloutID}, ch...)
							comps = append(comps, calloutComp)
							data["components"] = compsToAnySlice(comps)
							return
						}
					}
				}
			}
		}
	}
}

func compsToAnySlice(comps []map[string]any) []any {
	out := make([]any, len(comps))
	for i, c := range comps {
		out[i] = c
	}
	return out
}

func cloneJSONObjectMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return map[string]any{}
	}
	b, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		maps.Copy(out, src)
		return out
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func composerOptionsToA2UI(opts []ComposerOption) []any {
	out := make([]any, 0, len(opts))
	for _, o := range opts {
		out = append(out, map[string]any{
			"label": cmp.Or(o.Label, o.Value),
			"value": o.Value,
		})
	}
	return out
}

func buildSchemaAskFormSurface(
	act ComposerAction,
	args map[string]any,
	dynOpts map[string][]ComposerOption,
	helper string,
) (WidgetPayload, error) {
	props, _ := act.InputSchema["properties"].(map[string]any)
	reqSet := schemaRequiredSet(act.InputSchema)
	names := schemaPropNames(act.InputSchema)
	sort.SliceStable(names, func(i, j int) bool {
		ri, rj := reqSet[names[i]], reqSet[names[j]]
		if ri != rj {
			return ri
		}
		return names[i] < names[j]
	})

	var fields []any
	for _, k := range names {
		if k == "channel_id" || k == "focused_topic_id" {
			continue
		}
		pm, _ := props[k].(map[string]any)
		if pm == nil {
			continue
		}
		field := schemaPropertyToAskFormField(k, pm, reqSet[k], args[k], dynOpts[k])
		if field != nil {
			fields = append(fields, field)
		}
	}

	if len(fields) == 0 {
		// Confirmation-only surface for zero-arg actions requiring confirmation.
		desc := cmp.Or(helper, act.Description, act.Trigger, "Confirm running "+act.Label)
		return uidsl.BuildRenderA2UIPayload(map[string]any{
			"title":   act.Label,
			"summary": desc,
			"root":    "confirm_card",
			"components": []any{
				map[string]any{"id": "confirm_card", "component": "Card", "child": "confirm_col"},
				map[string]any{"id": "confirm_col", "component": "Column", "children": []any{"confirm_txt", "confirm_btn"}},
				map[string]any{"id": "confirm_txt", "component": "Text", "text": desc},
				map[string]any{
					"id":        "confirm_btn",
					"component": "Button",
					"label":     "Run " + act.Label,
					"variant":   "primary",
					"action":    map[string]any{"event": map[string]any{"name": "submit_action", "context": map[string]any{}}},
				},
			},
			"dataModel": map[string]any{},
		})
	}

	formArgs := map[string]any{
		"title":        act.Label,
		"fields":       fields,
		"action_name":  "submit_action",
		"submit_label": cmp.Or(act.Label, "Submit"),
	}
	if helper != "" {
		formArgs["description"] = helper
	} else if act.Description != "" {
		formArgs["description"] = act.Description
	}
	return uidsl.BuildAskFormPayload(formArgs)
}

func schemaPropertyToAskFormField(
	name string,
	pm map[string]any,
	required bool,
	currentVal any,
	dynOpts []ComposerOption,
) map[string]any {
	label := cmp.Or(strArg(pm, "title"), strings.ReplaceAll(name, "_", " "))
	if required {
		label += " *"
	}
	typ := strings.ToLower(strArg(pm, "type"))
	fmtStr := strings.ToLower(strArg(pm, "format"))
	field := map[string]any{
		"name":  name,
		"label": label,
	}
	if !isEmptyArgValue(currentVal) {
		field["default"] = currentVal
	} else if defVal, hasDef := pm["default"]; hasDef {
		field["default"] = defVal
	}

	var opts []ComposerOption
	if len(dynOpts) > 0 {
		opts = dynOpts
	} else {
		for _, ev := range schemaEnumValues(pm) {
			opts = append(opts, ComposerOption{Label: ev, Value: ev})
		}
	}

	switch {
	case len(opts) > 0:
		if len(opts) <= 5 {
			field["type"] = "choice"
		} else {
			field["type"] = "select"
		}
		field["options"] = composerOptionsToA2UI(opts)
	case typ == "boolean":
		field["type"] = "checkbox"
	case typ == "integer" || typ == "number":
		field["type"] = "number"
	case fmtStr == "date-time" || fmtStr == "datetime":
		field["type"] = "datetime"
	case fmtStr == "date":
		field["type"] = "date"
	case fmtStr == "textarea":
		field["type"] = "textarea"
	default:
		field["type"] = "text"
	}
	return field
}
