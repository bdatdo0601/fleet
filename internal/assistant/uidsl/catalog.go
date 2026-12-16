package uidsl

import (
	"fmt"
	"math"
	"strings"
)

func (c *dslCompiler) buildCatalogNode(name string, pos []any, named map[string]any) string {
	kind, _ := normalizeA2UIComponentName(name)
	var keys []string
	switch kind {
	case "Chart":
		keys = []string{"title", "values", "variant", "labels", "tone"}
	case "Progress":
		keys = []string{"label", "value", "tone"}
	case "Callout":
		keys = []string{"title", "text", "tone"}
	case "CodeBlock":
		keys = []string{"code", "language"}
	}
	props := map[string]any{}
	for idx, key := range keys {
		if value := dslPosOrNamed(pos, idx, named, key); value != nil {
			props[key] = value
		}
	}
	return c.b.add(kind, props)
}

// Resolve typed data without stringifying numeric values or arrays.
func catalogValue(raw any, dm map[string]any) any {
	var path string
	switch v := raw.(type) {
	case map[string]any:
		path = strArg(v, "path")
	case string:
		path, _ = extractDynamicPointerString(strings.TrimSpace(v))
	}
	if path == "" {
		return raw
	}
	v, _ := resolveA2UIPointer(dm, path)
	return v
}

func catalogText(raw any, dm map[string]any) bool {
	text, ok := catalogValue(raw, dm).(string)
	return ok && strings.TrimSpace(text) != ""
}

func validateCatalogComponent(comp, dm map[string]any) error {
	kind := strArg(comp, "component")
	invalid := func(reason string) error {
		return newErr(fmt.Sprintf("a2ui %s %q %s", kind, comp["id"], reason))
	}
	switch kind {
	case "Chart":
		if err := validateChart(comp, dm, invalid); err != nil {
			return err
		}
	case "Progress":
		n := numOrDefault(catalogValue(comp["value"], dm), math.NaN())
		if !catalogText(comp["label"], dm) || math.IsNaN(n) || n < 0 || n > 100 {
			return invalid("requires a label and a numeric value from 0 to 100")
		}
	case "Callout":
		if !catalogText(comp["title"], dm) || !catalogText(comp["text"], dm) {
			return invalid("requires a title and text")
		}
	case "Accordion":
		return validateAccordion(comp, dm, invalid)
	case "CodeBlock":
		// Code is literal, including template braces. Only an explicit path object binds it.
		code := comp["code"]
		if _, ok := code.(map[string]any); ok {
			code = catalogValue(code, dm)
		}
		if s, ok := code.(string); !ok || strings.TrimSpace(s) == "" {
			return invalid("requires non-empty code")
		}
		if lang, ok := comp["language"]; ok {
			if _, ok := lang.(string); !ok {
				return invalid("language must be a string")
			}
		}
		return nil
	default:
		return nil
	}
	if raw, ok := comp["tone"]; ok {
		switch catalogValue(raw, dm) {
		case "ok", "info", "warn", "danger", "neutral":
		default:
			return invalid("tone must be ok, info, warn, danger or neutral")
		}
	}
	return nil
}

func validateChart(comp, dm map[string]any, invalid func(string) error) error {
	if !catalogText(comp["title"], dm) {
		return invalid("requires a title")
	}
	if _, ok := comp["variant"]; !ok {
		comp["variant"] = "bar"
	}
	switch comp["variant"] {
	case "bar", "line", "sparkline":
	default:
		return invalid("variant must be bar, line or sparkline")
	}
	values, _ := catalogValue(comp["values"], dm).([]any)
	if len(values) == 0 || len(values) > 120 {
		return invalid("requires 1 to 120 values")
	}
	for _, v := range values {
		n := numOrDefault(v, math.NaN())
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return invalid("values must be finite numbers")
		}
	}
	if raw, ok := comp["labels"]; ok {
		labels, _ := catalogValue(raw, dm).([]any)
		if len(labels) != len(values) {
			return invalid("labels must match the number of values")
		}
		for _, v := range labels {
			if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" {
				return invalid("labels must be non-empty strings")
			}
		}
	}

	return nil
}

func validateAccordion(comp, dm map[string]any, invalid func(string) error) error {
	sections, _ := comp["sections"].([]any)
	if len(sections) == 0 {
		return invalid("requires non-empty sections")
	}
	for _, item := range sections {
		section, _ := item.(map[string]any)
		child := strArg(section, "child")
		if !catalogText(section["title"], dm) || child == "" || section["child"] != child {
			return invalid("sections require a title and child ID")
		}
	}
	return nil
}
