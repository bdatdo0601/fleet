---
name: credentials-and-mcp
description: Domain-scoped MCP vs. plugin routing, 1Password op:// proxy, and OAuth 2.1 HTTP MCP setup.
tags: [1password, mcp, oauth, plugins, domain-scope]
---
# 1Password Credentials, MCPs & Domain Scope

## 1. Domain Scope: Ad-Hoc MCP vs. Plugin
Before configuring a new integration, check the 4-question domain test:
1. **Account/trust boundary:** Does it bind to the same personal or workspace account as an installed plugin (e.g., personal services -> a personal/domain plugin, Slack -> `slacker`)?
2. **State or events:** Does it need polling, webhooks, caching, or local storage?
3. **Domain UI or cross-entity logic:** Will it feed a plugin UI or combine with domain data?
4. **Domain quirks:** Does it carry opinionated workflow rules or provider workarounds?

- **0–1 yes (stateless / low-ceremony):** Self-configure directly with `mcp_configure` (set `exposure`, `load_mode: "on_demand"` for specialized tools, `approval_policy`, and optional `_skills/<slug>/SKILL.md`).
- **2+ yes (account-bound / stateful / UI-backed):** Recommend extending a matching installed plugin (such as a personal-account domain plugin for `gsuite`, `doordash`, `github`, or `home`, or `slacker` for Slack) or building a new Fleet plugin. Offer to spawn a coding agent (`fleet_spawn_agent`) on that plugin repo, or wire a temporary ad-hoc MCP only if immediate interim access is requested.

## 2. Zero-Exposure 1Password (`creds.*`)
- Use `onepassword_list_items`, `onepassword_get_item_meta`, `credential_list_aliases`, `http_request_with_credential`, and `onepassword_store_item` without ever requesting or displaying plaintext secrets.
- Fetch authenticated binary attachments or API exports directly into sandbox `in/` using `http_request_with_credential` with `oauth_server` or `alias` and `save_to_sandbox="in/<filename>"` (and `decode_json_base64_field` when the API wraps binary payloads in base64 JSON).

## 3. Managing External & On-Demand MCPs (`mcp_admin.*`)
- Use `mcp_list`, `mcp_activate`, `mcp_restart`, `mcp_configure`, `mcp_oauth_connect`, `mcp_test`, and `mcp_remove`.
- Pass secrets only via `op://` in `env_refs`, `header_refs`, or `oauth.client_secret_op_ref`.
- Keep core everyday MCPs on `load_mode: "default"` and move specialized MCPs to `load_mode: "on_demand"` bound via `mcp_servers: [...]` in focused `SKILL.md` frontmatter.
- Call `mcp_restart` to reconnect a stdio/HTTP MCP server and re-discover updated capabilities without restarting `fleet serve`.

## 4. OAuth 2.1 HTTP MCPs & Form Elicitation
- Prefer native `transport: "http"` endpoints with `oauth` (`enabled: true`, `provider`, `client_id` / `client_id_op_ref`, `client_secret_op_ref`, `scopes`) over local stdio wrappers; Fleet handles PKCE and MCP form elicitation natively.
- Call `mcp_oauth_connect` to attach an interactive sign-in card in `#chat` whenever OAuth sign-in or re-authorization is needed.
