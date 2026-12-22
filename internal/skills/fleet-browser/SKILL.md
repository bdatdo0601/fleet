---
name: fleet-browser
description: >-
  Use the single shared, prompt-free agent Chrome supervised by `fleet node` on
  CDP `http://127.0.0.1:9222` (with Playwright MCP and Chrome DevTools MCP
  attached to it). Use when starting, inspecting, or debugging browser
  automation, or resolving Chrome remote-debugging approval prompts and port
  conflicts.
---

# Shared Agent Browser (`fleet browser`)

`fleet node` supervises a single dedicated Chrome instance per Mac using a non-default `--user-data-dir` (`~/.local/state/fleet-node/chrome-profile`) and `--remote-debugging-port=9222`. Because it uses a non-default profile with an explicit debugging port, Chrome never triggers the repeated `"Allow remote debugging?"` approval dialog.

## Rules for All Agents

- **Always share the one Fleet-managed Chrome (`http://127.0.0.1:9222`).**
- **Never** launch a second Chrome instance, pass `channel: 'chrome'` to Playwright `launch()`, or use `--autoConnect` against the user's personal Chrome profile.
- **Playwright MCP & Chrome DevTools MCP:** Use the configured `playwright` (`http://127.0.0.1:8931/mcp`) or `chrome_devtools` (`--browserUrl http://127.0.0.1:9222`) MCP servers directly; both attach to the same running Chrome.
- **Headless / Fleet-spawned Antigravity sessions:** Do **not** invoke Antigravity's built-in `browser` subagent when no interactive Hub window is attached; call the `playwright` or `chrome_devtools` MCP tools directly instead.
- **Scripted Playwright (`playwright-core`):** Attach via `chromium.connectOverCDP('http://127.0.0.1:9222')`, create your own isolated context (`const ctx = await browser.newContext()`), and close only the context/pages you created (`await ctx.close()`). Never call `browser.close()`.
- **Multi-agent hygiene:** Do not navigate, mutate, or close tabs owned by other sessions.

## CLI Commands

- `fleet browser setup [--port 9222] [--profile DIR] [--all] [--no-start] [--json]` — install `fleet-browser`, wire Claude/Codex/Antigravity/Playwright MCP to the shared CDP endpoint, and start Chrome.
- `fleet browser status [--json]` — show state (`running`, `stopped`, `port_conflict`, `unavailable`), `cdp_url`, `ws_url`, `pid`, `tabs`, and conflict diagnostics.
- `fleet browser ensure [--port N] [--profile DIR] [--json]` (alias `start`) — enable and start the shared Chrome if stopped.
- `fleet browser open [URL] [--json]` — ensure Chrome is running and open a new tab.
- `fleet browser restart [--json]` — restart the managed Chrome instance.
- `fleet browser stop [--json]` — stop the managed Chrome and disable auto-restart.

## Extended MCP Tools (via `fleet_tool_call`)

Discover with `fleet_tools_search(query="browser")` and invoke with `fleet_tool_call`:
- `fleet_browser_status`
- `fleet_browser_ensure` (optional `open_url`)
- `fleet_browser_open` (`url`)
- `fleet_browser_restart`
- `fleet_browser_stop`

## Resolving `port_conflict`

If `fleet browser status` reports `port_conflict` on `127.0.0.1:9222`:
1. Check `conflict_reason`. If the user's personal Chrome has `chrome://inspect/#remote-debugging` enabled, ask the user to open `chrome://inspect/#remote-debugging` in their personal Chrome and uncheck/disable remote debugging to release port `9222`.
2. Never kill the user's personal Chrome. Once `:9222` is free, `fleet node` starts the prompt-free shared agent Chrome automatically (or run `fleet browser ensure`).
