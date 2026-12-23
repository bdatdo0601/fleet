package assistant

import (
	"slices"
)

func fleetToolSpecs() []ToolSpec {
	return slices.Concat(fleetAgentToolSpecs(), fleetOpsToolSpecs(), fleetKnowledgeAndUIToolSpecs(), runtimeV2ToolSpecs())
}

func memoryRecallToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("fleet_memory_search", "Search shared cross-device Fleet graph memories (hybrid BM25 + vector + 1-hop graph expansion).", schemaObj(map[string]any{
			"query": strProp("Search keywords"), "scope": strProp("global, assistant, repo:<name>, device:<name>, wiki:agent, or all"),
			"kind": strProp("preference|constraint|decision|procedure|project|commitment|person|resource"), "limit": intProp("Max results"),
		})),
		makeToolSpec("fleet_memory_get", "Read full body, graph links, evidence, and usage receipts of one Fleet memory node.", schemaObj(map[string]any{
			"scope": strProp("Memory scope"), "key": strProp("Memory key"),
		}, "scope", "key")),
		makeToolSpec("fleet_memory_set", "Save or update a shared cross-device Fleet memory node directly (zero approval).", schemaObj(map[string]any{
			"scope": strProp("Target scope (global, assistant, channel:<name>, project:<name>, repo:<name>, device:<name>)"), "key": strProp("Slug key"),
			"kind":    strProp("preference|constraint|decision|procedure|project|commitment|person"),
			"summary": strProp("Concise 1-line summary"), "body": strProp("Full markdown body"),
		}, "scope", "key", "body")),
		makeToolSpec("fleet_memory_link", "Create a typed directed edge between two Fleet memory nodes.", schemaObj(map[string]any{
			"src_scope": strProp("Source memory scope"), "src_key": strProp("Source memory key"),
			"rel":       strProp("supersedes|overrides|derived_from|requires|supports|contradicts|references|part_of"),
			"dst_scope": strProp("Target memory scope"), "dst_key": strProp("Target memory key"),
			"reason": strProp("Short reason for link"),
		}, "src_scope", "src_key", "rel", "dst_key")),
		makeToolSpec("fleet_memory_feedback", "Record helpful or corrected (MeaCulpa) feedback on a memory node to reinforce or decay it.", schemaObj(map[string]any{
			"scope": strProp("Memory scope"), "key": strProp("Memory key"),
			"outcome": strProp("helpful or corrected"), "note": strProp("Optional context"),
		}, "scope", "key", "outcome")),
		makeToolSpec("fleet_memory_graph", "Inspect a subgraph neighborhood and pinned contradictions in Fleet memory.", schemaObj(map[string]any{
			"scope": strProp("Optional scope filter"), "kind": strProp("Optional kind filter"), "rel": strProp("Optional edge relation filter"),
			"center_scope": strProp("Optional center node scope"), "center_key": strProp("Optional center node key"),
			"max_hops": intProp("Neighborhood hops (1-3, default 2)"), "limit": intProp("Max nodes"),
		})),
		makeToolSpec("topic_recall", "Search or expand verbatim transcript history across topics (excluding incognito topics) with monotonic watermarks.", schemaObj(map[string]any{
			"mode":             strProp("search (default) or context"),
			"query":            strProp("FTS5 search query (required for search mode)"),
			"channel_id":       strProp("Optional channel filter for search mode"),
			"topic_id":         strProp("Topic ID filter (required for context mode)"),
			"anchor_msg_id":    intProp("Anchor message ID for context expansion"),
			"through_msg_id":   intProp("Monotonic watermark message ID"),
			"include_archived": boolProp("Include archived topics in search (default true)"),
			"before":           intProp("Messages before anchor (default 4, max 20)"),
			"after":            intProp("Messages after anchor (default 4, max 20)"),
			"limit":            intProp("Max search hits (default 12, max 40)"),
		})),
		makeToolSpec("memory_remember", "Enqueue an explicit durable memory extraction pass for the active non-incognito topic.", schemaObj(map[string]any{
			"instruction": strProp("What durable fact, preference, or commitment to extract"),
		}, "instruction")),
		makeToolSpec("memory_suppress", "Suppress a stale or incorrect memory record while preserving its audit trail.", schemaObj(map[string]any{
			"scope":             strProp("Memory scope"),
			"key":               strProp("Memory key"),
			"expected_revision": intProp("Optional expected revision for CAS check"),
			"reason":            strProp("Why the memory is being suppressed"),
		}, "scope", "key")),
		makeToolSpec("memory_evidence", "List or attach verified transcript/source evidence spans for a memory record.", schemaObj(map[string]any{
			"mode":        strProp("list (default) or add"),
			"scope":       strProp("Memory scope"),
			"key":         strProp("Memory key"),
			"source_kind": strProp("assistant_topic | agent_session | vault_file | manual"),
			"channel_id":  strProp("Source channel ID"),
			"topic_id":    strProp("Source topic ID"),
			"session_id":  strProp("Source session ID"),
			"after_seq":   intProp("Start message/sequence ID"),
			"through_seq": intProp("End message/sequence ID"),
			"excerpt":     strProp("Short verified excerpt"),
			"limit":       intProp("Max evidence items to list"),
		}, "scope", "key")),
	}
}

func fleetAgentToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("fleet_providers", "List connected Fleet node daemons (`fleet node`), their online status, and static/runtime provider capability profiles (`agy:app`, `codex:rex`, `claude:rex`, `tmux`). Use this before spawning or following up to choose the best provider/backend.", schemaObj(map[string]any{})),
		makeToolSpec("fleet_list_agents", "List active Fleet AI agent sessions across Macs with their state (working, waiting_permission, waiting_question, waiting_process, idle, closed), effective_capabilities (including remote_approve and live_stream), live_progress (rolling JIT mid-turn summary), git_diff_stat, and last_digest.", schemaObj(map[string]any{
			"device": strProp("Optional device filter"), "repo": strProp("Optional repo filter"),
			"harness": strProp("Optional provider filter (agy, claude, codex)"), "state": strProp("Optional state filter (working, waiting, waiting_process, idle, closed)"),
			"include_stale": boolProp("Include recently closed sessions"),
		})),
		makeToolSpec("fleet_inspect_agent", "Inspect one Fleet agent session's status, effective_capabilities, live_progress, last_digest, artifact manifest, shared notes, and recent filtered events. Call fleet_session_artifacts or fleet_agent_transcript when you need full plan/diff/transcript bodies.", schemaObj(map[string]any{
			"agent_id": strProp("Session name, device/name, title, or session_id"),
		}, "agent_id")),
		makeToolSpec("fleet_session_events", "Read filtered ACP v2-shaped telemetry events for a session (state_update, turn_digest, plan_update, artifact_update, diff_summary, tool_error, note_update) without raw tool-call noise.", schemaObj(map[string]any{
			"agent_id": strProp("Session name, device/name, title, or session_id"),
			"kinds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional event kind filter"},
			"limit":    intProp("Maximum events to return (default 30)"),
		}, "agent_id")),
		makeToolSpec("fleet_session_artifacts", "List or read a session's indexed artifacts (Agy brain plans/walkthroughs, Claude plans, live git diff, or transcript) directly over the node WebSocket without waking the session.", schemaObj(map[string]any{
			"agent_id":   strProp("Session name, device/name, title, or session_id"),
			"kind":       strProp("Read mode: omit to list manifest; or pass artifact, git_diff, or transcript"),
			"path":       strProp("Artifact path from manifest when kind=artifact"),
			"final_only": boolProp("When kind=transcript, return only the final assistant response"),
			"last_n":     intProp("When kind=transcript, return last N entries"),
			"max_chars":  intProp("Character budget when reading content"),
		}, "agent_id")),
		makeToolSpec("fleet_session_note", "Read or append lightweight shared notes on a session (does not wake the session; visible to peers, assistant, and Web UI).", schemaObj(map[string]any{
			"agent_id": strProp("Session name, device/name, title, or session_id"),
			"action":   strProp("list or add (default list, or add when body is provided)"),
			"body":     strProp("Markdown note body to append"),
			"limit":    intProp("Max notes to return when listing"),
		}, "agent_id")),
		makeToolSpec("fleet_agent_transcript", "Fetch the full untruncated transcript (or full final assistant response) for a Fleet agent session over the node WebSocket. Ground-truth source when verifying whether a session has completed or produced a final report; use final_only=true to retrieve a long final report without tool-call noise.", schemaObj(map[string]any{
			"agent_id":   strProp("Session name, device/name, title, or session_id"),
			"final_only": boolProp("Return only the complete untruncated final assistant response"),
			"last_n":     intProp("Return only the last N transcript entries"),
			"offset":     intProp("Starting item index for pagination (0-based)"),
			"limit":      intProp("Maximum number of entries to return"),
			"roles":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional role filter (user, assistant, tool)"},
			"max_chars":  intProp("Total character budget (default 48000, max 512000)"),
		}, "agent_id")),
		makeToolSpec("fleet_follow_up", "Send a capability-checked follow-up prompt to a live Fleet agent session (wakes idle sessions, queues on busy sessions, or steers active Codex app-server turns; fails fast with a typed CapabilityError if the session is blocked, closed, or its runtime mechanism is unavailable).", schemaObj(map[string]any{
			"to":      strProp("Target session name, device/name, title, or session_id"),
			"message": strProp("Follow-up prompt text"),
			"mode":    strProp("wake_idle (default), queue_next, or steer"),
		}, "to", "message")),
		makeToolSpec("fleet_respond_agent", "Approve, deny, cancel, or answer a pending permission or question on a waiting Fleet agent session (capability-checked and parallel-safe). Low-risk read/test/lint/build approvals on trusted Macs execute immediately; higher-risk writes/pushes/session grants/questions require HITL approval.", schemaObj(map[string]any{
			"agent_id":     strProp("Target session name, device/name, title, or session_id"),
			"decision":     strProp("approve | approve_session | deny | cancel | answer"),
			"action_id":    strProp("Optional pending_action.action_id to guard against stale replies"),
			"answer":       strProp("Answer text when decision=answer"),
			"option_index": intProp("1-based option index when selecting a numbered choice"),
			"reason":       strProp("Concise rationale for the decision or escalation"),
		}, "agent_id", "decision")),
		makeToolSpec("fleet_ask_agent", "Ask a live Fleet agent session a question (capability-checked) and wait for its next TurnDigest final assistant output.", schemaObj(map[string]any{
			"to": strProp("Target session name, device/name, or session_id"), "question": strProp("Question text"),
			"timeout_sec": intProp("Wait timeout in seconds (default 30)"),
		}, "to", "question")),
		makeToolSpec("fleet_watch_agent", "Subscribe, list, or delete an authoritative Fleet agent state watch that wakes this channel on transitions.", schemaObj(map[string]any{
			"action":   strProp("create, list, or delete (default create)"),
			"target":   strProp("Target session ID or device/name (required for create)"),
			"events":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "States to watch (defaults to events.proactive.agent_notify_states, initially [idle, waiting_permission, waiting_question]; explicit list overrides for this watch)"},
			"once":     boolProp("Automatically remove watch after firing once"),
			"watch_id": strProp("Watch ID or target to delete"),
		})),
		makeToolSpec("fleet_spawn_agent", "Spawn a Claude, Codex, or Antigravity session on an online Mac node (`fleet node`); spawned sessions automatically wake you on blockers, completion, or milestone notes (approval-gated). Check fleet_providers and fleet_list_agents first to reuse existing sessions or pick the best provider/backend (`auto`, `app`, `rex`, `tmux`). Never silently substitute a different device when the user explicitly named one that is not in fleet_providers — ask them to confirm first. Target workstation Macs (e.g. laptop, office) for software repo coding, PRs, or remote-Mac tasks. Target the lighthouse device for lighthouse host commands, installing/upgrading brew/uv/node/python packages, LaunchAgent/service fixes, or stdio MCP binary setup (defaults to agy, always requires explicit approval; read skill_read(\"lighthouse-self-config\") first). Do NOT spawn for assistant config/models (use assistant_config_update), MCP config (use mcp_configure), mounted lighthouse file reads/edits (use host_*), or user-space sandbox/document/data tasks (use sandbox_*).", schemaObj(map[string]any{
			"harness": strProp("agy | claude | codex (defaults to agy when targeting the lighthouse unless another harness is specified)"), "device": strProp("Optional target Mac (e.g. laptop, office)"),
			"backend":   strProp("Optional backend: auto (default), app (agy desktop), rex, or tmux"),
			"repo_path": strProp("Optional path (~/path, absolute path, or workspace subpath) for an existing repo; omit for standalone/new tasks unrelated to an existing repo so Fleet creates a dedicated folder ~/workspace/<session_name> on the target Mac (or uses ~ on the lighthouse) — never reuse an unrelated repo path"), "prompt": strProp("Task prompt for the spawned coding agent"),
			"name": strProp("Optional friendly session name (also used as the folder name under ~/workspace when repo_path is omitted)"), "model": strProp("Optional model"),
			"policy": strProp("Optional policy (auto|bypass|safe)"), "use_tmux": boolProp("Alias for backend=tmux"),
			"role": strProp("Optional agent role slug resolved from <repo>/.fleet/agents -> <repo>/.agents/agents -> Vault _agents"),
		}, "prompt")),
		makeToolSpec("fleet_kill_agent", "Terminate a Fleet coding agent session (approval-gated).", schemaObj(map[string]any{
			"session_id": strProp("Session ID or target session"),
		}, "session_id")),
	}
}

func fleetBriefingToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("fleet_briefing_list", "List live structured Briefing items (card_kind, attention_kind, workstream, goal_title, due_at, card_blocks, tracks) and active workstreams.", schemaObj(map[string]any{
			"workstream":     strProp("Optional workstream key filter"),
			"attention_kind": strProp("Optional filter: needs_you | upcoming | in_progress | waiting_other | fyi | low"),
			"card_kind":      strProp("Optional card_kind filter"),
			"limit":          intProp("Max items (default 40)"),
		})),
		makeToolSpec("fleet_briefing_upsert", "Create or dynamically improve a Briefing item (structured card_blocks, workstream, goal_title, attention_kind, merge_from_ids, or cached A2UI via ui_dsl/ui_intent). Forbidden during untrusted event turns.", schemaObj(map[string]any{
			"id":                  strProp("Existing briefing ID to update (omit to create new)"),
			"category":            strProp("Optional category when creating"),
			"card_kind":           strProp("Open card kind (meeting, agent_work, message_thread, pr_rollup, billing, travel, incident, custom, etc.)"),
			"attention_kind":      strProp("needs_you | upcoming | in_progress | waiting_other | fyi | low"),
			"workstream_key":      strProp("Durable workstream key (auto-created if absent)"),
			"workstream_label":    strProp("Readable workstream label"),
			"goal_title":          strProp("Stable locked goal title"),
			"headline":            strProp("Concise card headline"),
			"summary":             strProp("1-2 sentence summary"),
			"live_status":         strProp("Short live status pill"),
			"due_at":              strProp("Optional ISO-8601 due/start timestamp"),
			"priority_score":      intProp("Optional priority score 1-100"),
			"facts":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"open_loops":          map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"card_blocks":         map[string]any{"type": "array", "description": "Composable UI blocks ({kind, title?, tone?, data})"},
			"replace_card_blocks": map[string]any{"type": "boolean"},
			"merge_from_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"ui_dsl":              strProp("Optional compact OpenUI DSL compiled to cached A2UI v0.9"),
			"ui_intent":           strProp("Optional intent for the A2UI subagent when ui_dsl is omitted"),
			"pin_fields":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		})),
		makeToolSpec("fleet_briefing_act", "Execute a 4-intent action on a Briefing item (`ack`, `reopen`, `snooze`, `watch`, `resolve`, `mute_thread`, `rank_lower`, `rank_higher`, `open_thread`, `investigate`, `add_rule`). Forbidden during untrusted event turns.", schemaObj(map[string]any{
			"action":       strProp("ack | reopen | snooze | watch | resolve | mute_thread | rank_lower | rank_higher | open_thread | investigate | add_rule"),
			"id":           strProp("Briefing ID"),
			"channel_id":   strProp("Target channel for thread actions"),
			"note":         strProp("Optional note"),
			"hours":        intProp("Optional snooze duration in hours"),
			"until_preset": strProp("tomorrow_morning | next_briefing"),
		}, "id")),
		makeToolSpec("fleet_workstream_list", "List durable Briefing workstreams, match rules, order, and priority bias.", schemaObj(map[string]any{
			"include_archived": map[string]any{"type": "boolean"},
		})),
		makeToolSpec("fleet_workstream_upsert", "Create, rename, pin, configure match rules, archive, or merge Briefing workstreams. Forbidden during untrusted event turns.", schemaObj(map[string]any{
			"key":            strProp("Workstream key slug"),
			"label":          strProp("Readable label"),
			"description":    strProp("Scope hint for routing"),
			"match_rules":    map[string]any{"type": "object", "description": "{repos, categories, senders, channels, keywords}"},
			"priority_bias":  strProp("boost | normal | quiet"),
			"pinned":         map[string]any{"type": "boolean"},
			"position":       intProp("Sort position"),
			"archive":        map[string]any{"type": "boolean"},
			"merge_from_key": strProp("Source workstream key to merge into key"),
		})),
	}
}

