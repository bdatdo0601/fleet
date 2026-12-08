// Package styleguide manages the Fleet communication style guide and machine-level harness injection.
package styleguide

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// VaultRelPath is the canonical style guide path inside the lighthouse Assistant vault.
	VaultRelPath = "_agent/STYLE.md"
	// MaxBytes caps the normalized style guide size.
	MaxBytes = 20 * 1024
	// MarkerStart opens the Fleet-managed block inside shared harness instruction files.
	MarkerStart = "<!-- fleet:style-guide:start -->"
	// MarkerEnd closes the Fleet-managed block inside shared harness instruction files.
	MarkerEnd = "<!-- fleet:style-guide:end -->"
	// PluginName is the Antigravity global plugin directory name.
	PluginName = "fleet-style"
)

// DefaultGuide is the initial engineering-adapted ASD-STE100 communication style guide.
const DefaultGuide = `# Communication Style Guide (ASD-STE100 Adapted)

Write responses using Simplified Technical English adapted for software engineering.

## Core Rules
- Keep sentences short (aim for 20 words or fewer).
- Put one idea or one instruction in each sentence.
- Use active voice and name the actor directly (say "the server rejects the token", not "the token is rejected").
- Choose plain, concrete verbs instead of noun phrases (say "configure", not "perform configuration of").
- Use one consistent word for each concept; avoid synonyms for the same component or action.
- Cut filler, hedging, and vague adverbs ("basically", "essentially", "it seems", "simply", "just").
- State facts, risks, and unknowns directly; never guess or smooth over missing checks.

## Structure
- Lead with the direct answer, decision, or outcome in the first sentence.
- Separate procedures from descriptions: use numbered imperative steps for actions and bullets for facts.
- Keep parallel grammar across items in lists and table columns.
- Limit paragraphs to 3 sentences or fewer; split longer explanations into scannable bullets.

## Engineering Exceptions
- Keep code snippets, file paths, CLI commands, identifiers, and exact error messages verbatim.
- Retain standard technical terms ("goroutine", "mutex", "worktree", "TLS") where a simpler word loses precision.
- Follow explicit user formatting requests when a prompt asks for a different structure or level of detail.
`

// ConflictKind classifies a conflict detected while inspecting a harness target.
type ConflictKind string

const (
	ConflictMalformedMarkers ConflictKind = "malformed_markers"
	ConflictManagedDrift     ConflictKind = "managed_drift"
	ConflictExistingStyle    ConflictKind = "existing_style_rules"
)

// Conflict describes one detected conflict or overlap in a target or auxiliary instruction file.
type Conflict struct {
	Kind    ConflictKind `json:"kind"`
	Path    string       `json:"path"`
	Line    int          `json:"line,omitempty"`
	Message string       `json:"message"`
	Snippet string       `json:"snippet,omitempty"`
}

// TargetStatus summarizes the installation state of one harness target.
type TargetStatus string

const (
	StatusMissing   TargetStatus = "missing"
	StatusUpToDate  TargetStatus = "up_to_date"
	StatusOutdated  TargetStatus = "outdated"
	StatusMalformed TargetStatus = "malformed"
)

// Target identifies a machine-level harness instruction destination.
type Target struct {
	Harness            string   `json:"harness"`
	Path               string   `json:"path"`
	PluginManifestPath string   `json:"plugin_manifest_path,omitempty"`
	AuxiliaryPaths     []string `json:"auxiliary_paths,omitempty"`
	ChezmoiPath        string   `json:"chezmoi_path,omitempty"`
	DedicatedFile      bool     `json:"dedicated_file,omitempty"`
}

// Plan describes the inspected state, conflicts, and proposed write for one Target.
type Plan struct {
	Target          Target       `json:"target"`
	Status          TargetStatus `json:"status"`
	Conflicts       []Conflict   `json:"conflicts,omitempty"`
	CurrentContent  string       `json:"-"`
	ProposedContent string       `json:"-"`
	Diff            string       `json:"diff,omitempty"`
	NeedsWrite      bool         `json:"needs_write"`
}

