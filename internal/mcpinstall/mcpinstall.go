// Package mcpinstall manages idempotent skill, lifecycle hook, and sidecar configs for claude, codex, and antigravity.
package mcpinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/skills"
)

const (
	hookMarker       = "agent-hook --harness "
	statusLineMarker = " statusline claude"
)

var tomlHooksRE = regexp.MustCompile(`^\s*hooks\s*=`)

func scanTOMLOutsideQuotes(s string, onUnquoted func(i int, ch byte) bool) bool {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch ch {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		default:
			if onUnquoted(i, ch) {
				return true
			}
		}
	}
	return !inDouble && !inSingle
}

func stripTOMLComment(line string) string {
	cut := len(line)
	scanTOMLOutsideQuotes(line, func(i int, ch byte) bool {
		if ch == '#' {
			cut = i
			return true
		}
		return false
	})
	return line[:cut]
}

func validTOMLTableBody(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	bad := false
	closed := scanTOMLOutsideQuotes(body, func(_ int, ch byte) bool {
		if ch == '[' || ch == ']' || ch == ',' || ch == '=' {
			bad = true
			return true
		}
		return false
	})
	return closed && !bad
}

func parseTOMLSectionHeader(line string) (string, bool) {
	trimmed := strings.TrimSpace(stripTOMLComment(line))
	if strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]]") && len(trimmed) > 4 {
		if validTOMLTableBody(trimmed[2 : len(trimmed)-2]) {
			return trimmed, true
		}
		return "", false
	}
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") && !strings.HasPrefix(trimmed, "[[") && len(trimmed) > 2 {
		if validTOMLTableBody(trimmed[1 : len(trimmed)-1]) {
			return trimmed, true
		}
	}
	return "", false
}

type hookEventSpec struct {
	event   string
	matcher string // empty means omit matcher
	timeout int
}

var claudeHookEvents = []hookEventSpec{
	{"SessionStart", "", 5},
	{"UserPromptSubmit", "", 5},
	{"PreToolUse", "AskUserQuestion|ExitPlanMode", 5},
	{"PermissionRequest", "*", 5},
	{"PostToolUse", "*", 5},
	{"PostToolUseFailure", "*", 5},
	{"PermissionDenied", "*", 5},
	{"SubagentStart", "", 5},
	{"SubagentStop", "", 5},
	{"Notification", "permission_prompt|elicitation_dialog|elicitation_url_dialog|agent_needs_input|idle_prompt", 5},
	{"Stop", "", 5},
	{"StopFailure", "", 5},
	{"SessionEnd", "", 3},
}

var codexHookEvents = []hookEventSpec{
	{"SessionStart", "", 5},
	{"UserPromptSubmit", "", 5},
	{"PreToolUse", "request_user_input", 5},
	{"PermissionRequest", "*", 5},
	{"PostToolUse", "*", 5},
	{"SubagentStart", "", 5},
	{"SubagentStop", "", 5},
	{"Stop", "", 5},
	{"Interrupt", "", 3},
	{"SessionEnd", "", 3},
}

// InstallOpts configures Install.
type InstallOpts struct {
	Home     string
	UID      *int
	GID      *int
	BinPath  string
	ForceAll bool
}

func loadJSON(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, fmt.Errorf("%s must contain a JSON object", path)
	}
	return out, nil
}