func fleetOpsToolSpecs() []ToolSpec {
	specs := []ToolSpec{
		makeToolSpec("escalate_to_general", "Post an urgent or high-signal alert from background runs or secondary channels to #general and external notifications (respects cooldown unless priority=urgent).", schemaObj(map[string]any{
			"title":        strProp("Concise alert title"),
			"body":         strProp("Actionable alert details for the user"),
			"priority":     strProp("low, normal, or urgent"),
			"cooldown_key": strProp("Optional deduplication/cooldown key"),
		}, "title", "body")),
		makeToolSpec("fleet_digest_list", "List sealed and collecting Digest packets filtered by packet_state or outcome.", schemaObj(map[string]any{
			"packet_state": strProp("collecting | triaging | deferred | triaged | all"),
			"outcome":      strProp("noise | surfaced | updated_briefing | resolved_briefing | escalated | deferred"),
			"category":     strProp("Optional category filter (agent, github, slack, mail, calendar, infra, other)"),
			"channel":      strProp("Optional suggested channel filter (e.g. general)"),
			"before":       strProp("Optional pagination cursor (<updated_at>|<id>) from next_cursor"),
			"limit":        intProp("Max items to return (default 25)"),
		})),
		makeToolSpec("fleet_digest_act", "Act on a Briefing item (`ack`, `reopen`, `snooze`, `watch`, `resolve`, `done`, `mute_thread`, `rank_lower`, `rank_higher`, `open_thread`, `investigate`, `add_rule`) or trigger `re_triage` on a Digest packet.", schemaObj(map[string]any{
			"action":       strProp("ack | reopen | snooze | watch | resolve | done | mute_thread | rank_lower | rank_higher | open_thread | investigate | add_rule | re_triage"),
			"id":           strProp("Briefing ID (or Digest ID for re_triage)"),
			"channel_id":   strProp("Target channel for thread actions (defaults to current channel or general)"),
			"note":         strProp("Optional note"),
			"hours":        intProp("Optional snooze/rule expiry duration in hours"),
			"until_preset": strProp("Optional snooze preset: tomorrow_morning | next_briefing"),
		}, "id")),
	}
	specs = append(specs, fleetBriefingToolSpecs()...)
	return append(specs,
		makeToolSpec("fleet_events_list", "Query the authoritative Fleet event bus (agent transitions, infra alerts, usage thresholds, plugin/Slack events, memory events).", schemaObj(map[string]any{
			"type": strProp("Optional event type"), "severity": strProp("info|warn|error|critical"), "source": strProp("Optional source"),
			"subject": strProp("Optional subject"), "event_id": intProp("Fetch one event with full payload by ID"), "detail": strProp("concise (default) or full"), "limit": intProp("Max events (default 20)"),
		})),
		makeToolSpec("fleet_events_trace", "Inspect the end-to-end decision provenance trace for an event, digest card, or HITL approval (ingress verdict, trust source, Jev triage choice, HITL rule/effect class).", schemaObj(map[string]any{
			"event_id":    intProp("Raw event ID to trace"),
			"digest_id":   strProp("Digest item ID to trace"),
			"approval_id": strProp("HITL approval ID to trace"),
		})),
		makeToolSpec("fleet_events_dead_list", "List quarantined dead_events (poison pills / invalid webhooks / failed deliveries) in the Dead Letter Queue.", schemaObj(map[string]any{
			"status":   strProp("dead (default), replayed, discarded, or all"),
			"stage":    strProp("Optional pipeline stage filter (ingestion|consumer|triage|inbox)"),
			"consumer": strProp("Optional consumer filter (e.g. filter_stream, webhook)"),
			"limit":    intProp("Max items (default 50)"),
		})),
		makeToolSpec("fleet_events_dead_action", "Replay or discard a quarantined dead_event in the DLQ (direct user chat only).", schemaObj(map[string]any{
			"action": strProp("replay or discard"),
			"id":     intProp("Dead event ID"),
			"note":   strProp("Optional operator note"),
		}, "action", "id")),
		makeToolSpec("fleet_system_health", "Inspect Fleet device cert expirations, Nebula mesh health, TLS cert expiry, and harness usage.", schemaObj(map[string]any{})),
		makeToolSpec("fleet_list_paths", "List known project directories and repositories tracked across Fleet Macs.", schemaObj(map[string]any{
			"device": strProp("Optional device filter"), "query": strProp("Optional path/repo substring"), "limit": intProp("Max results"),
		})),
		makeToolSpec("timer_schedule", "Create a one-shot, interval, or 5-field cron timer wakeup for the assistant. Defaults to binding to the active topic when called inside a topic (use scope=\"channel\" for channel-wide timers). Prefer fleet_watch_agent for monitoring Fleet coding sessions; use timers for reminders or polling non-Fleet conditions.", schemaObj(map[string]any{
			"name":             strProp("Short timer name"),
			"prompt":           strProp("Prompt to execute when timer fires"),
			"scope":            strProp("topic (default inside a topic) or channel"),
			"channel_id":       strProp("Target channel (defaults to active topic's channel, or general for channel scope)"),
			"topic_id":         strProp("Target topic ID (defaults to active topic when scope=topic)"),
			"schedule_kind":    strProp("once, interval, or cron"),
			"delay_seconds":    intProp("Delay in seconds before firing (for once, or initial delay for interval)"),
			"fire_at":          strProp("RFC3339 timestamp for once (or initial run)"),
			"interval_seconds": intProp("Repeat interval in seconds (clamped to >= 30s)"),
			"cron_expr":        strProp("5-field cron expression (e.g. '0 8 * * 1-5' for 8am weekdays)"),
			"max_runs":         intProp("Optional maximum number of runs before auto-disabling"),
			"ttl_seconds":      intProp("Optional lifetime in seconds before auto-disabling"),
			"expires_at":       strProp("Optional RFC3339 expiration timestamp"),
			"model":            strProp("Optional model override"),
		}, "name", "prompt")),
		makeToolSpec("timer_list", "List scheduled assistant timers.", schemaObj(map[string]any{
			"topic_id":         strProp("Optional topic ID filter ('current' for active topic)"),
			"include_disabled": boolProp("Include disabled/completed timers (default false)"),
		})),
		makeToolSpec("timer_cancel", "Delete a scheduled timer by id.", schemaObj(map[string]any{"id": strProp("Timer ID")}, "id")),
		makeToolSpec("outbox_notify", "Queue a proactive notification card/outbox item.", schemaObj(map[string]any{
			"title":              strProp("Short title"),
			"body":               strProp("Notification body"),
			"priority":           strProp("low|normal|urgent"),
			"actionable":         boolProp("Whether the item requires user action (defaults to true for normal/urgent, false for low)"),
			"time_sensitive":     boolProp("Whether the item is time-sensitive (defaults to true for urgent)"),
			"expires_in_minutes": intProp("Optional expiration window in minutes; expired items are dropped instead of delivered"),
		}, "body")),
	)
}

