package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/styleguide"
)

var vaultGitLocks sync.Map // map[string]*sync.Mutex

func vaultGitMutex(root string) *sync.Mutex {
	clean := filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	actual, _ := vaultGitLocks.LoadOrStore(clean, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

const skillProvenanceFile = ".fleet-skill.json"

var skillSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Skill describes one SKILL.md bundle inside <vault>/_skills/<name>/SKILL.md.
type Skill struct {
	Name            string           `json:"name"`
	Description     string           `json:"description"`
	PluginName      string           `json:"plugin_name,omitempty"`
	Exposure        string           `json:"exposure,omitempty"`
	RequirePersonal *bool            `json:"require_personal,omitempty"`
	Model           string           `json:"model,omitempty"`
	Approval        string           `json:"approval,omitempty"`
	SyncToFleet     bool             `json:"sync_to_fleet,omitempty"`
	FleetTags       []string         `json:"fleet_tags,omitempty"`
	FleetDelivery   string           `json:"fleet_delivery,omitempty"`
	FleetRepos      []string         `json:"fleet_repos,omitempty"`
	LocalMCPServers []string         `json:"local_mcp_servers,omitempty"`
	Tags            []string         `json:"tags,omitempty"`
	MCPServers      []string         `json:"mcp_servers,omitempty"`
	Path            string           `json:"path"`
	Content         string           `json:"content,omitempty"`
	Files           []string         `json:"files,omitempty"`
	Source          *SkillProvenance `json:"source,omitempty"`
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
}

// ResolveVaultRoot resolves cfg.VaultPath (expanding ~) or defaults to fallbackRoot.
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
func OpenVault(dir string) (*Vault, error) {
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
	if err := v.EnsureScaffold(); err != nil {
		return nil, err
	}
	return v, nil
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
	full, err := resolveJailedPath(v.Root, clean, "symlink escapes vault")
	if err != nil {
		return "", "", err
	}
	return filepath.ToSlash(clean), full, nil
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

// EnsureScaffold creates baseline _agent and _skills files only if missing.
func (v *Vault) EnsureScaffold() error {
	for _, dir := range []string{"_agent/memory/archive", "_skills", "_tools", "Daily", "Inbox"} {
		if err := os.MkdirAll(filepath.Join(v.Root, dir), 0o755); err != nil {
			return err
		}
	}
	seeds := map[string]string{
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
		"_skills/lighthouse-self-config/SKILL.md": `---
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
`,
		"_skills/fleet-session-supervisor/SKILL.md": fleetSessionSupervisorSkill,
		"_skills/generative-ui/SKILL.md":            generativeUISkill,
		"_skills/self-extension/SKILL.md":           selfExtensionSkill,
		"_skills/fleet-ops-routing/SKILL.md":        fleetOpsRoutingSkill,
		"_skills/credentials-and-mcp/SKILL.md":      credentialsAndMCPSkill,
	}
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

func checkDeletableFile(norm, full string) error {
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
	if err := checkDeletableFile(norm, full); err != nil {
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

func appendUniqueString(dst []string, item string) []string {
	if item == "" || slices.Contains(dst, item) {
		return dst
	}
	return append(dst, item)
}

// ParseSkillFrontmatter extracts metadata from a SKILL.md file's YAML frontmatter.
func ParseSkillFrontmatter(slug, content string) Skill {
	sk := Skill{Name: slug}
	trimmed := strings.TrimSpace(content)
	if !strings.HasPrefix(trimmed, "---") {
		return sk
	}
	rest := strings.TrimPrefix(trimmed, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	fm, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return sk
	}
	listField := ""
	for line := range strings.SplitSeq(fm, "\n") {
		raw := strings.TrimSpace(line)
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if listField != "" && strings.HasPrefix(raw, "- ") {
			appendFrontmatterListItem(&sk, listField, strings.Trim(strings.TrimSpace(raw[2:]), `"'`))
			continue
		}
		listField = ""
		k, val, ok := strings.Cut(raw, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		listField = applyFrontmatterField(&sk, k, val)
	}
	return sk
}

func appendFrontmatterListItem(sk *Skill, field, item string) {
	switch field {
	case "tags":
		if item != "" {
			sk.Tags = append(sk.Tags, item)
		}
	case "mcp_servers":
		sk.MCPServers = appendUniqueString(sk.MCPServers, strings.ToLower(item))
	case "local_mcp_servers":
		sk.LocalMCPServers = appendUniqueString(sk.LocalMCPServers, strings.ToLower(item))
	case "fleet_tags":
		sk.FleetTags = appendUniqueString(sk.FleetTags, strings.ToLower(item))
	case "fleet_repos":
		sk.FleetRepos = appendUniqueString(sk.FleetRepos, strings.ToLower(item))
	}
}

func parseFrontmatterList(val string, lower bool) []string {
	val = strings.Trim(val, "[]")
	var out []string
	for s := range strings.SplitSeq(val, ",") {
		clean := strings.Trim(strings.TrimSpace(s), `"'`)
		if lower {
			clean = strings.ToLower(clean)
		}
		out = appendUniqueString(out, clean)
	}
	return out
}

func applyFrontmatterField(sk *Skill, k, val string) string {
	switch k {
	case "name":
		if val != "" {
			sk.Name = val
		}
	case "description":
		sk.Description = val
	case "model":
		sk.Model = val
	case "approval":
		sk.Approval = val
	case "exposure":
		clean := strings.ToLower(strings.TrimSpace(val))
		if clean == ExposureAssistantOnly || clean == ExposurePersonalDevices || clean == ExposureAllDevices || clean == ExposureTagged {
			sk.Exposure = clean
		}
	case "require_personal":
		if strings.EqualFold(val, "true") {
			v := true
			sk.RequirePersonal = &v
		} else if strings.EqualFold(val, "false") {
			v := false
			sk.RequirePersonal = &v
		}
	case "sync_to_fleet":
		sk.SyncToFleet = strings.EqualFold(val, "true")
	case "fleet_delivery":
		clean := strings.ToLower(strings.TrimSpace(val))
		if clean == "mcp" || clean == "disk" {
			sk.FleetDelivery = clean
		}
	default:
		return applyFrontmatterListField(sk, k, val)
	}
	return ""
}

func applyFrontmatterListField(sk *Skill, k, val string) string {
	switch k {
	case "fleet_tags":
		if val == "" {
			return "fleet_tags"
		}
		for _, t := range parseFrontmatterList(val, true) {
			sk.FleetTags = appendUniqueString(sk.FleetTags, t)
		}
	case "fleet_repos":
		if val == "" {
			return "fleet_repos"
		}
		for _, r := range parseFrontmatterList(val, true) {
			sk.FleetRepos = appendUniqueString(sk.FleetRepos, r)
		}
	case "local_mcp_servers":
		if val == "" {
			return "local_mcp_servers"
		}
		for _, srv := range parseFrontmatterList(val, true) {
			sk.LocalMCPServers = appendUniqueString(sk.LocalMCPServers, srv)
		}
	case "tags":
		if val == "" {
			return "tags"
		}
		sk.Tags = append(sk.Tags, parseFrontmatterList(val, false)...)
	case "mcp_servers":
		if val == "" {
			return "mcp_servers"
		}
		for _, srv := range parseFrontmatterList(val, true) {
			sk.MCPServers = appendUniqueString(sk.MCPServers, srv)
		}
	}
	return ""
}

// MatchSkillForNodeWithProfile enforces exposure/personal ceilings before matching tags for delivery ("mcp" or "disk").
func MatchSkillForNodeWithProfile(sk Skill, effectiveTags []string, isPersonal bool) (bool, string) {
	switch sk.Exposure {
	case ExposureAssistantOnly:
		return false, ""
	case ExposurePersonalDevices:
		if !isPersonal {
			return false, ""
		}
	}
	if sk.RequirePersonal != nil && *sk.RequirePersonal && !isPersonal {
		return false, ""
	}
	if sk.SyncToFleet {
		return true, cmp.Or(sk.FleetDelivery, "disk")
	}
	if len(sk.FleetTags) == 0 {
		return false, ""
	}
	for _, want := range sk.FleetTags {
		if want == "*" {
			return true, cmp.Or(sk.FleetDelivery, "mcp")
		}
		for _, have := range effectiveTags {
			if strings.EqualFold(strings.TrimSpace(have), strings.TrimSpace(want)) {
				return true, cmp.Or(sk.FleetDelivery, "mcp")
			}
		}
	}
	return false, ""
}

func (v *Vault) extraSkillDirMap() map[string]string {
	if v == nil || len(v.ExtraSkillDirs) == 0 {
		return nil
	}
	out := make(map[string]string)
	for _, rawDir := range v.ExtraSkillDirs {
		dir := filepath.Clean(strings.TrimSpace(rawDir))
		if dir == "" || dir == "." {
			continue
		}
		slug := strings.ToLower(strings.TrimSpace(filepath.Base(dir)))
		if !skillSlugRE.MatchString(slug) {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil && !info.IsDir() {
			if _, exists := out[slug]; !exists {
				out[slug] = dir
			}
		}
	}
	return out
}

func (v *Vault) extraSkillBundleMap() map[string]PluginSkillBundle {
	if v == nil || len(v.ExtraSkills) == 0 {
		return nil
	}
	out := make(map[string]PluginSkillBundle, len(v.ExtraSkills))
	for _, b := range v.ExtraSkills {
		slug := strings.ToLower(strings.TrimSpace(b.Slug))
		if !skillSlugRE.MatchString(slug) || strings.TrimSpace(b.Content) == "" {
			continue
		}
		if _, exists := out[slug]; !exists {
			b.Slug = slug
			out[slug] = b
		}
	}
	return out
}

func applyPluginSkillBundleDefaults(sk Skill, b PluginSkillBundle) Skill {
	sk.PluginName = b.PluginName
	if sk.Exposure == "" && b.Exposure != "" {
		sk.Exposure = b.Exposure
	}
	if sk.RequirePersonal == nil && b.RequirePersonal != nil {
		sk.RequirePersonal = cloneBoolPtr(b.RequirePersonal, nil)
	}
	return sk
}

func sortedSkillBundleFileKeys(files map[string]string) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for k := range files {
		if clean, err := validateSkillSubpath(k); err == nil {
			out = append(out, clean)
		}
	}
	slices.Sort(out)
	return out
}

func readExtraSkillFile(dir, relFile string) (string, error) {
	sub := "SKILL.md"
	if trimmed := strings.TrimSpace(relFile); trimmed != "" && trimmed != "SKILL.md" {
		cleanSub, err := validateSkillSubpath(trimmed)
		if err != nil {
			return "", err
		}
		sub = cleanSub
	}
	full := filepath.Join(dir, filepath.FromSlash(sub))
	info, err := os.Lstat(full)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return "", newErr("invalid plugin skill file", http.StatusBadRequest)
	}
	if info.Size() > maxSkillFileBytes {
		return "", newErr(fmt.Sprintf("skill file %s exceeds %d byte limit", sub, maxSkillFileBytes), http.StatusBadRequest)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ListSkills returns metadata for all _skills/*/SKILL.md files and installed plugin skills.
func (v *Vault) ListSkills() ([]Skill, error) {
	skillsDir := filepath.Join(v.Root, "_skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []Skill
	seen := make(map[string]bool)
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		slug := ent.Name()
		rel := "_skills/" + slug + "/SKILL.md"
		content, rErr := v.ReadFile(rel)
		if rErr != nil {
			continue
		}
		sk := ParseSkillFrontmatter(slug, content)
		sk.Name = slug
		sk.Path = rel
		sk.Files = v.listSkillFiles(slug)
		sk.Source = v.readSkillProvenance(slug)
		seen[strings.ToLower(slug)] = true
		out = append(out, sk)
	}
	for slug, dir := range v.extraSkillDirMap() {
		if seen[slug] {
			continue
		}
		content, rErr := readExtraSkillFile(dir, "SKILL.md")
		if rErr != nil {
			continue
		}
		sk := ParseSkillFrontmatter(slug, content)
		sk.Name = slug
		sk.Path = "_skills/" + slug + "/SKILL.md"
		sk.Files = listFilesInSkillDir(dir)
		seen[slug] = true
		out = append(out, sk)
	}
	for slug, b := range v.extraSkillBundleMap() {
		if seen[slug] {
			continue
		}
		sk := applyPluginSkillBundleDefaults(ParseSkillFrontmatter(slug, b.Content), b)
		sk.Name = slug
		sk.Path = "_skills/" + slug + "/SKILL.md"
		sk.Files = sortedSkillBundleFileKeys(b.Files)
		seen[slug] = true
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetSkill reads one skill bundle including full Markdown content.
func (v *Vault) GetSkill(name string) (Skill, error) {
	slug := strings.TrimSpace(name)
	if !skillSlugRE.MatchString(slug) {
		return Skill{}, newErr("invalid skill name", http.StatusBadRequest)
	}
	rel := "_skills/" + slug + "/SKILL.md"
	content, err := v.ReadFile(rel)
	if err != nil {
		if extraDir, ok := v.extraSkillDirMap()[strings.ToLower(slug)]; ok {
			extraContent, eErr := readExtraSkillFile(extraDir, "SKILL.md")
			if eErr != nil {
				return Skill{}, eErr
			}
			sk := ParseSkillFrontmatter(slug, extraContent)
			sk.Name = slug
			sk.Path = rel
			sk.Content = extraContent
			sk.Files = listFilesInSkillDir(extraDir)
			return sk, nil
		}
		if b, ok := v.extraSkillBundleMap()[strings.ToLower(slug)]; ok {
			sk := applyPluginSkillBundleDefaults(ParseSkillFrontmatter(slug, b.Content), b)
			sk.Name = slug
			sk.Path = rel
			sk.Content = b.Content
			sk.Files = sortedSkillBundleFileKeys(b.Files)
			return sk, nil
		}
		return Skill{}, err
	}
	sk := ParseSkillFrontmatter(slug, content)
	sk.Name = slug
	sk.Path = rel
	sk.Content = content
	sk.Files = v.listSkillFiles(slug)
	sk.Source = v.readSkillProvenance(slug)
	return sk, nil
}

// ReadSkillFile reads SKILL.md or a validated companion file inside _skills/<name>/ or an extra plugin skill directory.
func (v *Vault) ReadSkillFile(name, relFile string) (string, error) {
	slug := strings.TrimSpace(name)
	if !skillSlugRE.MatchString(slug) {
		return "", newErr("invalid skill name", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(relFile)
	if trimmed == "" || trimmed == "SKILL.md" {
		content, err := v.ReadFile("_skills/" + slug + "/SKILL.md")
		if err != nil {
			if extraDir, ok := v.extraSkillDirMap()[strings.ToLower(slug)]; ok {
				return readExtraSkillFile(extraDir, "SKILL.md")
			}
			if b, ok := v.extraSkillBundleMap()[strings.ToLower(slug)]; ok {
				return b.Content, nil
			}
		}
		return content, err
	}
	cleanSub, err := validateSkillSubpath(trimmed)
	if err != nil {
		return "", err
	}
	b, err := v.ReadFileBytes("_skills/"+slug+"/"+cleanSub, maxSkillFileBytes)
	if err != nil {
		if extraDir, ok := v.extraSkillDirMap()[strings.ToLower(slug)]; ok {
			return readExtraSkillFile(extraDir, cleanSub)
		}
		if bundle, ok := v.extraSkillBundleMap()[strings.ToLower(slug)]; ok {
			if txt, exists := bundle.Files[cleanSub]; exists {
				return txt, nil
			}
			return "", os.ErrNotExist
		}
		return "", err
	}
	return string(b), nil
}

// SaveSkill writes _skills/<name>/SKILL.md.
func (v *Vault) SaveSkill(name, content string) (Skill, error) {
	slug := strings.TrimSpace(name)
	if !skillSlugRE.MatchString(slug) {
		return Skill{}, newErr("skill name must match [a-z0-9][a-z0-9_-]*", http.StatusBadRequest)
	}
	rel := "_skills/" + slug + "/SKILL.md"
	if _, err := v.WriteFile(rel, content); err != nil {
		return Skill{}, err
	}
	return v.GetSkill(slug)
}

// SaveSkillBundle atomically replaces _skills/<name>/ with SKILL.md, companion files, and optional provenance.
func (v *Vault) SaveSkillBundle(name, skillMD string, extraFiles map[string][]byte, prov *SkillProvenance) (Skill, error) {
	slug := strings.TrimSpace(name)
	if !skillSlugRE.MatchString(slug) {
		return Skill{}, newErr("skill name must match [a-z0-9][a-z0-9_-]*", http.StatusBadRequest)
	}
	if len(extraFiles)+1 > maxSkillBundleFiles {
		return Skill{}, newErr(fmt.Sprintf("skill bundle exceeds %d file limit", maxSkillBundleFiles), http.StatusBadRequest)
	}
	totalBytes := len(skillMD)
	cleanExtra := make(map[string][]byte, len(extraFiles))
	for rawSub, data := range extraFiles {
		cleanSub, err := validateSkillSubpath(rawSub)
		if err != nil {
			return Skill{}, err
		}
		if len(data) > maxSkillFileBytes {
			return Skill{}, newErr(fmt.Sprintf("skill file %q exceeds %d byte limit", cleanSub, maxSkillFileBytes), http.StatusBadRequest)
		}
		totalBytes += len(data)
		if totalBytes > maxSkillBundleBytes {
			return Skill{}, newErr(fmt.Sprintf("skill bundle exceeds %d byte total limit", maxSkillBundleBytes), http.StatusBadRequest)
		}
		cleanExtra[cleanSub] = data
	}

	_, dirFull, err := v.ResolveRel("_skills/" + slug)
	if err != nil {
		return Skill{}, err
	}
	if err := os.RemoveAll(dirFull); err != nil {
		return Skill{}, err
	}
	if _, err := v.WriteFile("_skills/"+slug+"/SKILL.md", skillMD); err != nil {
		return Skill{}, err
	}
	for cleanSub, data := range cleanExtra {
		_, fileFull, rErr := v.ResolveRel("_skills/" + slug + "/" + cleanSub)
		if rErr != nil {
			return Skill{}, rErr
		}
		if mkErr := os.MkdirAll(filepath.Dir(fileFull), 0o755); mkErr != nil {
			return Skill{}, mkErr
		}
		if wErr := os.WriteFile(fileFull, data, 0o644); wErr != nil {
			return Skill{}, wErr
		}
	}
	if prov != nil {
		rawProv, mErr := json.MarshalIndent(prov, "", "  ")
		if mErr != nil {
			return Skill{}, mErr
		}
		_, provFull, rErr := v.ResolveRel("_skills/" + slug + "/" + skillProvenanceFile)
		if rErr != nil {
			return Skill{}, rErr
		}
		if wErr := os.WriteFile(provFull, append(rawProv, '\n'), 0o644); wErr != nil {
			return Skill{}, wErr
		}
	}
	return v.GetSkill(slug)
}

// DeleteSkill removes the entire _skills/<name>/ bundle directory.
func (v *Vault) DeleteSkill(name string) error {
	slug := strings.TrimSpace(name)
	if !skillSlugRE.MatchString(slug) {
		return newErr("invalid skill name", http.StatusBadRequest)
	}
	rel := "_skills/" + slug + "/SKILL.md"
	_, full, err := v.ResolveRel(rel)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(full); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return newErr(fmt.Sprintf("skill %q not found", slug), http.StatusNotFound)
		}
		return statErr
	}
	_, dirFull, err := v.ResolveRel("_skills/" + slug)
	if err != nil {
		return err
	}
	return os.RemoveAll(dirFull)
}

func validateSkillSubpath(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", newErr("invalid skill file path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("skill file path must be relative", http.StatusBadRequest)
	}
	slash := filepath.ToSlash(filepath.Clean(trimmed))
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") || strings.Contains(slash, "/../") {
		return "", newErr("skill file path escapes bundle directory", http.StatusBadRequest)
	}
	if slash == "SKILL.md" || slash == skillProvenanceFile {
		return "", newErr(fmt.Sprintf("%s cannot be addressed as a companion file", slash), http.StatusBadRequest)
	}
	for seg := range strings.SplitSeq(slash, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", newErr("hidden files are not allowed in skill bundles", http.StatusBadRequest)
		}
	}
	return slash, nil
}

func (v *Vault) listSkillFiles(slug string) []string {
	_, dirFull, err := v.ResolveRel("_skills/" + slug)
	if err != nil {
		return nil
	}
	return listFilesInSkillDir(dirFull)
}

func listFilesInSkillDir(dirFull string) []string {
	var files []string
	_ = filepath.WalkDir(dirFull, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d == nil || p == dirFull {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if rel, rErr := filepath.Rel(dirFull, p); rErr == nil {
			if slash := filepath.ToSlash(rel); slash != "SKILL.md" {
				files = append(files, slash)
			}
		}
		return nil
	})
	slices.Sort(files)
	return files
}

func (v *Vault) readSkillProvenance(slug string) *SkillProvenance {
	b, err := v.ReadFileBytes("_skills/"+slug+"/"+skillProvenanceFile, 64*1024)
	if err != nil {
		return nil
	}
	var prov SkillProvenance
	if err := json.Unmarshal(b, &prov); err != nil || strings.TrimSpace(prov.Source) == "" {
		return nil
	}
	return &prov
}

// Search scans Markdown files in the vault for query terms.
func (v *Vault) Search(query string, limit int) ([]VaultSearchHit, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	var hits []VaultSearchHit
	err := filepath.WalkDir(v.Root, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d == nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == ".obsidian" || name == ".trash" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		hit, ok := matchVaultFile(v.Root, path, terms)
		if !ok {
			return nil
		}
		hits = append(hits, hit)
		if len(hits) >= limit {
			return fs.SkipAll
		}
		return nil
	})
	return hits, err
}

func matchVaultFile(root, path string, terms []string) (VaultSearchHit, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return VaultSearchHit{}, false
	}
	rel = filepath.ToSlash(rel)
	data, err := os.ReadFile(path)
	if err != nil {
		return VaultSearchHit{}, false
	}
	text := string(data)
	low := strings.ToLower(rel + "\n" + text)
	for _, term := range terms {
		if !strings.Contains(low, term) {
			return VaultSearchHit{}, false
		}
	}
	return VaultSearchHit{
		Path:    rel,
		Title:   strings.TrimSuffix(filepath.Base(rel), ".md"),
		Snippet: firstMatchingSnippet(text, terms),
	}, true
}

func firstMatchingSnippet(text string, terms []string) string {
	for ln := range strings.SplitSeq(text, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || t == "---" {
			continue
		}
		if len(terms) == 0 {
			return truncateText(t, 180)
		}
		low := strings.ToLower(t)
		for _, term := range terms {
			if strings.Contains(low, term) {
				return truncateText(t, 180)
			}
		}
	}
	return truncateText(strings.TrimSpace(text), 180)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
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

func truncateText(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return strings.TrimSpace(truncateUTF8Bytes(s, maxLen)) + "..."
}

// VaultCommit describes one git commit inside a git-backed Obsidian vault.
type VaultCommit struct {
	SHA      string `json:"sha"`
	ShortSHA string `json:"short_sha"`
	Date     string `json:"date"`
	Message  string `json:"message"`
}

var gitSHARE = regexp.MustCompile(`^[0-9a-fA-F]{4,40}$`)

func validateGitSHA(sha string) (string, error) {
	clean := strings.TrimSpace(sha)
	if !gitSHARE.MatchString(clean) {
		return "", newErr("invalid git commit SHA", http.StatusBadRequest)
	}
	return clean, nil
}

func cleanGitEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX":
			continue
		}
		out = append(out, entry)
	}
	return out
}

func vaultGitCmd(ctx context.Context, root string, args ...string) *exec.Cmd {
	cmdArgs := make([]string, 0, len(args)+6)
	cmdArgs = append(cmdArgs, "-C", root, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false")
	cmdArgs = append(cmdArgs, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	cmd.Env = cleanGitEnv()
	return cmd
}

// GitHistory returns recent commits in the vault git repo (or empty slice if not git-backed).
func (v *Vault) GitHistory(limit int) ([]VaultCommit, error) {
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); errors.Is(err, os.ErrNotExist) {
		return []VaultCommit{}, nil
	} else if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	out, err := vaultGitCmd(context.Background(), v.Root, "log", fmt.Sprintf("-n%d", limit), "--format=%H\t%h\t%cI\t%s").Output()
	if err != nil {
		return []VaultCommit{}, err
	}
	var commits []VaultCommit
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) < 4 {
			continue
		}
		commits = append(commits, VaultCommit{SHA: parts[0], ShortSHA: parts[1], Date: parts[2], Message: parts[3]})
	}
	return commits, nil
}

// GitDiff returns the stat + patch diff for a specific vault commit SHA.
func (v *Vault) GitDiff(sha string) (string, error) {
	clean, err := validateGitSHA(sha)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return "", newErr("vault is not a git repository", http.StatusBadRequest)
	}
	out, err := vaultGitCmd(context.Background(), v.Root, "show", "--stat", "--patch", clean).CombinedOutput()
	if err != nil {
		return "", newErr(fmt.Sprintf("git show %s failed: %s", clean, strings.TrimSpace(string(out))), http.StatusNotFound)
	}
	const maxDiff = 64 * 1024
	if len(out) > maxDiff {
		return string(out[:maxDiff]) + "\n... (diff truncated)\n", nil
	}
	return string(out), nil
}

// GitRollback restores the vault working tree to commit sha and records a forward rollback commit.
func (v *Vault) GitRollback(sha string) (VaultCommit, error) {
	clean, err := validateGitSHA(sha)
	if err != nil {
		return VaultCommit{}, err
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return VaultCommit{}, newErr("vault is not a git repository", http.StatusBadRequest)
	}
	mu := vaultGitMutex(v.Root)
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if out, err := vaultGitCmd(ctx, v.Root, "checkout", clean, "--", ".").CombinedOutput(); err != nil {
		return VaultCommit{}, newErr(fmt.Sprintf("git checkout %s failed: %s", clean, strings.TrimSpace(string(out))), http.StatusBadRequest)
	}
	short := clean
	if len(short) > 7 {
		short = short[:7]
	}
	msg := "ui: rollback vault to " + short
	_ = vaultGitCmd(ctx, v.Root, "add", "-A").Run()
	_ = vaultGitCmd(ctx, v.Root, "commit", "--allow-empty", "-m", msg, "--quiet").Run()
	hist, _ := v.GitHistory(1)
	if len(hist) > 0 {
		return hist[0], nil
	}
	return VaultCommit{SHA: clean, ShortSHA: short, Message: msg}, nil
}

// MaybeGitCommit stages and commits changes if the vault is already a git repository.
func (v *Vault) MaybeGitCommit(enabled bool, msg string) {
	v.MaybeGitCommitContext(context.Background(), enabled, msg)
}

// MaybeGitCommitContext stages and commits changes with ctx if the vault is already a git repository.
func (v *Vault) MaybeGitCommitContext(ctx context.Context, enabled bool, msg string) {
	if !enabled {
		return
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return
	}
	mu := vaultGitMutex(v.Root)
	mu.Lock()
	defer mu.Unlock()
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	addCmd := vaultGitCmd(runCtx, v.Root, "add", "-A")
	if err := addCmd.Run(); err != nil {
		return
	}
	commitMsg := cmp.Or(strings.TrimSpace(msg), "assistant: update vault")
	_ = vaultGitCmd(runCtx, v.Root, "commit", "-m", commitMsg, "--quiet").Run()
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

// ListFiles lists regular files inside the vault matching query (case-insensitive path substring), sorted newest first.
func (v *Vault) ListFiles(query string, limit int) ([]VaultFileInfo, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	var out []VaultFileInfo
	err := filepath.WalkDir(v.Root, func(path string, d fs.DirEntry, walkErr error) error {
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
			if needle == "" || strings.Contains(strings.ToLower(slashRel), needle) {
				if info, iErr := d.Info(); iErr == nil {
					mimeType := detectFileMIME(name, "", readHeadSample(path, 256))
					out = append(out, VaultFileInfo{
						Path:      slashRel,
						Name:      name,
						SizeBytes: info.Size(),
						MimeType:  mimeType,
						IsImage:   isSafeInlineImageMIME(mimeType),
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