func marshalPrettyJSON(data any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeUserFile(path, content string, uid, gid *int) (bool, error) {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	return paths.WriteFileAtomic(path, []byte(content), mode, uid, gid)
}

func subMap(root map[string]any, key string, create bool) map[string]any {
	if m, ok := root[key].(map[string]any); ok {
		return m
	}
	if _, exists := root[key]; exists || !create {
		return nil
	}
	m := map[string]any{}
	root[key] = m
	return m
}

func editJSONFile(path string, uid, gid *int, create bool, mutate func(map[string]any) bool) (bool, error) {
	if !create && !pathExists(path) {
		return false, nil
	}
	data, err := loadJSON(path)
	if err != nil {
		return false, err
	}
	if !mutate(data) {
		return false, nil
	}
	txt, err := marshalPrettyJSON(data)
	if err != nil {
		return false, err
	}
	return writeUserFile(path, txt, uid, gid)
}

func hasBinary(name, home string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for _, dir := range []string{filepath.Join(home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin"} {
		if pathExists(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

// DetectHarnesses returns installed agent harnesses under home (or all if forceAll is true).
func DetectHarnesses(home string, forceAll bool) []string {
	if forceAll {
		return slices.Clone(paths.Harnesses)
	}
	var found []string
	if pathExists(filepath.Join(home, ".claude")) || pathExists(filepath.Join(home, ".claude.json")) || hasBinary("claude", home) {
		found = append(found, "claude")
	}
	if pathExists(filepath.Join(home, ".codex")) || hasBinary("codex", home) {
		found = append(found, "codex")
	}
	if pathExists(filepath.Join(home, ".gemini")) || hasBinary("agy", home) {
		found = append(found, "antigravity")
	}
	return found
}

func isFleetHookGroup(group any, harness string) bool {
	m, ok := group.(map[string]any)
	if !ok {
		return false
	}
	handlers, ok := m["hooks"].([]any)
	if !ok {
		return false
	}
	needle := hookMarker + harness
	for _, rawH := range handlers {
		if h, ok := rawH.(map[string]any); ok {
			if cmd, _ := h["command"].(string); strings.Contains(cmd, needle) {
				return true
			}
		}
	}
	return false
}

func upsertClaudeStyleHooks(hooksRoot map[string]any, harness, cmdBin string) {
	hookCmd := fmt.Sprintf("%s agent-hook --harness %s", shellQuote(cmdBin), harness)
	events := claudeHookEvents
	if harness == "codex" {
		events = codexHookEvents
	}
	for _, spec := range events {
		entries, _ := hooksRoot[spec.event].([]any)
		handler := map[string]any{"type": "command", "command": hookCmd, "timeout": spec.timeout}
		desired := map[string]any{"hooks": []any{handler}}
		if spec.matcher != "" {
			desired["matcher"] = spec.matcher
		}
		if idx := slices.IndexFunc(entries, func(g any) bool { return isFleetHookGroup(g, harness) }); idx >= 0 {
			entries[idx] = desired
		} else {
			// Append only, never reorder earlier items (preserves Codex trust-hash indices).
			entries = append(entries, desired)
		}
		hooksRoot[spec.event] = entries
	}
}

func removeClaudeStyleHooks(hooksRoot map[string]any, harness string) bool {
	changed := false
	for event, raw := range hooksRoot {
		entries, ok := raw.([]any)
		if !ok {
			continue
		}
		filtered := slices.DeleteFunc(slices.Clone(entries), func(g any) bool {
			return isFleetHookGroup(g, harness)
		})
		if len(filtered) != len(entries) {
			changed = true
			if len(filtered) > 0 {
				hooksRoot[event] = filtered
			} else {
				delete(hooksRoot, event)
			}
		}
	}
	return changed
}

func stripTOMLSection(lines []string, header string) []string {
	var cleaned []string
	skipping := false
	for _, line := range lines {
		if hdr, isHdr := parseTOMLSectionHeader(line); isHdr {
			if hdr == header {
				skipping = true
				continue
			}
			skipping = false
		}
		if !skipping {
			cleaned = append(cleaned, line)
		}
	}
	return cleaned
}

func ensureCodexFeaturesHook(lines []string) []string {
	featIdx := slices.IndexFunc(lines, func(ln string) bool {
		hdr, ok := parseTOMLSectionHeader(ln)
		return ok && hdr == "[features]"
	})
	if featIdx < 0 {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		return append(lines, "[features]", "hooks = true")
	}
	endIdx := len(lines)
	for i := featIdx + 1; i < len(lines); i++ {
		if _, ok := parseTOMLSectionHeader(lines[i]); ok {
			endIdx = i
			break
		}
	}
	for i := featIdx + 1; i < endIdx; i++ {
		if tomlHooksRE.MatchString(lines[i]) {
			lines[i] = "hooks = true"
			return lines
		}
	}
	return slices.Insert(lines, featIdx+1, "hooks = true")
}

func updateCodexTOML(raw, cmdBin string, remove bool) string {
	var lines []string
	if raw != "" {
		clean := strings.TrimSuffix(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		if clean != "" || strings.Contains(raw, "\n") {
			lines = strings.Split(clean, "\n")
		}
	}
	cleaned := stripTOMLSection(lines, "[mcp_servers.fleet]")
	if remove {
		for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
			cleaned = cleaned[:len(cleaned)-1]
		}
		if len(cleaned) == 0 {
			return ""
		}
		return strings.Join(cleaned, "\n") + "\n"
	}

	cleaned = ensureCodexFeaturesHook(cleaned)
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	if len(cleaned) > 0 {
		cleaned = append(cleaned, "")
	}
	cleaned = append(cleaned,
		"[mcp_servers.fleet]",
		"command = "+strconv.Quote(cmdBin),
		`args = ["mcp", "bridge", "--harness", "codex"]`,
	)
	return strings.Join(cleaned, "\n") + "\n"
}

func hasCodexFleetMCP(raw string) bool {
	clean := strings.ReplaceAll(raw, "\r\n", "\n")
	inFleet := false
	hasBridge := false
	for line := range strings.SplitSeq(clean, "\n") {
		if hdr, ok := parseTOMLSectionHeader(line); ok {
			inFleet = hdr == "[mcp_servers.fleet]"
			continue
		}
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" {
			continue
		}
		if inFleet && strings.Contains(trimmed, "bridge") {
			hasBridge = true
		}
	}
	return hasBridge
}

func skillDirsForHarnesses(home string, harnesses []string) []string {
	var dirs []string
	for _, h := range harnesses {
		if d := paths.HarnessSkillDir(home, h); d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

func chownPath(p string, uid, gid *int) {
	if uid != nil && gid != nil {
		_ = os.Lchown(p, *uid, *gid)
	}
}

func ensureSkillSymlink(linkPath, targetDir string, uid, gid *int) (bool, error) {
	if fi, err := os.Lstat(linkPath); err == nil {
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			if dest, rErr := os.Readlink(linkPath); rErr == nil && dest == targetDir {
				return false, nil
			}
			_ = os.Remove(linkPath)
		case fi.IsDir():
			_ = os.RemoveAll(linkPath)
		default:
			_ = os.Remove(linkPath)
		}
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return false, err
	}
	chownPath(filepath.Dir(linkPath), uid, gid)
	if err := os.Symlink(targetDir, linkPath); err != nil {
		return false, err
	}
	chownPath(linkPath, uid, gid)
	return true, nil
}

func installSkills(home string, harnesses []string, uid, gid *int) ([]string, error) {
	all := skills.All()
	canonicalRoot := paths.CanonicalSkillsDir(home)
	var changed []string
	for _, sk := range all {
		bundleDir := filepath.Join(canonicalRoot, sk.Name)
		p := filepath.Join(bundleDir, "SKILL.md")
		wrote, err := paths.WriteFileAtomic(p, sk.Content, 0o644, uid, gid)
		if err != nil {
			return nil, err
		}
		if wrote {
			changed = append(changed, p)
		}
		for _, base := range skillDirsForHarnesses(home, harnesses) {
			linkPath := filepath.Join(base, sk.Name)
			linked, lErr := ensureSkillSymlink(linkPath, bundleDir, uid, gid)
			if lErr != nil {
				return nil, lErr
			}
			if linked {
				changed = append(changed, linkPath)
			}
		}
	}
	return changed, nil
}

func removeSkills(home string, dirs []string) []string {
	var removed []string
	for _, base := range dirs {
		for _, name := range skills.Names {
			dir := filepath.Join(base, name)
			if _, err := os.Lstat(dir); err == nil && os.RemoveAll(dir) == nil {
				removed = append(removed, dir)
			}
		}
		leg := filepath.Join(base, ".fleet-synced-skills.json")
		if _, err := os.Lstat(leg); err == nil && os.Remove(leg) == nil {
			removed = append(removed, leg)
		}
	}
	canonicalRoot := paths.CanonicalSkillsDir(home)
	for _, name := range skills.Names {
		dir := filepath.Join(canonicalRoot, name)
		if _, err := os.Lstat(dir); err == nil && os.RemoveAll(dir) == nil {
			removed = append(removed, dir)
		}
	}
	return removed
}

func hasAllSkills(skillsDir string) bool {
	for _, name := range skills.Names {
		if !pathExists(filepath.Join(skillsDir, name, "SKILL.md")) {
			return false
		}
	}
	return true
}

func codexHooksEnabled(raw string) bool {
	clean := strings.ReplaceAll(raw, "\r\n", "\n")
	inFeatures := false
	for line := range strings.SplitSeq(clean, "\n") {
		if hdr, ok := parseTOMLSectionHeader(line); ok {
			inFeatures = hdr == "[features]"
			continue
		}
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" || !inFeatures {
			continue
		}
		if k, v, ok := strings.Cut(trimmed, "="); ok {
			if strings.TrimSpace(k) == "hooks" && strings.TrimSpace(v) == "true" {
				return true
			}
		}
	}
	return false
}

type jsonEditSpec struct {
	relPath string
	mutate  func(map[string]any) bool
}

func applyEdits(home string, uid, gid *int, create bool, specs []jsonEditSpec) ([]string, error) {
	var changed []string
	for _, s := range specs {
		p := filepath.Join(home, s.relPath)
		wrote, err := editJSONFile(p, uid, gid, create, s.mutate)
		if err != nil {
			return nil, err
		}
		if wrote {
			changed = append(changed, p)
		}
	}
	return changed, nil
}

// Install idempotently writes Fleet MCP bridge, canonical skill symlinks, and lifecycle hook configs for detected harnesses.
func antigravityInstallSpecs(cmdBin string) (createSpecs, cleanupSpecs []jsonEditSpec) {
	handler := map[string]any{"type": "command", "command": shellQuote(cmdBin) + " agent-hook --harness antigravity", "timeout": 5}
	cleanupSpecs = []jsonEditSpec{
		{filepath.Join(".gemini", "config", "config.json"), func(d map[string]any) bool {
			return deleteFleetKey(d, "sidecars")
		}},
	}
	createSpecs = []jsonEditSpec{
		{filepath.Join(".gemini", "config", "mcp_config.json"), func(d map[string]any) bool {
			servers := subMap(d, "mcpServers", true)
			if servers == nil {
				return false
			}
			servers["fleet"] = map[string]any{
				"command": cmdBin,
				"args":    []any{"mcp", "bridge", "--harness", "antigravity"},
			}
			return true
		}},
		{filepath.Join(".gemini", "config", "hooks.json"), func(d map[string]any) bool {
			d["fleet"] = map[string]any{
				"SessionStart":  []any{handler},
				"PreInvocation": []any{handler},
				"PreToolUse":    []any{map[string]any{"matcher": "ask_question|ask_permission", "hooks": []any{handler}}},
				"PostToolUse":   []any{map[string]any{"matcher": "*", "hooks": []any{handler}}},
				"Stop":          []any{handler},
			}
			return true
		}},
	}
	return createSpecs, cleanupSpecs
}

func Install(opts InstallOpts) ([]string, error) {
	targetHome := opts.Home
	if targetHome == "" {
		var err error
		if targetHome, err = os.UserHomeDir(); err != nil {
			return nil, err
		}
	}
	cmdBin := opts.BinPath
	if cmdBin == "" {
		cmdBin = paths.LauncherPath()
	}
	harnesses := DetectHarnesses(targetHome, opts.ForceAll)
	var createSpecs, cleanupSpecs []jsonEditSpec

	if slices.Contains(harnesses, "claude") {
		createSpecs = append(createSpecs,
			jsonEditSpec{".claude.json", func(d map[string]any) bool {
				servers := subMap(d, "mcpServers", true)
				if servers == nil {
					return false
				}
				servers["fleet"] = map[string]any{
					"type":    "stdio",
					"command": cmdBin,
					"args":    []any{"mcp", "bridge", "--harness", "claude"},
				}
				return true
			}},
			jsonEditSpec{filepath.Join(".claude", "settings.json"), func(d map[string]any) bool {
				h := subMap(d, "hooks", true)
				if h == nil {
					return false
				}
				upsertClaudeStyleHooks(h, "claude", cmdBin)
				wrapClaudeStatusLine(d, cmdBin)
				if _, exists := d["crossSessionInbound"]; !exists {
					d["crossSessionInbound"] = "accept"
				}
				return true
			}},
		)
	}

	var changed []string
	if slices.Contains(harnesses, "codex") {
		codexTOML := filepath.Join(targetHome, ".codex", "config.toml")
		rawTOML, err := os.ReadFile(codexTOML)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		wrote, err := writeUserFile(codexTOML, updateCodexTOML(string(rawTOML), cmdBin, false), opts.UID, opts.GID)
		if err != nil {
			return nil, err
		}
		if wrote {
			changed = append(changed, codexTOML)
		}
		createSpecs = append(createSpecs, jsonEditSpec{filepath.Join(".codex", "hooks.json"), func(d map[string]any) bool {
			h := subMap(d, "hooks", true)
			if h == nil {
				return false
			}
			upsertClaudeStyleHooks(h, "codex", cmdBin)
			return true
		}})
	}

	if slices.Contains(harnesses, "antigravity") {
		c, cl := antigravityInstallSpecs(cmdBin)
		createSpecs = append(createSpecs, c...)
		cleanupSpecs = append(cleanupSpecs, cl...)
	}

	cleaned, err := applyEdits(targetHome, opts.UID, opts.GID, false, cleanupSpecs)
	if err != nil {
		return nil, err
	}
	if slices.Contains(harnesses, "antigravity") {
		sidecarFile := filepath.Join(targetHome, ".gemini", "config", "sidecars", "fleet", "sidecar.json")
		if err := os.Remove(sidecarFile); err == nil {
			changed = append(changed, sidecarFile)
			_ = os.Remove(filepath.Dir(sidecarFile))
		}
	}
	edited, err := applyEdits(targetHome, opts.UID, opts.GID, true, createSpecs)
	if err != nil {
		return nil, err
	}
	skillFiles, err := installSkills(targetHome, harnesses, opts.UID, opts.GID)
	if err != nil {
		return nil, err
	}
	changed = append(changed, cleaned...)
	changed = append(changed, edited...)
	changed = append(changed, skillFiles...)
	if enabled, port := loadEnabledBrowserConfig(targetHome); enabled {
		browserChanged, bErr := ConfigureSharedBrowser(BrowserSetupOpts{
			Home:     targetHome,
			UID:      opts.UID,
			GID:      opts.GID,
			Port:     port,
			ForceAll: opts.ForceAll,
		})
		if bErr != nil {
			return nil, bErr
		}
		changed = append(changed, browserChanged...)
	}
	return changed, nil
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellUnquote(s string) string {
	t := strings.TrimSpace(s)
	if len(t) >= 2 && t[0] == '\'' && t[len(t)-1] == '\'' {
		return strings.ReplaceAll(t[1:len(t)-1], `'\''`, "'")
	}
	if len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
		var out string
		if json.Unmarshal([]byte(t), &out) == nil {
			return out
		}
	}
	return t
}

func wrapClaudeStatusLine(d map[string]any, cmdBin string) {
	quotedBin := shellQuote(cmdBin)
	sl, hasSL := d["statusLine"].(map[string]any)
	if !hasSL {
		if _, exists := d["statusLine"]; exists {
			return
		}
		d["statusLine"] = map[string]any{
			"type":    "command",
			"command": quotedBin + statusLineMarker,
		}
		return
	}
	if _, hasType := sl["type"]; !hasType {
		sl["type"] = "command"
	}
	origCmd, _ := sl["command"].(string)
	if strings.Contains(origCmd, statusLineMarker) {
		if _, tail, ok := strings.Cut(origCmd, statusLineMarker); ok {
			sl["command"] = quotedBin + statusLineMarker + tail
		}
		return
	}
	if strings.TrimSpace(origCmd) != "" {
		sl["command"] = quotedBin + statusLineMarker + " --wrap " + shellQuote(origCmd)
	} else {
		sl["command"] = quotedBin + statusLineMarker
	}
}

func unwrapClaudeStatusLine(d map[string]any) bool {
	sl, ok := d["statusLine"].(map[string]any)
	if !ok {
		return false
	}
	cmd, _ := sl["command"].(string)
	if !strings.Contains(cmd, statusLineMarker) {
		return false
	}
	_, tail, _ := strings.Cut(cmd, statusLineMarker)
	tail = strings.TrimSpace(tail)
	if rest, hasWrap := strings.CutPrefix(tail, "--wrap "); hasWrap {
		sl["command"] = shellUnquote(rest)
		return true
	}
	delete(d, "statusLine")
	return true
}

func deleteFleetKey(root map[string]any, sub string) bool {
	m := root
	if sub != "" {
		m = subMap(root, sub, false)
	}
	if _, ok := m["fleet"]; !ok {
		return false
	}
	delete(m, "fleet")
	return true
}

// Uninstall removes fleet skills, MCP, and hook entries from all harness configs under home.
func Uninstall(home string) ([]string, error) {
	targetHome := home
	if targetHome == "" {
		var err error
		if targetHome, err = os.UserHomeDir(); err != nil {
			return nil, err
		}
	}
	var changed []string
	codexTOML := filepath.Join(targetHome, ".codex", "config.toml")
	if raw, err := os.ReadFile(codexTOML); err == nil {
		if wrote, err := writeUserFile(codexTOML, updateCodexTOML(string(raw), "", true), nil, nil); err != nil {
			return nil, err
		} else if wrote {
			changed = append(changed, codexTOML)
		}
	}
	edited, err := applyEdits(targetHome, nil, nil, false, []jsonEditSpec{
		{".claude.json", func(d map[string]any) bool { return deleteFleetKey(d, "mcpServers") }},
		{filepath.Join(".claude", "settings.json"), func(d map[string]any) bool {
			changed := false
			if h := subMap(d, "hooks", false); h != nil && removeClaudeStyleHooks(h, "claude") {
				changed = true
			}
			if unwrapClaudeStatusLine(d) {
				changed = true
			}
			return changed
		}},
		{filepath.Join(".codex", "hooks.json"), func(d map[string]any) bool {
			h := subMap(d, "hooks", false)
			return h != nil && removeClaudeStyleHooks(h, "codex")
		}},
		{filepath.Join(".gemini", "config", "mcp_config.json"), func(d map[string]any) bool { return deleteFleetKey(d, "mcpServers") }},
		{filepath.Join(".gemini", "config", "hooks.json"), func(d map[string]any) bool { return deleteFleetKey(d, "") }},
		{filepath.Join(".gemini", "config", "config.json"), func(d map[string]any) bool { return deleteFleetKey(d, "sidecars") }},
	})
	if err != nil {
		return nil, err
	}
	sidecarFile := filepath.Join(targetHome, ".gemini", "config", "sidecars", "fleet", "sidecar.json")
	if err := os.Remove(sidecarFile); err == nil {
		changed = append(changed, sidecarFile)
		_ = os.Remove(filepath.Dir(sidecarFile))
	}
	changed = append(changed, edited...)
	return append(changed, removeSkills(targetHome, skillDirsForHarnesses(targetHome, paths.Harnesses))...), nil
}

// Status reports {harness: configured} for all supported harnesses.
func Status(home string) map[string]bool {
	targetHome := home
	if targetHome == "" {
		targetHome, _ = os.UserHomeDir()
	}
	hasFleetHook := func(relPath, harness string) bool {
		d, _ := loadJSON(filepath.Join(targetHome, relPath))
		hooksMap := subMap(d, "hooks", false)
		entries, _ := hooksMap["SessionStart"].([]any)
		return slices.ContainsFunc(entries, func(g any) bool { return isFleetHookGroup(g, harness) })
	}
	hasKey := func(relPath, sub, key string) bool {
		d, _ := loadJSON(filepath.Join(targetHome, relPath))
		m := d
		if sub != "" {
			m = subMap(d, sub, false)
		}
		_, ok := m[key]
		return ok
	}

	codexTOMLRaw, _ := os.ReadFile(filepath.Join(targetHome, ".codex", "config.toml"))
	return map[string]bool{
		"claude":      hasKey(".claude.json", "mcpServers", "fleet") && hasFleetHook(filepath.Join(".claude", "settings.json"), "claude") && hasAllSkills(filepath.Join(targetHome, ".claude", "skills")),
		"codex":       hasCodexFleetMCP(string(codexTOMLRaw)) && codexHooksEnabled(string(codexTOMLRaw)) && hasFleetHook(filepath.Join(".codex", "hooks.json"), "codex") && hasAllSkills(filepath.Join(targetHome, ".codex", "skills")),
		"antigravity": hasKey(filepath.Join(".gemini", "config", "mcp_config.json"), "mcpServers", "fleet") && hasKey(filepath.Join(".gemini", "config", "hooks.json"), "", "fleet") && hasAllSkills(filepath.Join(targetHome, ".gemini", "config", "skills")),
	}
}

// SyncOwnerConfigs refreshes harness configs for owner when `fleet sync` runs as root.
func SyncOwnerConfigs(owner string) ([]string, error) {
	if owner == "" || owner == "root" {
		return nil, nil
	}
	home := paths.HomeForUser(owner)
	if home == "" {
		return nil, fmt.Errorf("lookup user %q failed", owner)
	}
	uid, gid, err := paths.LookupUIDGID(owner)
	if err != nil {
		return nil, err
	}
	return Install(InstallOpts{Home: home, UID: &uid, GID: &gid})
}
