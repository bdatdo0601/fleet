package assistant

// Stage2TriageJSONSchema returns the JSON Schema definition constraining Stage 2 Triage LLM outputs.
func Stage2TriageJSONSchema(suggestRules bool) map[string]any {
	decProps := map[string]any{
		"digest_id":           map[string]any{"type": "string"},
		"action":              map[string]any{"type": "string", "enum": []string{"defer", "create_briefing", "update_briefing", "resolve_briefing", "research_briefing", "escalate_topic"}},
		"notify_mode":         map[string]any{"type": "string", "enum": []string{"silent", "notify", "urgent"}},
		"target_briefing_id":  map[string]any{"type": "string"},
		"absorb_briefing_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"bundle_key":          map[string]any{"type": "string"},
		"replace_facts":       map[string]any{"type": "boolean"},
		"keep_item_indices":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		"link_decision":       map[string]any{"type": "string", "enum": []string{"attach", "suggest", "new"}},
		"suggest_briefing_id": map[string]any{"type": "string"},
		"suggest_reason":      map[string]any{"type": "string"},
		"track_status":        map[string]any{"type": "string", "enum": []string{"active", "waiting", "blocked", "done", "failed"}},
		"track_status_line":   map[string]any{"type": "string"},
		"track_label":         map[string]any{"type": "string"},
		"channel":             map[string]any{"type": "string"},
		"matched_topic_id":    map[string]any{"type": "string"},
		"group_key":           map[string]any{"type": "string"},
		"group_label":         map[string]any{"type": "string"},
		"card": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"headline":    map[string]any{"type": "string"},
				"summary":     map[string]any{"type": "string"},
				"status_pill": map[string]any{"type": "string"},
				"next_step":   map[string]any{"type": "string"},
				"key_points":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"open_loops": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"ask":   map[string]any{"type": "string"},
							"owner": map[string]any{"type": "string"},
							"by":    map[string]any{"type": "string"},
						},
					},
				},
				"watch_condition": map[string]any{"type": "string"},
			},
		},
		"headline":         map[string]any{"type": "string"},
		"summary":          map[string]any{"type": "string"},
		"live_status":      map[string]any{"type": "string"},
		"suggested_action": map[string]any{"type": "string"},
		"urgency":          map[string]any{"type": "string", "enum": []string{"action", "fyi", "low"}},
		"priority_score":   map[string]any{"type": "integer"},
		"priority_reason":  map[string]any{"type": "string"},
		"facts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"open_loops": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ask":   map[string]any{"type": "string"},
					"owner": map[string]any{"type": "string"},
					"by":    map[string]any{"type": "string"},
				},
			},
		},
		"watch_condition":    map[string]any{"type": "string"},
		"next_check_minutes": map[string]any{"type": "integer"},
		"resolution_reason":  map[string]any{"type": "string"},
		"defer_minutes":      map[string]any{"type": "integer"},
		"wait_for":           map[string]any{"type": "string"},
		"on_timeout":         map[string]any{"type": "string", "enum": []string{"re_evaluate", "surface"}},
		"reason":             map[string]any{"type": "string"},
	}
	rootProps := map[string]any{
		"decisions": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":       "object",
				"properties": decProps,
				"required":   []string{"digest_id", "action"},
			},
		},
	}
	if suggestRules {
		rootProps["rule_suggestions"] = map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"digest_id":  map[string]any{"type": "string"},
					"name":       map[string]any{"type": "string"},
					"match_expr": map[string]any{"type": "string"},
					"action":     map[string]any{"type": "string"},
					"reason":     map[string]any{"type": "string"},
				},
				"required": []string{"name", "match_expr", "action"},
			},
		}
	}
	return map[string]any{
		"type":                 "object",
		"properties":           rootProps,
		"required":             []string{"decisions"},
		"additionalProperties": false,
	}
}
