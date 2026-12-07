---
name: credentials-and-mcp
description: 1Password op:// proxy, HTTP/stdio MCPs, Google Workspace OAuth 2.1, and Calendar fromGmail.
tags: [1password, mcp, oauth, google-workspace, calendar]
---
# 1Password Credentials, External MCPs & Google Workspace

## 1. Zero-Exposure 1Password (`creds.*`)
- Use `onepassword_list_items`, `onepassword_get_item_meta`, `credential_list_aliases`, `http_request_with_credential`, and `onepassword_store_item` without ever requesting or displaying plaintext secrets.
- Fetch authenticated binary attachments or API exports directly into sandbox `/work/in/` (e.g., Gmail PDFs via `gmail.googleapis.com/gmail/v1/users/me/messages/{id}/attachments/{attId}` with `decode_json_base64_field="data"`, Drive files, or GitHub CI log zips) using `http_request_with_credential` with `oauth_server` (e.g. `"google-gmail"`) or `alias` and `save_to_sandbox="in/<filename>"`.

## 2. Managing External & On-Demand MCPs (`mcp_admin.*`)
- Use `mcp_list`, `mcp_activate`, `mcp_restart`, `mcp_configure`, `mcp_oauth_connect`, `mcp_test`, and `mcp_remove`.
- Pass secrets only via `op://` in `env_refs`, `header_refs`, or `oauth.client_secret_op_ref`.
- When auditing context bloat, keep core everyday MCPs on `load_mode: "default"` and move specialized MCPs to `load_mode: "on_demand"` bound via `mcp_servers: [...]` in focused `SKILL.md` frontmatter.
- Call `mcp_restart` to reconnect a stdio/HTTP MCP server and re-discover updated capabilities without restarting `fleet serve`.

## 3. Google Workspace Official MCP & Calendar Invites
- Configure official Google Workspace MCPs with `transport: "http"` and primary `/mcp/v1` endpoints (`https://gmailmcp.googleapis.com/mcp/v1`, `https://calendarmcp.googleapis.com/mcp/v1`, `https://drivemcp.googleapis.com/mcp/v1` — Fleet supports form elicitation natively) plus `oauth: {"enabled":true,"provider":"google","client_id":"...","client_secret_op_ref":"op://...","scopes":[...]}` (NOT stdio wrappers like `uvx workspace-mcp`).
- Call `mcp_oauth_connect` to attach an interactive sign-in card in `#chat` whenever OAuth sign-in or re-authorization is needed.
- **Google Calendar `fromGmail` Reservations:** Auto-imported reservation events (`eventType: "fromGmail"`, flights/hotels) reject adding external attendees via `update_event`. Instead, inspect `eventType` or call `create_event` with the original title, times, location, confirmation details, and `attendees` (skipping events where the recipient is already organizer/attendee), or email the itinerary via `google-gmail`.
