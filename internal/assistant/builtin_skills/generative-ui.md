---
name: generative-ui
description: A2UI v0.9 components, render_card schemas, and render_widget CSP/CSS reference.
tags: [ui, a2ui, widgets, cards]
---
# Generative UI Reference (`render_a2ui`, `render_card`, `render_widget`)

## Rules
- ALWAYS call `render_a2ui`, `render_card`, or `render_widget` as tools (`ui.render_a2ui(...)` in Code Mode) — NEVER paste ````render_card````, ````a2ui````, raw JSON, or raw HTML/SVG blocks into Markdown text.
- Attached UI renders **BELOW** your message text; write your concise summary **after** UI tool calls complete.
- Never build OAuth sign-in buttons, login forms, or external links inside `render_widget` — always call `mcp_oauth_connect`.

## 1. `render_a2ui` (A2UI v0.9 Native Surfaces)
Use for ops triage, CI/agent status dashboards, multi-section briefs, tables, comparisons, tabbed views, and interactive forms/filters. Always pass `title` and a 1–2 sentence plain-text `summary` (used for Discord & notifications).

- **Layout:** `Column` (`children`), `Row` (`children`), `Card` (`child`, `tone`: `ok|warn|danger|info`), `List` (`children` array or `{"componentId":"row","path":"/items"}` template), `Tabs` (`tabItems:[{"title":"...","child":"..."}]`), `Divider`, `Modal` (`entryPointChild`, `contentChild`).
- **Display:** `Text` (`text`, `variant`: `h1..h5|body|caption|code`, `markdown`), `Badge` (`text`, `tone`), `Metric` (`label`, `value`, `delta`, `tone`), `Table` (`columns`, `rows`, `rowAction`), `KeyValue` (`items:[{"key":"...","value":"..."}]`), `Icon` (`name`), `Image` (`url` using `data:image/...` or `/v1/assistant/files/...` only).
- **Interactive:** `Button` (`label` or `child`, `variant`: `primary|secondary|danger|ghost`, `action`: `{"event":{"name":"...","context":{"prompt":"..."}}}` or `{"prompt":"..."}`), `TextField` (`label`, `value` path, `variant`), `CheckBox` (`label`, `value` path), `ChoicePicker` (`label`, `options`, `value` path, `variant`), `Slider` (`label`, `value` path, `min`, `max`), `DateTimeInput` (`label`, `value` path).
- **Reactive `data_model` bindings:** `{"path":"/x"}`, `"@ /x"`, or `"{{ /x }}"`.
- **Compact example:**
```json
{
  "title": "CI Status",
  "summary": "main failed on check; 1 session active.",
  "root": "root",
  "data_model": {"ci": {"status": "Failing"}},
  "components": [
    {"id": "root", "component": "Column", "children": ["hdr", "act"]},
    {"id": "hdr", "component": "Row", "children": ["m1", "b1"]},
    {"id": "m1", "component": "Metric", "label": "Branch", "value": "main", "tone": "danger"},
    {"id": "b1", "component": "Badge", "text": "@ /ci/status", "tone": "danger"},
    {"id": "act", "component": "Button", "label": "Snooze 4h", "action": {"prompt": "Snooze github.ci.failed for 4h"}}
  ]
}
```

## 2. `render_card`
Use for simple standalone `choices` (`{"choices":[{"label":"...","value":"..."}]}`), `mcp_oauth` (prefer `mcp_oauth_connect`), `location_opt_in`, or single-purpose `key_value` / `agents` / `agenda` / `markdown`.

## 3. `render_widget` (Sandboxed Iframe, Strict CSP `default-src 'none'`)
Use ONLY for custom interactive `<svg>` or `<canvas>` charts/diagrams that A2UI cannot express (do NOT use `sandbox_exec` unless the user asked for a downloadable file).
- Always pass `summary` (1–2 plain-text sentences) for Discord and notifications.
- Self-contained HTML with inline `<style>`, `<svg viewBox="...">` or `<canvas>`, and inline `<script>` only (no Markdown fences; external URLs/CDNs/Chart.js/D3/Plotly/fonts are rejected; only `data:` images work).
- Style with host CSS variables (`--text`, `--muted`, `--border`, `--accent`, `--surface`) so light/dark themes adapt cleanly.
- Add `data-fleet-action="<prompt text>"` to clickable elements to send follow-up prompts into `#chat`; keep layouts compact (`<= 480px` tall).
