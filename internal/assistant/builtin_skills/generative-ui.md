---
name: generative-ui
description: Semantic UI tools, OpenUI DSL, render_ui subagent, A2UI v0.9, render_card, and render_widget/window.fleet bridge.
tags: [ui, a2ui, dsl, forms, widgets, cards, mcp-apps]
---
# Generative UI Reference (`ask_form`, `render_table`, `render_dashboard`, `render_ui`, `render_a2ui`, `render_card`, `render_widget`)

## Rules
- ALWAYS call UI tools (`ui.*` in Code Mode) — NEVER paste ````render_card````, ````a2ui````, ````ui````, raw JSON, or raw HTML/SVG blocks into Markdown text.
- Attached UI renders **BELOW** your message text; write your concise summary **after** UI tool calls complete.
- Never build OAuth sign-in buttons, login forms, or external links inside `render_widget` — always call `mcp_oauth_connect`.

## 1. Semantic Tools (Zero Extra Latency)
- **`ask_form`:** Structured multi-field user input (`text`, `textarea`, `number`, `password`, `select`, `multiselect`, `checkbox`, `slider`, `date`, `time`, `datetime`), compiled to A2UI with bound `data_model` and Submit/Cancel buttons.
- **`render_table`:** Interactive table with `columns`, `rows`, optional `row_action_prompt`, and footer `actions`.
- **`render_dashboard`:** Multi-metric / multi-section dashboard (`tabs: true` emits `Tabs` when `>= 2` sections exist).

## 2. OpenUI-Style Compact DSL & A2UI Express (`render_ui(dsl=...)` or `render_a2ui(dsl=...)`)
- Line-oriented expressions; `#` or `//` for comments; optional `var = Expr` bindings and A2UI Express `$/path = value` data-model bindings (plus `<a2ui>...</a2ui>` wrapper support). If `root = ...` is set, it becomes root; otherwise the last expression is root.
- Always quote string values (`"..."` or `'...'`). Numbers, `true`, `false`, `null`, lists `[...]`, maps `{k: v}`, and JSON pointers `$/path` are native literals.
- **Layout & Display:** `Column([...])`, `Row([...])`, `Card([c1, c2], title="...", tone="ok|warn|danger|info")`, `List([c1, c2])` or `List(templateChild, path=$/items)`, `Tabs([Tab("Title", child)])`, `Divider()`, `Text("...", variant="h1..h5|body|caption|code", markdown=true)`, `Icon("check")`, `Image("/v1/assistant/files/...")`, `Badge("...", tone="...")`, `Metric(label, value, delta="...", tone="...")`, `KeyValue(items)`, `Table(columns, rows, row_action="...")`.
- **Inputs, Events & Form Macro:** `TextField(name, label="...", default="", placeholder="...", variant="shortText|longText|number|obscured")` (or Express `value=$/path`), `TextArea(name, ...)`, `Select(name, options, label="...", default=...)`, `MultiSelect(name, options, ...)`, `CheckBox(name, label="...", default=false)`, `Slider(name, min, max, label="...", default=..., step=1)`, `DateInput(name, label="...", default="...", time=false)`, `Button(label, prompt="..." | action="...", fields=[...], variant="primary|secondary|danger|ghost")` (or Express `Button(Text("..."), action=Event("name", {k: $/path}))`), `Form(title, [fields...], submit="Submit", cancel="...", action="form_submit")`.
```ui
metrics = Row([Metric("Open PRs", 3), Metric("Failing CI", 1, tone="danger")])
form = Form("Triage", [
  Select("action", ["Retry", "Close", "Snooze"], label="Action", default="Retry"),
  TextField("note", label="Reason", placeholder="Optional note")
], submit="Execute")
root = Column([metrics, form])
```
### Native dashboard widgets
Prefer these components for charts, rollout status, diagnostics and commands. Use `render_ui(dsl=...)` or `render_a2ui(dsl=...)`. Use `ok`, `warn`, `danger`, `info` or `neutral` for optional tones.

- `Chart(title, values, variant="bar", labels=[...], tone="info")` plots one series of 1–120 numbers. Choose `bar` for comparisons, `line` for trends or `sparkline` for a compact trend. Include units in the title. Omit labels or pass one string per value.
- `Progress(label, value, tone="ok")` shows a numeric percentage from 0 to 100.
- `Callout(title, text, tone="warn")` displays a status icon and plain text.
- `Accordion([Section("Title", child), Section("More", [c1, c2])])` groups collapsible details.
- `CodeBlock(code, language="sh")` copies the literal snippet. Use `\n` for newlines. It never executes commands. Bind code with an explicit pointer.

