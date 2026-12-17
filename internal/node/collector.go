package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/transcript"
)

const (
	maxArtifactReadBytes = 256 * 1024
	maxGitDiffBytes      = 128 * 1024
	gitCmdTimeout        = 3 * time.Second
)

func firstHeadingOrName(path string, raw []byte) string {
	for line := range strings.SplitSeq(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "#") {
			t = strings.TrimSpace(strings.TrimLeft(t, "#"))
			if t != "" {
				return agents.TruncateRunes(t, 120)
			}
		}
		break
	}
	return filepath.Base(path)
}

func classifyArtifactKind(name string) string {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "plan") || strings.Contains(lower, "task") || strings.Contains(lower, "walkthrough") {
		return "plan"
	}
	return "artifact"
}

func scanMarkdownDir(dir, prefix string, limit int) []agents.ArtifactInfo {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []agents.ArtifactInfo
	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		full := filepath.Join(dir, ent.Name())
		fi, err := ent.Info()
		if err != nil || fi.Size() > 2<<20 {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		rel := ent.Name()
		if prefix != "" {
			rel = prefix + "/" + ent.Name()
		}
		out = append(out, agents.ArtifactInfo{
			Path:      rel,
			Kind:      classifyArtifactKind(ent.Name()),
			Title:     firstHeadingOrName(full, raw),
			SizeBytes: fi.Size(),
			SHA256:    hex.EncodeToString(sum[:8]),
			UpdatedAt: fi.ModTime().UTC().Format(time.RFC3339),
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// CollectSessionArtifacts discovers high-signal markdown artifacts for a session (Agy brain docs, Claude plans).
func CollectSessionArtifacts(harness, rawID, _ string) []agents.ArtifactInfo {
	norm, ok := agents.NormalizeProvider(harness)
	if !ok || strings.TrimSpace(rawID) == "" {
		return nil
	}
	switch norm {
	case "antigravity":
		if session.ValidateRawSessionID(rawID) != nil {
			return nil
		}
		brainDir := filepath.Join(session.AgyAppDataDir(), "brain", rawID)
		return scanMarkdownDir(brainDir, "", 32)
	case "claude":
		home, _ := os.UserHomeDir()
		if home == "" {
			return nil
		}
		plansDir := filepath.Join(home, ".claude", "plans")
		// Index only plans modified in the last 24h to avoid attaching unrelated historical plans.
		all := scanMarkdownDir(plansDir, "plans", 24)
		cutoff := time.Now().Add(-24 * time.Hour)
		var recent []agents.ArtifactInfo
		for _, a := range all {
			if ts, err := time.Parse(time.RFC3339, a.UpdatedAt); err == nil && ts.After(cutoff) {
				recent = append(recent, a)
			}
		}
		return recent
	default:
		return nil
	}
}

func resolveArtifactFilePath(harness, rawID, relPath string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(relPath))
	if clean == "" || clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("invalid artifact path %q", relPath)
	}
	norm, _ := agents.NormalizeProvider(harness)
	var baseDir string
	switch norm {
	case "antigravity":
		if err := session.ValidateRawSessionID(rawID); err != nil {
			return "", err
		}
		baseDir = filepath.Join(session.AgyAppDataDir(), "brain", rawID)
	case "claude":
		home, _ := os.UserHomeDir()
		clean = strings.TrimPrefix(clean, "plans/")
		baseDir = filepath.Join(home, ".claude", "plans")
	default:
		return "", fmt.Errorf("provider %q has no local artifact store", norm)
	}
	full := filepath.Join(baseDir, clean)
	absBase, err1 := filepath.Abs(baseDir)
	absFull, err2 := filepath.Abs(full)
	if err1 != nil || err2 != nil || !strings.HasPrefix(absFull, absBase+string(filepath.Separator)) {
		return "", fmt.Errorf("artifact path escapes base directory")
	}
	realBase, err1 := filepath.EvalSymlinks(absBase)
	realFull, err2 := filepath.EvalSymlinks(absFull)
	if err1 != nil || err2 != nil {
		return "", fmt.Errorf("resolve artifact path: %w", cmp.Or(err1, err2))
	}
	if !strings.HasPrefix(realFull, realBase+string(filepath.Separator)) {
		return "", fmt.Errorf("artifact symlink escapes base directory")
	}
	return realFull, nil
}

// CollectGitInfo returns (repo, branch, shortStatus, diffStat) for cwd.
func CollectGitInfo(ctx context.Context, cwd string) (repo, branch, status, diffStat string) {
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		return "", "", "", ""
	}
	runGit := func(args ...string) string {
		gCtx, cancel := context.WithTimeout(ctx, gitCmdTimeout)
		defer cancel()
		out, err := exec.CommandContext(gCtx, "git", append([]string{"--no-optional-locks", "-C", dir}, args...)...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	top := runGit("rev-parse", "--show-toplevel")
	if top == "" {
		return agents.RepoNameFromPath(dir), "", "", ""
	}
	repo = filepath.Base(top)
	branch = runGit("rev-parse", "--abbrev-ref", "HEAD")
	status = runGit("status", "--short")
	diffStat = runGit("diff", "--stat", "HEAD")
	if diffStat == "" {
		diffStat = runGit("diff", "--stat")
	}
	return repo, branch, status, diffStat
}

// CollectGitRemoteURL returns a normalized HTTPS repository web URL for origin in cwd, or "".
func CollectGitRemoteURL(ctx context.Context, cwd string) string {
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		return ""
	}
	gCtx, cancel := context.WithTimeout(ctx, gitCmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(gCtx, "git", "--no-optional-locks", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	return agents.NormalizeGitRemoteWebURL(string(out))
}

// ReadGitDiff returns the live working tree diff for cwd, bounded to maxChars.
func ReadGitDiff(cwd string, maxChars int) (string, bool, error) {
	if strings.TrimSpace(cwd) == "" {
		return "", false, fmt.Errorf("session has no working directory")
	}
	if maxChars <= 0 {
		maxChars = maxGitDiffBytes
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", cwd, "diff", "HEAD").Output()
	if err != nil {
		out, err = exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", cwd, "diff").Output()
		if err != nil {
			return "", false, fmt.Errorf("git diff failed: %w", err)
		}
	}
	s := string(out)
	truncated := len(s) > maxChars
	if truncated {
		s = s[:maxChars]
	}
	return s, truncated, nil
}

// ReadArtifact handles `node.read_artifact` for kind="artifact", "git_diff", or "transcript".
func ReadArtifact(p agents.NodeReadArtifactParams) (agents.NodeReadArtifactResult, error) {
	maxChars := p.MaxChars
	if maxChars <= 0 {
		maxChars = maxArtifactReadBytes
	}
	switch cmp.Or(strings.ToLower(strings.TrimSpace(p.Kind)), "artifact") {
	case "git_diff":
		diff, trunc, err := ReadGitDiff(p.CWD, maxChars)
		if err != nil {
			return agents.NodeReadArtifactResult{}, err
		}
		return agents.NodeReadArtifactResult{
			Kind:      "git_diff",
			Path:      "git diff HEAD",
			Title:     "Working Tree Diff",
			Content:   diff,
			Truncated: trunc,
		}, nil

	case "transcript":
		res, err := transcript.ReadFull(agents.TranscriptRequest{
			SessionID:      p.SessionID,
			Harness:        p.Harness,
			FullRawID:      p.FullRawID,
			CWD:            p.CWD,
			TranscriptPath: p.TranscriptPath,
			FinalOnly:      p.FinalOnly,
			LastN:          p.LastN,
			MaxChars:       maxChars,
		})
		if err != nil {
			return agents.NodeReadArtifactResult{}, err
		}
		var b strings.Builder
		for _, it := range res.Items {
			fmt.Fprintf(&b, "[%s]\n%s\n\n", it.Role, it.Text)
		}
		return agents.NodeReadArtifactResult{
			Kind:      "transcript",
			Path:      res.TranscriptPath,
			Title:     "Transcript",
			Content:   strings.TrimSpace(b.String()),
			Truncated: res.Truncated,
		}, nil

	default:
		full, err := resolveArtifactFilePath(p.Harness, p.FullRawID, p.Path)
		if err != nil {
			return agents.NodeReadArtifactResult{}, err
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			return agents.NodeReadArtifactResult{}, err
		}
		title := firstHeadingOrName(full, raw)
		content := string(raw)
		truncated := len(content) > maxChars
		if truncated {
			content = content[:maxChars]
		}
		return agents.NodeReadArtifactResult{
			Kind:      classifyArtifactKind(filepath.Base(full)),
			Path:      p.Path,
			Title:     title,
			Content:   content,
			Truncated: truncated,
		}, nil
	}
}

// TurnDigestOpts configures BuildTurnDigest.
type TurnDigestOpts struct {
	Harness           string
	RawID             string
	TranscriptPath    string
	CWD               string
	StopReason        string
	HookLastAssistant string
	GitBranch         string
	GitDiffStat       string
	TurnNum           int
	FlushWait         time.Duration
}

// BuildTurnDigest extracts a filtered ACP v2-style turn summary from a session's transcript and git worktree.
// Noisy read/search tool calls are filtered out at the edge; edits, commands, errors, and final output are retained.
func BuildTurnDigest(ctx context.Context, opts TurnDigestOpts) *agents.TurnDigest {
	tp := strings.TrimSpace(opts.TranscriptPath)
	if tp == "" {
		tp = transcript.FindSession(opts.Harness, opts.RawID, opts.CWD)
	}
	var tail []agents.TailItem
	if tp != "" {
		_, tail = transcript.ReadTail(opts.Harness, tp, opts.CWD, 40)
	}
	hookMsg := strings.TrimSpace(opts.HookLastAssistant)
	if hookMsg == "" && tp != "" && len(tail) > 0 && tail[len(tail)-1].Role == "tool" && opts.FlushWait > 0 {
		timer := time.NewTimer(opts.FlushWait)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
			_, tail = transcript.ReadTail(opts.Harness, tp, opts.CWD, 40)
		}
	}
	if len(tail) == 0 && opts.CWD == "" && hookMsg == "" {
		return nil
	}
	finalAssistant, userPrompt := extractTurnMessages(tail)
	if hookMsg != "" {
		finalAssistant = agents.TruncateRunes(hookMsg, transcript.MaxLastAssistantRunes)
	}
	d := &agents.TurnDigest{
		TurnNumber:     opts.TurnNum,
		StopReason:     cmp.Or(opts.StopReason, "end_turn"),
		CompletedAt:    time.Now().UTC().Format(time.RFC3339),
		FinalAssistant: finalAssistant,
		UserPrompt:     userPrompt,
		GitBranch:      opts.GitBranch,
		GitDiffStat:    opts.GitDiffStat,
	}
	collectTurnToolActivity(tail, d)
	if d.FinalAssistant == "" && d.UserPrompt == "" && d.GitDiffStat == "" && len(d.ToolErrors) == 0 {
		return nil
	}
	return d
}

func extractTurnMessages(tail []agents.TailItem) (finalAssistant, userPrompt string) {
	for _, it := range slices.Backward(tail) {
		if finalAssistant == "" && it.Role == "assistant" && strings.TrimSpace(it.Text) != "" {
			finalAssistant = agents.TruncateRunes(strings.TrimSpace(it.Text), 12000)
		}
		if userPrompt == "" && it.Role == "user" && strings.TrimSpace(it.Text) != "" {
			userPrompt = agents.TruncateRunes(strings.TrimSpace(it.Text), 400)
		}
		if finalAssistant != "" && userPrompt != "" {
			break
		}
	}
	return finalAssistant, userPrompt
}

func collectTurnToolActivity(tail []agents.TailItem, d *agents.TurnDigest) {
	seenFiles := map[string]bool{}
	seenCmds := map[string]bool{}
	for _, it := range tail {
		if it.Role != "tool" {
			continue
		}
		txt := strings.TrimSpace(it.Text)
		lower := strings.ToLower(txt)
		switch {
		case strings.Contains(lower, "error") || strings.Contains(lower, "failed"):
			if len(d.ToolErrors) < 5 {
				d.ToolErrors = append(d.ToolErrors, agents.TruncateRunes(txt, 240))
			}
		case strings.HasPrefix(lower, "edit") || strings.HasPrefix(lower, "write") || strings.HasPrefix(lower, "replace"):
			if !seenFiles[txt] && len(d.FilesModified) < 15 {
				seenFiles[txt] = true
				d.FilesModified = append(d.FilesModified, agents.TruncateRunes(txt, 160))
			}
		case strings.HasPrefix(lower, "bash") || strings.HasPrefix(lower, "run_command") || strings.HasPrefix(lower, "shell"):
			if !seenCmds[txt] && len(d.CommandsRun) < 10 {
				seenCmds[txt] = true
				d.CommandsRun = append(d.CommandsRun, agents.TruncateRunes(txt, 160))
			}
		}
	}
}
