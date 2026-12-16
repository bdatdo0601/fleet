package uidsl

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// SummarizeA2UISurface builds a concise plain-text summary of an A2UI surface's key components.
func SummarizeA2UISurface(data map[string]any) string {
	dm := A2UIDataModelMap(data)
	comps := A2UIComponentList(data)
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
		case "Chart":
			addPart(summarizeChart(c, dm))
		case "Callout":
			title := resolveA2UIString(c["title"], dm)
			if body := resolveA2UIString(c["text"], dm); body != "" {
				title += " — " + body
			}
			addPart(truncateText(title, 90))
		case "Accordion":
			addPart(summarizeAccordion(c, dm))
		case "CodeBlock":
			addPart(strings.TrimSpace(strArg(c, "language") + " code snippet"))
		case "Progress", "Metric":
			lbl := resolveA2UIString(c["label"], dm)
			val := resolveA2UIString(c["value"], dm)
			if val != "" {
				if kind == "Progress" {
					val += "%"
				}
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

func summarizeChart(c, dm map[string]any) string {
	title := resolveA2UIString(c["title"], dm)
	values, _ := catalogValue(c["values"], dm).([]any)
	if len(values) > 0 {
		title += ": " + formatA2UIScalar(values[len(values)-1]) + " (latest)"
	}
	return title
}

func summarizeAccordion(c, dm map[string]any) string {
	sections, _ := c["sections"].([]any)
	var titles []string
	for _, raw := range sections {
		section, _ := raw.(map[string]any)
		titles = append(titles, resolveA2UIString(section["title"], dm))
	}
	return truncateText(strings.Join(titles, ", "), 90)
}