func fleetKnowledgeAndUIToolSpecs() []ToolSpec {
	specs := append([]ToolSpec{}, memoryRecallToolSpecs()...)
	specs = append(specs,
		makeToolSpec("topic_list", "List ongoing or archived conversation topics across all channels (or a specific channel) with attention state, summaries, and bound sessions.", schemaObj(map[string]any{
			"channel":    strProp("Optional channel filter or 'all' (default 'all')"),
			"status":     strProp("ongoing (default), done, archived, or all"),
			"needs_user": boolProp("Optional filter for topics needing user attention"),
			"query":      strProp("Optional substring filter across title, slug, summary, or channel"),
			"limit":      intProp("Max topics to return (default 25, max 50)"),
		})),
		makeToolSpec("topic_read", "Inspect another topic across any channel: read its recent messages, bound sessions, pending approvals, timers, and Slack bindings.", schemaObj(map[string]any{
			"topic_id": strProp("Topic ID or $slug across any channel"),
			"limit":    intProp("Max recent messages to return (default 12, max 30)"),
		}, "topic_id")),
		makeToolSpec("topic_merge", "Merge one or more duplicate or related source topics (same or cross-channel) into a target topic and return the absorbed context inline.", schemaObj(map[string]any{
			"source_topic_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Source topic IDs or $slugs to absorb"},
			"target_topic_id":  strProp("Destination topic ID or $slug (defaults to current topic)"),
			"title":            strProp("Optional new title for the merged topic"),
			"reason":           strProp("Short reason for merging"),
		}, "source_topic_ids")),
		makeToolSpec("topic_reassign", "Reroute a misrouted interactive chat message into the right existing topic or a brand-new topic before taking side effects (ends the current turn silently and requeues in target).", schemaObj(map[string]any{
			"target_topic_id": strProp("Existing destination topic ID or $slug across any channel"),
			"new_topic":       boolProp("Create a new topic instead of routing to an existing one"),
			"title":           strProp("Optional title when new_topic=true"),
			"channel_id":      strProp("Optional target channel when new_topic=true"),
			"reason":          strProp("Why the request belongs in the target topic"),
		}, "reason")),
		makeToolSpec("topic_update", "Update a topic's title, pinned flag, or move it to another channel.", schemaObj(map[string]any{
			"topic_id":   strProp("Topic ID or $slug (defaults to current topic)"),
			"title":      strProp("New title (locks title)"),
			"channel_id": strProp("Move topic to another writable channel"),
			"pinned":     boolProp("Pin or unpin topic"),
		})),
		makeToolSpec("topic_resolve", "Mark one or more topics done/archived or clear needs_user when resolved or waiting on someone else.", schemaObj(map[string]any{
			"status":     strProp("done (default), archived, or ongoing"),
			"needs_user": boolProp("When status=ongoing, whether the topic still needs user action (default false)"),
			"reason":     strProp("Short explanation of why the topic is resolved or cleared"),
			"topic_id":   strProp("Optional single topic ID or $slug (defaults to active topic)"),
			"topic_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of topic IDs or $slugs for batch resolution"},
		}, "reason")),
		makeToolSpec("set_turn_alert", "Explicitly set Discord/channel notification loudness for the current assistant turn (overrides default smart gating for this reply).", schemaObj(map[string]any{
			"level":  strProp("silent (flags: 4096 quiet mirror), channel (loud notification in channel), ping (loud notification in channel), or urgent (loud + @mention)"),
			"reason": strProp("Short reason for choosing this alert level"),
		}, "level")),
		makeToolSpec("speech_vocabulary_add", "Save domain terms, project names, or proper nouns to shared speech-recognition vocabulary so watch voice input and whisper-cli recognize them accurately.", schemaObj(map[string]any{
			"terms": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of domain words or short phrases to remember for voice recognition"},
		}, "terms")),
		makeToolSpec("vault_list", "List files in the primary agent vault under an optional folder prefix (useful for wiki lint and source discovery).", schemaObj(map[string]any{
			"prefix": strProp("Optional relative directory prefix (e.g. \"wiki/\", \"wiki/concepts/\", \"raw/\")"),
			"query":  strProp("Optional case-insensitive path substring filter"),
			"limit":  intProp("Max files to return (default 100, max 500)"),
			"vault":  strProp("Optional vault name (default \"agent\")"),
		})),
		makeToolSpec("vault_search", "Search Markdown notes in the primary agent vault (excludes raw/ by default unless path_prefix targets raw/ or include_raw is true).", schemaObj(map[string]any{
			"query":       strProp("Search query terms"),
			"path_prefix": strProp("Optional relative path prefix filter (e.g. \"wiki/\", \"wiki/concepts/\", \"raw/\")"),
			"include_raw": boolProp("Include raw/ source documents in search results (default false)"),
			"limit":       intProp("Max results"),
			"vault":       strProp("Optional vault name (default \"agent\")"),
		}, "query")),
		makeToolSpec("vault_read", "Read one Markdown file from the assistant vault.", schemaObj(map[string]any{
			"path":  strProp("Relative path inside vault"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path")),
		makeToolSpec("vault_append", "Append text to a Markdown file in the vault (requires approval outside auto-write folders).", schemaObj(map[string]any{
			"path": strProp("Relative path inside vault"), "content": strProp("Markdown text to append"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path", "content")),
		makeToolSpec("vault_write", "Write a Markdown file in the vault (requires approval outside auto-write folders).", schemaObj(map[string]any{
			"path": strProp("Relative path inside vault"), "content": strProp("Full Markdown content"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path", "content")),
		makeToolSpec("vault_delete", "Delete a file from the vault (requires approval outside auto-write folders).", schemaObj(map[string]any{
			"path":  strProp("Relative path inside vault"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path")),
		makeToolSpec("tool_output_read", "Read a slice of a truncated tool output saved earlier in this channel by output_id.", schemaObj(map[string]any{
			"output_id": strProp("Saved output ID (e.g. out-a1b2c3d4e5f6) from a truncation notice"),
			"offset":    intProp("Starting byte offset (default 0)"),
			"max_bytes": intProp("Max bytes to return (default 16384, max 32768)"),
		}, "output_id")),
	)
	specs = append(specs, wikiToolSpecs()...)
	return append(specs, uiToolSpecs()...)
}

func uiToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("ask_form", "Attach a dynamic interactive form card to collect structured user input (text, textarea, number, password, select, multiselect, checkbox, slider, date/time). Compiles deterministically to A2UI with bound values and a Submit button.", schemaObj(map[string]any{
			"title":       strProp("Form title"),
			"summary":     strProp("1-2 sentence plain-text takeaway for Discord and notifications"),
			"description": strProp("Optional short instructions shown above fields"),
			"fields": map[string]any{
				"type": "array",
				"items": schemaObj(map[string]any{
					"name":        strProp("Field identifier (snake_case)"),
					"label":       strProp("Display label"),
					"type":        strProp("text | textarea | number | password | select | multiselect | checkbox | slider | date | time | datetime"),
					"options":     map[string]any{"type": "array", "description": "Required for select/multiselect (strings or {label,value})"},
					"default":     map[string]any{"description": "Optional default value"},
					"placeholder": strProp("Optional placeholder"),
					"min":         map[string]any{"type": "number"},
					"max":         map[string]any{"type": "number"},
					"step":        map[string]any{"type": "number"},
				}, "name"),
				"description": "Ordered list of form fields",
			},
			"submit_label": strProp("Submit button label (default \"Submit\")"),
			"cancel_label": strProp("Optional cancel/skip button label"),
			"action_name":  strProp("Optional action identifier (default \"form_submit\")"),
			"ttl_minutes":  map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "fields")),
		makeToolSpec("render_table", "Attach a structured interactive table card with optional row click action and follow-up buttons.", schemaObj(map[string]any{
			"title":             strProp("Table title"),
			"summary":           strProp("1-2 sentence plain-text takeaway"),
			"description":       strProp("Optional caption above table"),
			"columns":           map[string]any{"type": "array", "description": "Column names (strings) or {key, label} objects"},
			"rows":              map[string]any{"type": "array", "description": "Array of row arrays or row objects keyed by column key"},
			"row_action_prompt": strProp("Optional prompt sent when a row is clicked (supports {{field}} interpolation)"),
			"actions":           map[string]any{"type": "array", "description": "Optional [{label, prompt, variant?}] footer buttons"},
			"ttl_minutes":       map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "columns", "rows")),
		makeToolSpec("render_dashboard", "Attach a structured multi-metric or tabbed dashboard card.", schemaObj(map[string]any{
			"title":       strProp("Dashboard title"),
			"summary":     strProp("1-2 sentence plain-text takeaway"),
			"description": strProp("Optional subtitle"),
			"metrics":     map[string]any{"type": "array", "description": "Array of {label, value, delta?, tone?}"},
			"sections":    map[string]any{"type": "array", "description": "Array of {title, tone?, markdown?, items?, table?, badges?} (items accepts [{key, value}], {key: value}, or [\"label: value\"])"},
			"tabs":        map[string]any{"type": "boolean", "description": "Render sections as tabs when true and >=2 sections exist"},
			"actions":     map[string]any{"type": "array", "description": "Optional [{label, prompt, variant?}] footer buttons"},
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title")),
		makeToolSpec("render_ui", "Render a custom Generative UI surface using compact OpenUI-style DSL (dsl) or delegate layout/widget authoring to the UI subagent (intent + data). Prefer ask_form, render_table, render_dashboard, or render_card(choices) for standard patterns.", schemaObj(map[string]any{
			"title":       strProp("Surface title"),
			"summary":     strProp("1-2 sentence plain-text takeaway"),
			"dsl":         strProp("Optional compact OpenUI-style DSL (Column, Row, Card, Tabs, Tab, Form, Text, Badge, Metric, KeyValue, Table, TextField, Select, MultiSelect, CheckBox, Slider, DateInput, Button)"),
			"intent":      strProp("What the UI should display or collect (delegates to the fast UI subagent when dsl is omitted)"),
			"data":        map[string]any{"description": "Optional structured JSON data for the UI subagent to display"},
			"inputs":      map[string]any{"type": "array", "description": "Optional desired input controls for the UI subagent"},
			"actions":     map[string]any{"type": "array", "description": "Optional desired action buttons/prompts"},
			"mode":        strProp("auto (default) | a2ui | html"),
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title")),
		makeToolSpec("render_a2ui", "Attach a standardized A2UI v0.9 native UI surface to this reply (flat components + optional dataModel bindings, or compact dsl). Prefer ask_form/render_table/render_dashboard/render_ui for easier authoring.", schemaObj(map[string]any{
			"title":      strProp("Surface title"),
			"summary":    strProp("1-2 sentence plain-text takeaway shown in Discord and notifications"),
			"dsl":        strProp("Optional compact OpenUI-style DSL compiled server-side into A2UI v0.9"),
			"root":       strProp("Root component ID (defaults to \"root\" or the first component)"),
			"surface_id": strProp("Optional A2UI surfaceId (default \"surface-1\")"),
			"catalog_id": strProp("Optional catalog URI (default Fleet A2UI v0.9 catalog)"),
			"components": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "object"},
				"description": "Flat list of A2UI v0.9 components: [{id, component, ...props}] (Column, Row, Card, List, Tabs, Divider, Modal, Text, Badge, Metric, Table, KeyValue, Icon, Image, Button, TextField, CheckBox, ChoicePicker, Slider, DateTimeInput)",
			},
			"data_model": map[string]any{
				"type":        "object",
				"description": "Optional reactive JSON dataModel referenced by JSON Pointer paths ({\"path\":\"/x\"} or \"@ /x\")",
			},
			"messages": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "object"},
				"description": "Optional standard A2UI v0.9 message list (createSurface, updateComponents, updateDataModel)",
			},
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "summary")),
		makeToolSpec("render_card", "Attach a typed native UI card to this reply. Prefer render_a2ui for multi-section/interactive UI; use render_card for quick 1-tap choices, key_value, agents, agenda, markdown, mcp_oauth, or location_opt_in.", schemaObj(map[string]any{
			"kind":  strProp("choices | a2ui | key_value | agents | agenda | markdown | mcp_oauth | location_opt_in"),
			"title": strProp("Card title"),
			"data": map[string]any{
				"type":        "object",
				"description": "Payload matching kind: choices={choices:[{label,value}]}, a2ui={root,components,dataModel}, key_value={key:val}, agents={agents:[{name,device,state}]}, agenda={items:[{time,title}]}, markdown={markdown}, mcp_oauth={server,provider,url,scopes,authorized,cli_command}, location_opt_in={reason,follow_up}",
			},
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "kind", "data")),
		makeToolSpec("render_widget", "Attach an interactive sandboxed HTML/CSS/SVG Generative UI widget to this reply (no external URLs; use CSS vars --text/--muted/--border/--accent/--surface and data-fleet-action=\"...\" for clickable prompts).", schemaObj(map[string]any{
			"title":       strProp("Widget title"),
			"summary":     strProp("1-2 sentence plain-text takeaway shown in Discord and notifications where interactive HTML cannot render"),
			"html":        strProp("Self-contained HTML snippet (inline <style>/<script>/<svg> only; no external URLs)"),
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "summary", "html")),
	}
}

func skillToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("skill_list", "List available SKILL.md playbooks in the assistant vault.", schemaObj(map[string]any{})),
		makeToolSpec("skill_read", "Read the full SKILL.md instructions (or a companion file) for a named skill.", schemaObj(map[string]any{
			"name": strProp("Skill slug"),
			"file": strProp("Optional relative companion file inside the skill bundle (e.g. REFERENCE.md or references/guide.md); omit to read SKILL.md"),
		}, "name")),
		makeToolSpec("skill_write", "Create or update a SKILL.md playbook (direct user chat only). Supports optional YAML frontmatter mcp_servers: [server_name] to auto-activate on_demand MCP servers when skill_read loads the skill.", schemaObj(map[string]any{
			"name": strProp("Skill slug (lowercase alphanumeric, - or _)"), "content": strProp("Full SKILL.md markdown including YAML frontmatter"),
		}, "name", "content")),
		makeToolSpec("skill_search", "Search the open agent skills registry (skills.sh) for installable SKILL.md playbooks.", schemaObj(map[string]any{
			"query": strProp("Search keywords (e.g. 'pdf', 'react testing', 'postgres')"),
			"limit": intProp("Max results (default 8, max 20)"),
		}, "query")),
		makeToolSpec("skill_fetch", "Preview an external skill from skills.sh, GitHub (owner/repo@skill or repo URL), or a direct HTTPS SKILL.md URL without installing it.", schemaObj(map[string]any{
			"source": strProp("Skill source: owner/repo@skill, owner/repo, skills.sh URL, GitHub URL, or https://.../SKILL.md"),
			"skill":  strProp("Optional skill name when source is owner/repo"),
			"ref":    strProp("Optional git branch, tag, or commit SHA"),
			"slug":   strProp("Optional target slug override"),
		}, "source")),
		makeToolSpec("skill_install", "Install or update a skill bundle into _skills/<slug>/ from skills.sh, GitHub (owner/repo@skill), or a direct HTTPS SKILL.md URL (approval-gated, direct user chat only; sync_to_fleet is stripped for safety).", schemaObj(map[string]any{
			"source":    strProp("Skill source: owner/repo@skill, owner/repo, skills.sh URL, GitHub URL, or https://.../SKILL.md"),
			"skill":     strProp("Optional skill name when source is owner/repo"),
			"ref":       strProp("Optional git branch, tag, or commit SHA"),
			"slug":      strProp("Optional target slug override"),
			"overwrite": boolProp("Overwrite if a skill with the same slug already exists"),
		}, "source")),
		makeToolSpec("skill_remove", "Uninstall a skill bundle from _skills/<name>/ (approval-gated, direct user chat only).", schemaObj(map[string]any{
			"name": strProp("Skill slug to remove"),
		}, "name")),
	}
}

func credentialAndMCPToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("credential_list_aliases", "List configured 1Password credential aliases and allowlisted hosts (no secrets returned).", schemaObj(map[string]any{})),
		makeToolSpec("onepassword_list_vaults", "List 1Password vaults accessible to the assistant Service Account.", schemaObj(map[string]any{})),
		makeToolSpec("onepassword_list_items", "List items in a 1Password vault (titles, categories, URLs, tags — no secrets).", schemaObj(map[string]any{
			"vault": strProp("Optional vault name or ID"),
		})),
		makeToolSpec("onepassword_get_item_meta", "Get field labels, URLs, and op:// references for a 1Password item (zero secrets returned).", schemaObj(map[string]any{
			"item": strProp("Item title or ID"), "vault": strProp("Optional vault name or ID"),
		}, "item")),
		makeToolSpec("onepassword_store_item", "Create a new credential item in a scoped 1Password vault (approval-gated).", schemaObj(map[string]any{
			"vault": strProp("Target 1Password vault"), "title": strProp("Item title"),
			"category": strProp("Category (default API Credential)"), "url": strProp("Associated API/website URL"),
			"fields": map[string]any{"type": "object", "description": "Field label->value pairs"},
		}, "vault", "title")),
		makeToolSpec("http_request_with_credential", "Perform an HTTP request injecting a 1Password secret (alias or op_ref+item) or an OAuth MCP server Bearer token (oauth_server, e.g. \"google-gmail\") into an allowlisted host without exposing the secret. Optionally save binary or base64-JSON responses directly to sandbox /work/in/.", schemaObj(map[string]any{
			"alias":                    strProp("Configured credential alias"),
			"op_ref":                   strProp("op://Vault/Item/field reference"),
			"item":                     strProp("1Password item name (required with op_ref to enforce URL host allowlist)"),
			"vault":                    strProp("Optional 1Password vault"),
			"oauth_server":             strProp("Configured OAuth MCP server name (e.g. \"google-gmail\", \"google-workspace\", \"google-calendar\") to inject its OAuth Bearer token"),
			"method":                   strProp("HTTP method (default GET)"),
			"url":                      strProp("Target URL"),
			"headers":                  map[string]any{"type": "object", "description": "Optional non-secret HTTP request headers"},
			"body":                     strProp("Optional request body"),
			"save_to_sandbox":          strProp("Optional destination path inside sandbox /work (e.g. \"in/invoice.pdf\") to write binary response bytes directly"),
			"decode_json_base64_field": strProp("Optional JSON field name (e.g. \"data\" for Gmail attachments.get) whose base64/base64url string is decoded before saving to save_to_sandbox"),
		}, "url")),
		makeToolSpec("mcp_list", "List configured external/internal MCP servers, their load_mode/status, and skill_bindings.", schemaObj(map[string]any{})),
		makeToolSpec("mcp_activate", "Activate one or more configured on_demand MCP servers for the current topic so their mcp__<server>__<tool> tools become available on the next round; returns compact typed call signatures so follow-up tools_search/tools_info calls can be skipped.", schemaObj(map[string]any{
			"name":  strProp("Single configured MCP server name"),
			"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of MCP server names to activate"},
		})),
		makeToolSpec("mcp_test", "Run an initialize + tools/list handshake test on a configured MCP server.", schemaObj(map[string]any{
			"name": strProp("Configured MCP server name"),
		}, "name")),
		makeToolSpec("mcp_restart", "Restart one or more configured MCP servers (stops running stdio process or clears HTTP session/tool cache, reconnects, and re-discovers tools) so newly added or updated capabilities become available on the next round.", schemaObj(map[string]any{
			"name":  strProp("Single configured MCP server name to restart"),
			"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of MCP server names to restart"},
			"all":   boolProp("When true, restart all enabled default MCP servers plus any currently connected or topic-active on_demand MCP servers (without waking dormant on_demand servers)"),
		})),
		makeToolSpec("mcp_configure", "Add or update an external/internal stdio or HTTP/SSE MCP server in assistant.json (approval-gated; partial updates preserve omitted fields; use op:// in env_refs/header_refs/oauth.client_secret_op_ref for secrets, and optional oauth for Google Workspace or OAuth 2.0/2.1 MCP servers).", schemaObj(map[string]any{
			"name":        strProp("Server slug ([a-z0-9][a-z0-9_-]*)"),
			"transport":   strProp("stdio or http"),
			"command":     strProp("Executable command for stdio transport"),
			"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Command arguments"},
			"env":         map[string]any{"type": "object", "description": "Non-secret environment variables"},
			"env_refs":    map[string]any{"type": "object", "description": "Secret env var -> op://Vault/Item/field mapping"},
			"url":         strProp("Endpoint URL for http/sse transport"),
			"headers":     map[string]any{"type": "object", "description": "Non-secret HTTP headers"},
			"header_refs": map[string]any{"type": "object", "description": "Secret HTTP header -> op://Vault/Item/field mapping"},
			"oauth": map[string]any{
				"type":        "object",
				"description": "Optional OAuth 2.0/2.1 PKCE config for HTTP MCP servers (supports provider=\"google\" for *.googleapis.com)",
				"properties": map[string]any{
					"enabled":              boolProp("Enable OAuth 2.0/2.1"),
					"provider":             strProp("Optional preset: google (auto-detected for *.googleapis.com)"),
					"client_id":            strProp("OAuth client_id (public or marked AI-powered agent for Google)"),
					"client_id_op_ref":     strProp("1Password op:// ref for client_id"),
					"client_secret_op_ref": strProp("1Password op:// ref for client_secret"),
					"refresh_token_op_ref": strProp("Optional 1Password op:// ref for pre-seeded refresh_token"),
					"scopes":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "OAuth scopes"},
					"auth_url":             strProp("Optional explicit authorization endpoint URL"),
					"token_url":            strProp("Optional explicit token endpoint URL"),
					"redirect_uri":         strProp("Optional default OAuth redirect URI"),
					"extra_auth_params":    map[string]any{"type": "object", "description": "Optional extra query params for authorize URL"},
				},
			},
			"enabled":                boolProp("Enable server (default true)"),
			"exposure":               strProp("Optional exposure scope: assistant_only (default), personal_devices, or tagged (target devices matching fleet_tags)"),
			"fleet_tags":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Node tags allowed to access this MCP server when exposure=tagged"},
			"require_personal":       boolProp("When exposure=tagged, require device profile=personal as well as matching fleet_tags (default true)"),
			"fleet_repos":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional repository names where this MCP server is prioritized"},
			"load_mode":              strProp("Optional loading mode: default (loaded on every turn) or on_demand (loaded only when activated by a skill's mcp_servers frontmatter or mcp_activate). Partial updates to existing servers preserve omitted fields."),
			"approval_policy":        strProp("Optional approval policy: all (gate every tool), writes_only (auto-allow tools declaring MCP annotations.readOnlyHint=true; gate writes/unannotated tools), or none (auto-allow unless listed in require_approval_tools)"),
			"require_approval_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tool names requiring HITL approval (defaults to [\"*\"] for new servers unless approval_policy is set)"},
		}, "name")),
		makeToolSpec("mcp_remove", "Remove a configured MCP server from assistant.json (approval-gated).", schemaObj(map[string]any{
			"name": strProp("MCP server name to remove"),
		}, "name")),
		makeToolSpec("mcp_oauth_connect", "Attach an interactive OAuth sign-in card in #chat for a configured OAuth HTTP MCP server (e.g. Google Workspace) so the user can connect or re-authorize directly from chat.", schemaObj(map[string]any{
			"name": strProp("Configured OAuth MCP server name"),
		}, "name")),
	}
}

func runtimeV2ToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("goal_create", "Create a recurring token/cost-budgeted assistant goal (approval-gated).", schemaObj(map[string]any{
			"title": strProp("Short goal title"), "objective": strProp("Goal objective"),
			"success_criteria": strProp("Optional done criteria"), "channel_id": strProp("Optional target channel"),
			"cadence_seconds": intProp("Seconds between runs (default 3600)"), "token_budget": intProp("Total token cap (default 100000)"),
			"cost_budget_usd": map[string]any{"type": "number", "description": "Total USD cost cap (default 1.0)"}, "max_runs": intProp("Max runs (default 20)"),
		}, "title", "objective")),
		makeToolSpec("goal_list", "List assistant goals and budget usage.", schemaObj(map[string]any{
			"state": strProp("Optional state filter"), "limit": intProp("Max results"),
		})),
		makeToolSpec("goal_control", "Activate, pause, resume, add budget to, or cancel a goal.", schemaObj(map[string]any{
			"goal_id": strProp("Goal ID"), "action": strProp("activate | pause | resume | add_budget | cancel"),
			"add_tokens": intProp("Tokens to add when action=add_budget"), "add_cost_usd": map[string]any{"type": "number", "description": "USD to add when action=add_budget"}, "add_runs": intProp("Runs to add when action=add_budget"),
		}, "goal_id", "action")),
		makeToolSpec("goal_report", "Report progress, blocked state, or achievement for the active goal run.", schemaObj(map[string]any{
			"goal_id": strProp("Goal ID"), "status": strProp("progress | blocked | achieved"),
			"summary": strProp("Concise report summary"), "reason": strProp("Optional blocker reason"),
		}, "status", "summary")),
		makeToolSpec("discovery_propose", "Create a bounded proactive discovery sweep (read_only default; approval-gated).", schemaObj(map[string]any{
			"title": strProp("Short plan title"), "query_prompt": strProp("Read-only discovery question"),
			"schedule_seconds": intProp("Interval seconds (default 21600)"), "mode": strProp("read_only (default)"),
			"allowed_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Explicitly allowed tools"},
		}, "title", "query_prompt")),
		makeToolSpec("discovery_list", "List proactive discovery plans and recent runs.", schemaObj(map[string]any{
			"plan_id": strProp("Optional plan ID filter"), "limit": intProp("Max runs"),
		})),
		makeToolSpec("discovery_control", "Enable, disable, run immediately, or update tools (HITL when widening) on a discovery plan.", schemaObj(map[string]any{
			"plan_id": strProp("Plan ID"), "action": strProp("enable | disable | run_now | update_tools"),
			"allowed_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Updated allowlist for action=update_tools"},
		}, "plan_id", "action")),
		makeToolSpec("discovery_complete", "Finish a proactive discovery sweep with verdict quiet or handoff.", schemaObj(map[string]any{
			"discovery_run_id": strProp("Run ID"), "verdict": strProp("quiet | handoff"),
			"summary":  strProp("Concise outcome summary"),
			"findings": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Concise finding bullets"},
		}, "verdict", "summary")),
		makeToolSpec("role_list", "List resolved agent roles across optional repo_path and Vault _agents/.", schemaObj(map[string]any{
			"repo_path": strProp("Optional repository path for .fleet/agents and .agents/agents precedence"),
		})),
		makeToolSpec("role_read", "Read a resolved agent role definition and its role_sha256.", schemaObj(map[string]any{
			"slug": strProp("Role slug"), "repo_path": strProp("Optional repository path"),
		}, "slug")),
		makeToolSpec("role_save", "Save a reusable agent role Markdown file in Vault _agents/<slug>.md (approval-gated).", schemaObj(map[string]any{
			"slug": strProp("Role slug"), "content": strProp("YAML frontmatter + Markdown body"),
		}, "slug", "content")),
		makeToolSpec("role_delete", "Delete a Vault agent role _agents/<slug>.md (approval-gated).", schemaObj(map[string]any{
			"slug": strProp("Role slug"),
		}, "slug")),
	}
}
