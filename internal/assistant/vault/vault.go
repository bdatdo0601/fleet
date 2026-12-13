package vault

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/styleguide"
)

// Error is a vault error carrying an HTTP status code for API handlers.
type Error struct {
	Msg    string
	Status int
}

func (e *Error) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *Error) HTTPStatus() int { return cmp.Or(e.Status, http.StatusBadRequest) }

func newErr(msg string, status int) *Error {
	return &Error{Msg: msg, Status: cmp.Or(status, http.StatusBadRequest)}
}

// VaultSearchHit represents one search match in the Obsidian vault.
type VaultSearchHit struct {
	Vault   string  `json:"vault,omitempty"`
	Path    string  `json:"path"`
	Title   string  `json:"title"`
	Heading string  `json:"heading,omitempty"`
	Snippet string  `json:"snippet"`
	Score   float64 `json:"score,omitempty"`
}

// VaultFileInfo describes a file inside a mounted Obsidian vault for UI/sandbox import.
type VaultFileInfo struct {
	Vault     string `json:"vault,omitempty"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	MimeType  string `json:"mime_type"`
	IsImage   bool   `json:"is_image,omitempty"`
	ModTimeNs int64  `json:"-"`
}

// VaultTarget describes the resolved primary assistant vault and its auto-write policy.
type VaultTarget struct {
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	ReadOnly      bool     `json:"read_only,omitempty"`
	AutoWriteDirs []string `json:"auto_write_dirs,omitempty"`
}

// Vault manages path-jailed Markdown operations on an Obsidian vault or local assistant workspace.
type Vault struct {
	Root           string
	ExtraSkillDirs []string
	ExtraSkills    []PluginSkillBundle
	BuiltinSkills  map[string]string
}

// ResolveVaultRoot resolves configured (expanding ~) or defaults to fallbackRoot.
func ResolveVaultRoot(configured, fallbackRoot string) string {
	p := strings.TrimSpace(configured)
	if p == "" {
		return fallbackRoot
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	abs, err := filepath.Abs(p)
	if err == nil {
		return abs
	}
	return filepath.Clean(p)
}

// OpenVault returns a Vault rooted at dir (creating default agent files if missing).
func OpenVault(dir string, builtinSkills ...map[string]string) (*Vault, error) {
	if dir == "" {
		return nil, newErr("vault path is required", http.StatusBadRequest)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	v := &Vault{Root: abs}
	if len(builtinSkills) > 0 && len(builtinSkills[0]) > 0 {
		v.BuiltinSkills = maps.Clone(builtinSkills[0])
	}
	if err := v.EnsureScaffold(); err != nil {
		return nil, err
	}
	return v, nil
}

// ResolveJailedPath resolves cleanRel inside root, rejecting any symlink or parent traversal escaping root.
func ResolveJailedPath(root, cleanRel, escapeMsg string) (string, error) {
	rootClean := filepath.Clean(root)
	rootReal, err := filepath.EvalSymlinks(rootClean)
	if err != nil {
		rootReal = rootClean
	}
	full := filepath.Join(rootClean, cleanRel)
	cur := full
	for {
		if resolved, rErr := filepath.EvalSymlinks(cur); rErr == nil {
			relCheck, relErr := filepath.Rel(rootReal, resolved)
			if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
				return "", newErr(escapeMsg, http.StatusForbidden)
			}
			return full, nil
		}
		if fi, lErr := os.Lstat(cur); lErr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", newErr(escapeMsg, http.StatusForbidden)
		}
		if cur == rootClean {
			return full, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", newErr(escapeMsg, http.StatusForbidden)
		}
		cur = parent
	}
}

// ResolveRel validates and resolves a relative vault path without escaping Root.
func (v *Vault) ResolveRel(rel string) (string, string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", "", newErr("invalid path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", "", newErr("path must be relative and stay inside vault", http.StatusBadRequest)
	}
	clean := filepath.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", "", newErr("path must stay inside vault", http.StatusBadRequest)
	}
	full, err := ResolveJailedPath(v.Root, clean, "symlink escapes vault")
	if err != nil {
		return "", "", err
	}
	return filepath.ToSlash(clean), full, nil
}

// NormalizeVaultPrefix validates and normalizes a relative vault directory prefix.
func NormalizeVaultPrefix(prefix string) (string, error) {
	if strings.ContainsRune(prefix, 0) {
		return "", newErr("invalid prefix", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" {
		return "", nil
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("prefix must be relative and stay inside vault", http.StatusBadRequest)
	}
	slash := strings.ReplaceAll(trimmed, `\`, "/")
	clean := filepath.ToSlash(filepath.Clean(slash))
	if clean == "." {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", newErr("prefix must stay inside vault", http.StatusBadRequest)
	}
	return strings.Trim(clean, "/"), nil
}

// MatchVaultPrefix reports whether relPath sits under normPrefix (or equals it), case-insensitively.
func MatchVaultPrefix(relPath, normPrefix string) bool {
	p := strings.ToLower(strings.Trim(normPrefix, "/"))
	if p == "" {
		return true
	}
	rel := strings.ToLower(strings.Trim(filepath.ToSlash(relPath), "/"))
	return rel == p || strings.HasPrefix(rel, p+"/")
}

// IsRawVaultPath reports whether relPath sits inside the top-level raw/ directory.
func IsRawVaultPath(relPath string) bool {
	return MatchVaultPrefix(relPath, "raw")
}

// IsAutoWritable reports whether rel sits inside an auto-writable vault folder.
func IsAutoWritable(rel string, allowedDirs []string) bool {
	slash := filepath.ToSlash(strings.TrimPrefix(filepath.Clean(rel), "/"))
	top, _, _ := strings.Cut(slash, "/")
	if strings.EqualFold(top, "_tools") {
		return false
	}
	for _, d := range allowedDirs {
		if strings.EqualFold(strings.TrimSpace(d), top) {
			return true
		}
	}
	return false
}

// EnsureScaffold creates baseline _agent, _skills, raw, and wiki files only if missing.
func (v *Vault) EnsureScaffold() error {
	for _, dir := range []string{
		"_agent/memory/archive",
		"_skills",
		"_tools",
		"Daily",
		"Inbox",
		"raw",
		"raw/assets",
		"wiki",
		"wiki/sources",
		"wiki/entities",
		"wiki/concepts",
		"wiki/comparisons",
	} {
		if err := os.MkdirAll(filepath.Join(v.Root, dir), 0o755); err != nil {
			return err
		}
	}
	seeds := baselineScaffoldSeeds()
	maps.Copy(seeds, v.BuiltinSkills)
	for rel, content := range seeds {
		_, full, err := v.ResolveRel(rel)
		if err != nil {
			return err
		}
		if _, statErr := os.Stat(full); errors.Is(statErr, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func baselineScaffoldSeeds() map[string]string {
	return map[string]string{
		"_agent/SOUL.md": `# Fleet Always-On Assistant

You are the user's calm, concise always-on chief of staff running on the Fleet lighthouse.
- Prefer direct answers and short bullet points for mobile reading; never claim an action succeeded unless tool output confirmed it.
- Keep _agent/memory/REFLECTIONS.md and _skills concise; put engineering conventions in fleet memory.
- Check memory before spawn/merge/kill/PR/order/booking.
- Self-modify proactively: edit _agent/SOUL.md, HEARTBEAT.md, _skills/, or _tools/, update settings via assistant_config_*, or spawn a coding agent on the fleet repo for core Go/UI fixes.
`,
		"_agent/HEARTBEAT.md": `# Heartbeat Checklist
# Lines starting with # are comments. Add active checks below when ready.
# Example:
# - Check fleet_list_agents(state="waiting"); if any session has been waiting >10 minutes, send one concise notification.
`,
		styleguide.VaultRelPath: styleguide.DefaultGuide,
		"_agent/memory/REFLECTIONS.md": `# Reflections
_Condensed durable personal context and active projects._
`,
		"_agent/memory/OBSERVATIONS.md": `# Observations
_Append-only dated observation log maintained by the background Observer._
`,
		"_agent/memory/STREAM_PREFS.md": `# Event Stream Preferences
_Learned routing, escalation, and mute preferences distilled from your Digest actions and chat instructions._
`,
		"wiki/index.md": `# Wiki Index
_Content catalog of compiled knowledge pages in wiki/. Maintained on every ingest, filed query, and lint pass._

## Sources
## Entities
## Concepts
## Comparisons
`,
		"wiki/log.md": `# Wiki Log
_Append-only chronological record of wiki operations (## [YYYY-MM-DD] ingest|query|lint | Title)._
`,
		"_skills/lighthouse-self-config/SKILL.md": lighthouseSelfConfigSkill,
	}
}

const lighthouseSelfConfigSkill = `---
name: lighthouse-self-config
description: Decision matrix and playbook for choosing between assistant_config_*, mcp_*, host_*/host_exec, sandbox_*, and fleet_spawn_agent (lighthouse vs remote Macs), plus safe lighthouse host administration.
approval: required
tags: [lighthouse, ops, self-config, routing]
---
# Host Operations, Self-Config & Execution Routing

Pick the lightest, safest tool that actually has the permissions required. Never spawn a Fleet agent when a native tool can do the job, and never force ` + "`host_exec`" + ` to run package installs or service writes that Seatbelt blocks.

## 1. Decision Matrix — Pick the Right Tool

| Goal | Use This | Do NOT Use |
| --- | --- | --- |
| Change assistant settings, models (` + "`default_chat`" + `, ` + "`fast`" + `, ` + "`heartbeat`" + `, ` + "`frontier`" + `, ` + "`observer`" + `, ` + "`reflector`" + `, ` + "`decision`" + `), aliases, ` + "`routing`" + `, ` + "`zdr`" + `, quiet hours, ` + "`sandbox`" + `, ` + "`local_llm`" + `, ` + "`transcribe`" + `, ` + "`discord`" + `, ` + "`notifications`" + `, or ` + "`channel_model`" + ` (` + "`host_access`" + ` and ` + "`auto_approve`" + ` are Settings/CLI-only) | ` + "`assistant_config_get`" + ` -> ` + "`assistant_config_update`" + ` | ` + "`host_*`" + ` (` + "`assistant.json`" + ` is hard-denied) or ` + "`fleet_spawn_agent`" + ` |
| Add, update, restart, test, remove, or OAuth-connect MCP servers (` + "`mcp_servers`" + `) | ` + "`mcp_list`" + `, ` + "`onepassword_list_items`" + `/` + "`onepassword_get_item_meta`" + `, ` + "`mcp_configure`" + `, ` + "`mcp_oauth_connect`" + `, ` + "`mcp_restart`" + `, ` + "`mcp_test`" + `, ` + "`mcp_remove`" + ` | ` + "`assistant_config_update`" + `, ` + "`host_*`" + `, or spawning an agent (unless a stdio MCP binary itself must be installed on the host) |
| Read lighthouse logs or files inside a configured ` + "`host_access.paths`" + ` mount (e.g. ` + "`~/.fleet/*.log`" + `, ` + "`~/.config/...`" + `) | ` + "`host_list_dir`" + `, ` + "`host_read_file`" + ` | ` + "`fleet_spawn_agent`" + ` or ` + "`host_exec`" + ` with ` + "`cat`" + ` |
| Small targeted edit to a file inside a configured ` + "`read_write`" + ` ` + "`host_access.paths`" + ` mount | ` + "`host_edit_file`" + ` / ` + "`host_write_file`" + ` | ` + "`fleet_spawn_agent`" + ` |
| Quick read-only check on the **lighthouse** (` + "`ls`" + `, ` + "`rg`" + `, ` + "`grep`" + `, ` + "`find`" + `, ` + "`head`" + `, ` + "`tail`" + `, ` + "`git status/diff/log`" + `, ` + "`brew list/info/outdated/services list`" + `, ` + "`which`" + `, ` + "`df`" + `, ` + "`du`" + `, ` + "`sw_vers`" + `, ` + "`uname`" + `) | ` + "`host_exec`" + ` with ` + "`argv`" + ` (no ` + "`command`" + `, ` + "`writable=false`" + `, ` + "`network=false`" + `) — Tier 0 auto-runs when ` + "`auto_allow_read_exec=true`" + ` | ` + "`fleet_spawn_agent`" + ` |
| Quick single-shot lighthouse check outside Tier 0 (e.g. ` + "`uv --version`" + `, ` + "`node --version`" + `, ` + "`python3 --version`" + `, ` + "`fleet status`" + `) or a write strictly inside ` + "`/tmp`" + ` or a ` + "`read_write`" + ` mount | ` + "`host_exec`" + ` (Tier 1, HITL-approved; set ` + "`writable=true`" + ` only for ` + "`/tmp`" + ` or ` + "`read_write`" + ` mounts, ` + "`network=true`" + ` only for read-only probes) | ` + "`host_exec`" + ` for package installs/upgrades or writes outside ` + "`read_write`" + ` mounts |
| Install or upgrade **lighthouse** CLIs/packages/runtimes (` + "`brew install/upgrade`" + `, ` + "`uv self update`" + `, ` + "`nvm`" + `/` + "`node`" + `, ` + "`python`" + `, ` + "`ffmpeg`" + `, ` + "`whisper-cli`" + `, ` + "`ollama pull`" + `), fix/restart LaunchAgents, troubleshoot stdio MCP runtimes, or run ` + "`fleet sync`" + ` / ` + "`worker-install`" + ` / ` + "`assistant user update`" + ` | ` + "`fleet_spawn_agent`" + ` targeting the **lighthouse** device (` + "`device=\"<lh>\"`" + `, ` + "`harness=\"agy\"`" + `, ` + "`repo_path=\"~\"`" + `, ` + "`policy=\"auto\"`" + `) | ` + "`host_exec`" + ` (Seatbelt blocks writes to ` + "`/opt/homebrew`" + `, ` + "`~/.local/bin`" + `, ` + "`~/.nvm`" + `, LaunchAgents; use ` + "`host_request_path_access`" + ` to propose folder ACLs) |
| Software repo coding, git branches/PRs, test suites, or inspecting/configuring a **remote Mac** (` + "`laptop`" + `, ` + "`office`" + `) | Check ` + "`fleet_providers`" + ` & ` + "`fleet_list_agents`" + ` first (reuse via ` + "`fleet_follow_up`" + `/` + "`fleet_ask_agent`" + `/` + "`fleet_watch_agent`" + `) and ` + "`fleet_list_paths`" + `; otherwise ` + "`fleet_spawn_agent`" + ` targeting that workstation Mac (` + "`policy=\"auto\"`" + `) | ` + "`host_*`" + `/` + "`host_exec`" + ` (lighthouse-only) or spawning on the lighthouse for normal repo coding |
| Process chat uploads (` + "`/work/in/`" + `), convert/generate files (PDF, DOCX, XLSX, PPTX, CSV, OCR, media), run skill scripts, or install **sandbox** Python/Debian packages | ` + "`sandbox_exec`" + `, ` + "`sandbox_read_file`" + `, ` + "`sandbox_write_file`" + `, ` + "`sandbox_publish_file`" + `, ` + "`sandbox_vault_bridge`" + `, ` + "`sandbox_install_packages`" + ` | ` + "`fleet_spawn_agent`" + ` (for file tasks or sandbox packages) or ` + "`sandbox_exec`" + ` for inline ` + "`#chat`" + ` charts (use ` + "`render_widget`" + ` unless user asked for a downloadable file) |
| Obsidian notes, assistant skills, shared engineering memory, Fleet health/events, plugin integrations, or authenticated API calls | ` + "`vault_*`" + `, ` + "`skill_*`" + `, ` + "`fleet_memory_*`" + `, ` + "`fleet_system_health`" + `, ` + "`fleet_events_list`" + `, external ` + "`mcp__*`" + ` tools, ` + "`onepassword_*`" + ` + ` + "`http_request_with_credential`" + ` | ` + "`host_exec`" + ` or ` + "`fleet_spawn_agent`" + ` |

## 2. Hard Limits of ` + "`host_exec`" + ` (Seatbelt Sandbox)
Know these before calling ` + "`host_exec`" + `:
- **Lighthouse only:** ` + "`host_exec`" + ` and ` + "`host_*`" + ` file tools ONLY run on the lighthouse host, never on ` + "`laptop`" + ` or ` + "`office`" + `.
- **Write jail is strict:** Even with ` + "`writable=true`" + ` and ` + "`network=true`" + `, macOS Seatbelt **kernel-denies all writes outside ` + "`/tmp`" + ` and configured ` + "`read_write`" + ` ` + "`host_access.paths`" + ` mounts**.
  - Therefore ` + "`brew install/upgrade`" + `, ` + "`uv self update`" + `, ` + "`npm install -g`" + `, ` + "`nvm install`" + `, ` + "`pip install`" + `, ` + "`ollama pull`" + `, editing unmounted repos, setuid ` + "`ps`" + `, and ` + "`launchctl`" + ` (IPC blocked by deny-default Seatbelt) **cannot succeed** in ` + "`host_exec`" + `.
  - **Never** retry a package install or upgrade with ` + "`host_exec(..., writable=true, network=true)`" + `. If the user asks to do it directly without spawning an agent, explain that Seatbelt blocks host package/system writes and either request approval to spawn the lighthouse worker or give the exact command for them to run.
- **Secrets are hard-denied:** ` + "`~/.fleet/assistant.json`" + `, ` + "`assistant.db*`" + `, ` + "`op-service-account.token`" + `, ` + "`edge.token`" + `, ` + "`agents.json`" + `, ` + "`slacker.json`" + `, ` + "`tls/`" + `, ` + "`pki/`" + `, ` + "`~/.ssh`" + `, ` + "`~/.aws`" + `, ` + "`~/.kube`" + `, Keychains, and 1Password stores are always blocked. Use ` + "`assistant_config_get`" + `, ` + "`mcp_list`" + `, or ` + "`onepassword_*`" + ` instead.
- **Inspect first, spawn only when needed:** Before spawning a lighthouse worker to debug something, check ` + "`fleet_system_health`" + `, ` + "`fleet_events_list`" + `, ` + "`host_read_file`" + ` (e.g. ` + "`fleet-logs`" + `), or Tier-0 ` + "`host_exec`" + ` (` + "`argv`" + `) first so you only spawn when a real host mutation or deep investigation outside ` + "`host_access`" + ` is required.

## 3. Lighthouse Worker Playbook (` + "`fleet_spawn_agent`" + ` on Lighthouse)

### Pre-Flight & Offline Handling
- Check the ` + "`Lighthouse Host Worker`" + ` section in the system prompt for the lighthouse device name (e.g. ` + "`lighthouse`" + `) and online status.
- If the lighthouse node is **offline**, tell the user to run ` + "`fleet node install`" + ` on the lighthouse.

### Spawn Parameters
- ` + "`device`" + `: the lighthouse device name shown in ` + "`Lighthouse Host Worker`" + ` (e.g. ` + "`\"lighthouse\"`" + `).
- ` + "`harness`" + `: ` + "`\"agy\"`" + ` (default on the lighthouse unless the user explicitly asks for ` + "`\"claude\"`" + ` or ` + "`\"codex\"`" + `).
- ` + "`repo_path`" + `: ` + "`\"~\"`" + ` (or the specific host directory if appropriate).
- ` + "`policy`" + `: ` + "`\"auto\"`" + ` unless the user requests another policy.

### Prompt Guidelines for the Spawned Worker
- Prefer idempotent, non-interactive commands (` + "`brew install <pkg>`" + `, ` + "`brew upgrade <pkg>`" + `, ` + "`uv self update`" + `, or official non-interactive installers) and ask the worker to verify with ` + "`which <bin> && <bin> --version`" + `.
- Explicitly instruct the worker **never** to read, print, or modify secret files (` + "`~/.fleet/op-service-account.token`" + `, ` + "`~/.fleet/assistant.db`" + `, ` + "`~/.fleet/assistant.json`" + `, OAuth tokens) and **not** to restart ` + "`fleet serve`" + ` unless explicitly requested.
- Keep scope minimal and ask for a concise summary of what changed.

### After Completion & Cleanup
- When the watch wakes you on ` + "`idle`" + `, call ` + "`fleet_session_artifacts(kind=\"transcript\", final_only=true)`" + ` (or ` + "`fleet_inspect_agent`" + `) if you need the full untruncated report.
- For newly installed or upgraded stdio MCP binaries, ` + "`MCPManager`" + ` automatically searches ` + "`/opt/homebrew/bin`" + `, ` + "`~/.local/bin`" + `, and common Node/Python shims — call ` + "`mcp_restart`" + ` (for an already-configured server to pick up new capabilities), ` + "`mcp_test`" + `, or ` + "`mcp_configure`" + ` directly without restarting ` + "`fleet serve`" + `.
- Once the work is verified and no follow-up is needed, clean up the spawned session via ` + "`fleet_kill_agent`" + ` (requires user approval).

### Approval Policy
- Spawning a worker on the lighthouse is only allowed during direct user chat and **always** pauses for explicit user approval (never bypassed by ` + "`auto_approve`" + `).

## 4. Remote Mac Delegation Rules (` + "`laptop`" + `, ` + "`office`" + `, etc.)
- Call ` + "`fleet_list_agents`" + ` first — if an active session is already open in the target repo/device, follow up or watch it (` + "`fleet_follow_up`" + `, ` + "`fleet_ask_agent`" + `, ` + "`fleet_session_artifacts`" + `, ` + "`fleet_watch_agent`" + `) instead of spawning a duplicate.
- Call ` + "`fleet_list_paths`" + ` when unsure which Mac has a repo or what its path is.
- Spawn with ` + "`policy: \"auto\"`" + ` unless the user requests another policy, and clean up finished spawned sessions with ` + "`fleet_kill_agent`" + ` (approval-gated).
`

// ReadFile reads a markdown or text file inside the vault.
func (v *Vault) ReadFile(rel string) (string, error) {
	b, err := v.ReadFileBytes(rel, 0)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ReadFileBytes reads raw bytes from a file inside the vault, enforcing an optional maxBytes cap.
func (v *Vault) ReadFileBytes(rel string, maxBytes int64) ([]byte, error) {
	_, full, err := v.ResolveRel(rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, newErr(fmt.Sprintf("file %q not found", rel), http.StatusNotFound)
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, newErr(fmt.Sprintf("%q is a directory", rel), http.StatusBadRequest)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, newErr(fmt.Sprintf("file %q (%d bytes) exceeds %d byte limit", rel, info.Size(), maxBytes), http.StatusRequestEntityTooLarge)
	}
	return os.ReadFile(full)
}

// WriteFile writes content to rel inside the vault, creating parent directories.
func (v *Vault) WriteFile(rel, content string) (string, error) {
	norm, full, err := v.ResolveRel(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return "", err
	}
	return norm, nil
}

// AppendFile appends a line/block to rel inside the vault.
func (v *Vault) AppendFile(rel, addition string) (string, error) {
	norm, full, err := v.ResolveRel(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	existing, err := os.ReadFile(full)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var b strings.Builder
	b.Write(existing)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(strings.TrimRight(addition, "\n"))
	b.WriteByte('\n')
	if err := os.WriteFile(full, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return norm, nil
}

// CheckDeletableFile verifies that norm/full is an existing non-directory file.
func CheckDeletableFile(norm, full string) error {
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return newErr(fmt.Sprintf("file %q not found", norm), http.StatusNotFound)
		}
		return err
	}
	if info.IsDir() {
		return newErr(fmt.Sprintf("%q is a directory", norm), http.StatusBadRequest)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if st, sErr := os.Stat(full); sErr == nil && st.IsDir() {
			return newErr(fmt.Sprintf("%q is a directory", norm), http.StatusBadRequest)
		}
	}
	return nil
}

// DeleteFile removes one non-directory file inside the vault.
func (v *Vault) DeleteFile(rel string) (string, error) {
	norm, full, err := v.ResolveRel(rel)
	if err != nil {
		return "", err
	}
	if err := CheckDeletableFile(norm, full); err != nil {
		return "", err
	}
	if err := os.Remove(full); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", newErr(fmt.Sprintf("file %q not found", norm), http.StatusNotFound)
		}
		return "", err
	}
	return norm, nil
}

// NonEmptyBody reports whether a markdown file has non-comment, non-heading content.
func NonEmptyBody(content string) bool {
	for line := range strings.SplitSeq(content, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "_") {
			continue
		}
		return true
	}
	return false
}

// ListFilesWithPrefix lists regular files under prefix matching optional query, sorted newest first.
func (v *Vault) ListFilesWithPrefix(prefix, query string, limit int) ([]VaultFileInfo, error) {
	normPrefix, err := NormalizeVaultPrefix(prefix)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	var out []VaultFileInfo
	err = filepath.WalkDir(v.Root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == ".obsidian" || name == ".trash" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, rErr := filepath.Rel(v.Root, path)
		if rErr == nil {
			slashRel := filepath.ToSlash(rel)
			if !MatchVaultPrefix(slashRel, normPrefix) {
				return nil
			}
			if needle == "" || strings.Contains(strings.ToLower(slashRel), needle) {
				if info, iErr := d.Info(); iErr == nil {
					mimeType := DetectFileMIME(name, "", ReadHeadSample(path, 256))
					out = append(out, VaultFileInfo{
						Path:      slashRel,
						Name:      name,
						SizeBytes: info.Size(),
						MimeType:  mimeType,
						IsImage:   IsSafeInlineImageMIME(mimeType),
						ModTimeNs: info.ModTime().UnixNano(),
					})
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModTimeNs != out[j].ModTimeNs {
			return out[i].ModTimeNs > out[j].ModTimeNs
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// IsSafeInlineImageMIME reports whether m is a safe inline raster/GIF image MIME type (excluding SVG).
func IsSafeInlineImageMIME(m string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.Split(m, ";")[0]))
	switch base {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

var extraMIMEByExt = map[string]string{
	".aac":  "audio/aac",
	".csv":  "text/csv; charset=utf-8",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".flac": "audio/flac",
	".json": "application/json; charset=utf-8",
	".m4a":  "audio/mp4",
	".md":   "text/markdown; charset=utf-8",
	".mp3":  "audio/mpeg",
	".ogg":  "audio/ogg",
	".opus": "audio/opus",
	".pdf":  "application/pdf",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".wav":  "audio/wav",
	".webm": "audio/webm",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
}

// DetectFileMIME infers a file's MIME type from extension, header hint, and an optional leading byte sample.
func DetectFileMIME(name, headerMIME string, sample []byte) string {
	ext := strings.ToLower(filepath.Ext(name))
	if m, ok := extraMIMEByExt[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	if cleanHdr := strings.TrimSpace(strings.Split(headerMIME, ";")[0]); cleanHdr != "" && cleanHdr != "application/octet-stream" {
		return cleanHdr
	}
	if len(sample) > 0 {
		return http.DetectContentType(sample)
	}
	return "application/octet-stream"
}

// ReadHeadSample reads up to maxBytes from the beginning of path, returning nil on open errors.
func ReadHeadSample(path string, maxBytes int) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxBytes)
	n, _ := io.ReadFull(f, buf)
	return buf[:n]
}

// TruncateUTF8Bytes truncates s to at most maxBytes without splitting a UTF-8 rune.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// TruncateText truncates s to at most maxLen bytes and appends "..." when truncated.
func TruncateText(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return strings.TrimSpace(TruncateUTF8Bytes(s, maxLen)) + "..."
}