var (
	styleHeadingRE = regexp.MustCompile(`(?i)^#{1,6}\s+.*\b(style|tone|communication|writing|response|formatting|verbosity|voice|ste100|asd-ste100|persona)\b`)
	stylePhraseRE  = regexp.MustCompile(`(?i)\b(asd-ste100|ste100|simplified technical english|active voice|passive voice|be concise|concise responses|tone of voice|writing style|response style|communication style|avoid filler|do not hedge|no filler|short sentences|plain english|always respond in|speak to me|talk to me)\b`)
)

// Normalize canonicalizes line endings, trims leading/trailing blank lines, ensures a trailing newline,
// and validates size and absence of reserved fence markers.
func Normalize(content string) (string, error) {
	s := strings.ReplaceAll(content, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if start >= end {
		return "", errors.New("style guide cannot be empty")
	}
	norm := strings.Join(lines[start:end], "\n") + "\n"
	if len(norm) > MaxBytes {
		return "", fmt.Errorf("style guide exceeds %d bytes (%d bytes)", MaxBytes, len(norm))
	}
	if strings.Contains(norm, MarkerStart) || strings.Contains(norm, MarkerEnd) {
		return "", fmt.Errorf("style guide must not contain reserved markers %q or %q", MarkerStart, MarkerEnd)
	}
	return norm, nil
}

// SHA256Hex returns the lowercase SHA-256 hex digest of content.
func SHA256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// TargetsForHome builds the Target descriptors for the given harnesses under home.
func TargetsForHome(home string, harnesses []string) []Target {
	out := make([]Target, 0, len(harnesses))
	for _, h := range harnesses {
		switch h {
		case "claude":
			t := Target{
				Harness: "claude",
				Path:    filepath.Join(home, ".claude", "CLAUDE.md"),
			}
			cm := filepath.Join(home, ".local", "share", "chezmoi", "dot_claude", "CLAUDE.md")
			if fileExists(cm) {
				t.ChezmoiPath = cm
			}
			out = append(out, t)
		case "codex":
			t := Target{
				Harness: "codex",
				Path:    filepath.Join(home, ".codex", "AGENTS.md"),
			}
			cm := filepath.Join(home, ".local", "share", "chezmoi", "dot_codex", "AGENTS.md")
			if fileExists(cm) {
				t.ChezmoiPath = cm
			}
			out = append(out, t)
		case "antigravity":
			pluginDir := filepath.Join(home, ".gemini", "config", "plugins", PluginName)
			out = append(out, Target{
				Harness:            "antigravity",
				Path:               filepath.Join(pluginDir, "rules", "AGENTS.md"),
				PluginManifestPath: filepath.Join(pluginDir, "plugin.json"),
				AuxiliaryPaths: []string{
					filepath.Join(home, ".gemini", "GEMINI.md"),
					filepath.Join(home, ".gemini", "config", "AGENTS.md"),
				},
				DedicatedFile: true,
			})
		}
	}
	return out
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func expectedPluginManifestJSON() string {
	b, _ := json.MarshalIndent(struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Version     string `json:"version"`
		Description string `json:"description"`
	}{
		Name:        PluginName,
		DisplayName: "Fleet Style Guide",
		Version:     "1.0.0",
		Description: "Machine-level communication style guide managed by fleet style.",
	}, "", "  ")
	return string(b) + "\n"
}

// Inspect evaluates target t against canonicalGuide without modifying disk.
func Inspect(t Target, canonicalGuide string) (Plan, error) {
	norm, err := Normalize(canonicalGuide)
	if err != nil {
		return Plan{}, err
	}
	raw, err := os.ReadFile(t.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Plan{}, err
	}
	current := string(raw)
	plan := Plan{
		Target:         t,
		CurrentContent: current,
	}

	if t.DedicatedFile {
		inspectDedicated(&plan, norm, errors.Is(err, os.ErrNotExist))
	} else {
		inspectFenced(&plan, norm, current)
	}

	if plan.NeedsWrite {
		plan.Diff = UnifiedDiff(t.Path, plan.CurrentContent, plan.ProposedContent)
	}
	return plan, nil
}

func inspectDedicated(plan *Plan, norm string, missing bool) {
	plan.ProposedContent = norm
	manifestOK := true
	if plan.Target.PluginManifestPath != "" {
		rawMan, err := os.ReadFile(plan.Target.PluginManifestPath)
		if err != nil || string(rawMan) != expectedPluginManifestJSON() {
			manifestOK = false
		}
	}

	switch {
	case missing:
		plan.Status = StatusMissing
		plan.NeedsWrite = true
	case plan.CurrentContent != norm:
		plan.Status = StatusOutdated
		plan.NeedsWrite = true
		plan.Conflicts = append(plan.Conflicts, Conflict{
			Kind:    ConflictManagedDrift,
			Path:    plan.Target.Path,
			Message: "installed style guide differs from canonical lighthouse guide",
		})
	case !manifestOK:
		plan.Status = StatusOutdated
		plan.NeedsWrite = true
	default:
		plan.Status = StatusUpToDate
		plan.NeedsWrite = false
	}

	for _, aux := range plan.Target.AuxiliaryPaths {
		rawAux, err := os.ReadFile(aux)
		if err != nil {
			continue
		}
		plan.Conflicts = append(plan.Conflicts, scanStyleConflicts(aux, string(rawAux), 0, 0)...)
	}
}

func inspectFenced(plan *Plan, norm, current string) {
	fencedBlock := MarkerStart + "\n" + norm + MarkerEnd
	span, err := findMarkerSpan(current)
	if err != nil {
		plan.Status = StatusMalformed
		plan.NeedsWrite = false
		plan.Conflicts = append(plan.Conflicts, Conflict{
			Kind:    ConflictMalformedMarkers,
			Path:    plan.Target.Path,
			Message: err.Error(),
		})
		return
	}

	if !span.found {
		plan.Status = StatusMissing
		plan.NeedsWrite = true
		if strings.TrimSpace(current) == "" {
			plan.ProposedContent = fencedBlock + "\n"
		} else {
			plan.ProposedContent = strings.TrimRight(current, "\n") + "\n\n" + fencedBlock + "\n"
		}
		plan.Conflicts = append(plan.Conflicts, scanStyleConflicts(plan.Target.Path, current, 0, 0)...)
		return
	}

	startLine := 1 + strings.Count(current[:span.start], "\n")
	endLine := 1 + strings.Count(current[:span.end], "\n")
	plan.Conflicts = append(plan.Conflicts, scanStyleConflicts(plan.Target.Path, current, startLine, endLine)...)

	proposed := current[:span.start] + fencedBlock + current[span.end:]
	if proposed == current {
		plan.Status = StatusUpToDate
		plan.ProposedContent = current
		plan.NeedsWrite = false
		return
	}
	plan.Status = StatusOutdated
	plan.ProposedContent = proposed
	plan.NeedsWrite = true
	plan.Conflicts = append(plan.Conflicts, Conflict{
		Kind:    ConflictManagedDrift,
		Path:    plan.Target.Path,
		Line:    startLine,
		Message: "existing managed style block differs from canonical lighthouse guide",
	})
}

type markerSpan struct {
	found bool
	start int
	end   int
}

func findMarkerSpan(text string) (markerSpan, error) {
	startCount := strings.Count(text, MarkerStart)
	endCount := strings.Count(text, MarkerEnd)
	if startCount == 0 && endCount == 0 {
		return markerSpan{}, nil
	}
	if startCount != endCount {
		return markerSpan{}, fmt.Errorf("mismatched markers: found %d start and %d end", startCount, endCount)
	}
	if startCount > 1 {
		return markerSpan{}, fmt.Errorf("duplicate markers: found %d managed blocks", startCount)
	}
	startIdx := strings.Index(text, MarkerStart)
	endIdx := strings.Index(text, MarkerEnd)
	if endIdx < startIdx {
		return markerSpan{}, errors.New("malformed markers: end marker appears before start marker")
	}
	return markerSpan{
		found: true,
		start: startIdx,
		end:   endIdx + len(MarkerEnd),
	}, nil
}

// ValidateMergedMarkers checks that a user-edited fenced file still has valid markers.
func ValidateMergedMarkers(t Target, content string) error {
	if t.DedicatedFile {
		_, err := Normalize(content)
		return err
	}
	span, err := findMarkerSpan(content)
	if err != nil {
		return err
	}
	if !span.found {
		return fmt.Errorf("edited file is missing %s ... %s markers", MarkerStart, MarkerEnd)
	}
	return nil
}

func scanStyleConflicts(path, text string, skipStartLine, skipEndLine int) []Conflict {
	var out []Conflict
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for idx, line := range lines {
		lineNo := idx + 1
		if skipStartLine > 0 && lineNo >= skipStartLine && lineNo <= skipEndLine {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if styleHeadingRE.MatchString(trimmed) || stylePhraseRE.MatchString(trimmed) {
			out = append(out, Conflict{
				Kind:    ConflictExistingStyle,
				Path:    path,
				Line:    lineNo,
				Message: "existing style/tone instruction outside managed block",
				Snippet: truncateSnippet(trimmed, 120),
			})
		}
	}
	return out
}

func truncateSnippet(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

// Apply atomically writes content to target t (with optional .fleet-style.bak backup) and writes
// any companion plugin manifest required by the target.
func Apply(t Target, content string, backup bool) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(t.Path); err == nil {
		mode = fi.Mode().Perm()
		if backup {
			raw, readErr := os.ReadFile(t.Path)
			if readErr != nil {
				return readErr
			}
			if err := atomicWriteFile(t.Path+".fleet-style.bak", raw, mode); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err := atomicWriteFile(t.Path, []byte(content), mode); err != nil {
		return err
	}
	if t.PluginManifestPath != "" {
		if err := atomicWriteFile(t.PluginManifestPath, []byte(expectedPluginManifestJSON()), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".fleet-style-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Uninstall removes the Fleet-managed style block or dedicated Antigravity plugin from target t.
func Uninstall(t Target, dryRun bool) (changed bool, diff string, err error) {
	if t.DedicatedFile {
		return uninstallDedicated(t, dryRun)
	}
	raw, readErr := os.ReadFile(t.Path)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return false, "", nil
		}
		return false, "", readErr
	}
	current := string(raw)
	span, err := findMarkerSpan(current)
	if err != nil {
		return false, "", fmt.Errorf("%s: %w", t.Path, err)
	}
	if !span.found {
		return false, "", nil
	}

	before := strings.TrimRight(current[:span.start], "\n")
	after := strings.TrimLeft(current[span.end:], "\n")
	var next string
	switch {
	case strings.TrimSpace(before) == "" && strings.TrimSpace(after) == "":
		next = ""
	case strings.TrimSpace(before) == "":
		next = after
	case strings.TrimSpace(after) == "":
		next = before + "\n"
	default:
		next = before + "\n\n" + after
	}

	diff = UnifiedDiff(t.Path, current, next)
	if dryRun {
		return true, diff, nil
	}
	if next == "" {
		if err := os.Remove(t.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, "", err
		}
		return true, diff, nil
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(t.Path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := atomicWriteFile(t.Path, []byte(next), mode); err != nil {
		return false, "", err
	}
	return true, diff, nil
}

func uninstallDedicated(t Target, dryRun bool) (bool, string, error) {
	raw, readErr := os.ReadFile(t.Path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, "", readErr
	}
	manifestExists := t.PluginManifestPath != "" && fileExists(t.PluginManifestPath)
	if errors.Is(readErr, os.ErrNotExist) && !manifestExists {
		return false, "", nil
	}
	diff := UnifiedDiff(t.Path, string(raw), "")
	if dryRun {
		return true, diff, nil
	}
	if err := os.Remove(t.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, "", err
	}
	if t.PluginManifestPath != "" {
		if err := os.Remove(t.PluginManifestPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, "", err
		}
	}
	// Best-effort cleanup of empty plugin directories.
	_ = os.Remove(filepath.Dir(t.Path))
	if t.PluginManifestPath != "" {
		_ = os.Remove(filepath.Dir(t.PluginManifestPath))
	}
	return true, diff, nil
}