Initialize pointers before use. For example, pass this Express source to the DSL parameter.

```ui
$/times = [34, 29, 38, 23]
root = Column([
  Chart("Build time (s)", $/times, variant="line", labels=["Mon","Tue","Wed","Thu"]),
  Progress("Rollout", 75, tone="ok"),
  Callout("Pending", "One host still needs an update.", tone="warn"),
  Accordion([Section("Check hosts", CodeBlock("fleet status", language="sh"))])
])
```

A2UI Express example:
```text
<a2ui>
$/flight/number = "NH 105"
$/flight/gate = "B12"
root = Card(Column([
  Text($/flight/number),
  Text($/flight/gate, "caption"),
  Button(Text("Board now"), action=Event("check_in", {flight: $/flight/number}))
]))
</a2ui>
```

## 3. Delegated UI Subagent (`render_ui(intent=..., data=...)`)
When building a bespoke multi-section layout or interactive HTML visualization, pass `title`, `intent`, and optional `data` / `inputs` / `actions` / `mode` (`auto` | `a2ui` | `html`) to `render_ui`. The fast UI subagent authors DSL or self-contained HTML and self-heals on validation errors.

## 4. `render_a2ui` (Low-Level A2UI v0.9 JSON)
Use for raw A2UI v0.9 surfaces (`title`, `summary`, `root`, `data_model`, `components`) when needed.
- **Layout:** `Column` (`children`), `Row` (`children`), `Card` (`child`, `tone`: `ok|warn|danger|info`), `List` (`children` array or `{"componentId":"row","path":"/items"}` template), `Tabs` (`tabItems:[{"title":"...","child":"..."}]`), `Divider`, `Modal` (`entryPointChild`, `contentChild`).
- **Display:** `Text` (`text`, `variant`: `h1..h5|body|caption|code`, `markdown`), `Badge` (`text`, `tone`), `Metric` (`label`, `value`, `delta`, `tone`), `Table` (`columns`, `rows`, `rowAction`), `KeyValue` (`items:[{"key":"...","value":"..."}]`, `{"key":"..."}`, or `["label: value"]`), `Icon` (`name`), `Image` (`url` using `data:image/...` or `/v1/assistant/files/...` only).
- The native widgets use the same field names as their DSL parameters. Use `sections:[{"title":"Logs","child":"logs"}]` for Accordion. CodeBlock accepts a literal `code` string or `{"path":"/snippet"}`.
- **Interactive:** `Button` (`label` or `child`, `variant`: `primary|secondary|danger|ghost`, `action`: `{"event":{"name":"...","context":{"prompt":"..."}}}` or `{"prompt":"..."}`), `TextField` (`label`, `value` path, `variant`), `CheckBox` (`label`, `value` path), `ChoicePicker` (`label`, `options`, `value` path, `variant`), `Slider` (`label`, `value` path, `min`, `max`), `DateTimeInput` (`label`, `value` path).
- **Reactive `data_model` bindings:** `{"path":"/x"}`, `"@ /x"`, or `"{{ /x }}"`.

## 5. `render_card`
Use for simple standalone `choices` (`{"choices":[{"label":"...","value":"..."}]}`), `mcp_oauth` (prefer `mcp_oauth_connect`), `location_opt_in`, or single-purpose `key_value` / `agents` / `agenda` / `markdown`.

## 6. `render_widget` & `window.fleet` Bridge (Sandboxed Iframe, Strict CSP `default-src 'none'`)
Use ONLY for custom interactive `<svg>` or `<canvas>` charts/diagrams that A2UI cannot express (do NOT use `sandbox_exec` unless the user asked for a downloadable file).
- Always pass `summary` (1–2 plain-text sentences) for Discord and notifications.
- Self-contained HTML with inline `<style>`, `<svg viewBox="...">` or `<canvas>`, and inline `<script>` only (no Markdown fences; external URLs/CDNs/Chart.js/D3/Plotly/fonts are rejected; only `data:` images work).
- Style with host CSS variables (`--text`, `--muted`, `--border`, `--accent`, `--surface`) so light/dark themes adapt cleanly; keep layouts compact (`<= 480px` tall).
- **Bidirectional `window.fleet` Bridge:**
  - `window.fleet.submit(action, payload, label)` — submits structured `{action, payload}` back to `#chat`.
  - `window.fleet.sendPrompt(text)` or `data-fleet-action="<prompt text>"` — sends a plain follow-up prompt.
  - `window.fleet.callTool(name, args)` — calls read-only MCP tools on MCP App cards (returns Promise).
  - `window.fleet.getTheme()` / `window.fleet.onThemeChange(fn)` — reads or subscribes to `"light"` / `"dark"` theme updates.
