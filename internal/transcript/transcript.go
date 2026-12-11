// Package transcript discovers and parses local Claude, Codex, and Antigravity transcript JSONL files.
package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

const (
	// MaxTailScanBytes caps the trailing bytes scanned during fast hook heartbeats.
	MaxTailScanBytes = 256 * 1024
	// MaxFullScanBytes caps the trailing bytes scanned during on-demand full transcript reads.
	MaxFullScanBytes = 32 << 20
	// MaxTranscriptLineBytes bounds a single JSONL line to prevent OOM on adversarial/corrupt lines.
	MaxTranscriptLineBytes = 4 * 1024 * 1024
	// MaxTailItemRunes caps normal tail entries stored in heartbeats.
	MaxTailItemRunes = 400
	// MaxLastAssistantRunes caps the final assistant response stored in heartbeats.
	MaxLastAssistantRunes = 12000
)

var (
	userRequestRE       = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	claudeProjectSlugRE = regexp.MustCompile(`[^a-zA-Z0-9-]`)
)

func isRegularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func readBoundedTranscriptLine(br *bufio.Reader) ([]byte, bool, error) {
	var buf []byte
	tooLong := false
	for {
		frag, err := br.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > MaxTranscriptLineBytes {
				tooLong = true
				buf = nil
			} else if len(frag) > 0 {
				buf = append(buf, frag...)
			}
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, tooLong, err
		}
	}
}

func discardPartialTranscriptLine(br *bufio.Reader) (reachedEOF bool, err error) {
	for {
		_, err = br.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return errors.Is(err, io.EOF), err
		}
	}
}

func findLastCompleteLineStart(f *os.File, fileSize, maxLookback int64) (int64, bool) {
	end := fileSize
	var tailBuf [1]byte
	for end > 0 {
		if _, err := f.ReadAt(tailBuf[:], end-1); err != nil {
			return 0, false
		}
		if tailBuf[0] != '\n' && tailBuf[0] != '\r' {
			break
		}
		end--
	}
	if end == 0 {
		return 0, false
	}
	minStart := max(fileSize-maxLookback, 0)
	const chunkSize = 64 * 1024
	buf := make([]byte, chunkSize)
	pos := end
	for pos > minStart {
		step := min(chunkSize, pos-minStart)
		readAt := pos - step
		n, err := f.ReadAt(buf[:step], readAt)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, false
		}
		if idx := bytes.LastIndexByte(buf[:n], '\n'); idx >= 0 {
			return readAt + int64(idx) + 1, true
		}
		pos = readAt
	}
	return 0, minStart == 0
}

func firstLineCWDMatch(path, cwd string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	firstLine, tooLong, err := readBoundedTranscriptLine(bufio.NewReader(f))
	if tooLong || (err != nil && !errors.Is(err, io.EOF)) {
		return false
	}
	trimmed := strings.TrimSpace(string(firstLine))
	if trimmed == "" {
		return false
	}
	var obj struct {
		Payload struct {
			CWD string `json:"cwd"`
		} `json:"payload"`
	}
	return json.Unmarshal([]byte(trimmed), &obj) == nil && obj.Payload.CWD == cwd
}

// FindCodex locates the most recent Codex rollout JSONL matching cwd.
func FindCodex(cwd, codexHome string) string {
	if cwd == "" {
		return ""
	}
	if codexHome == "" {
		h, _ := os.UserHomeDir()
		codexHome = filepath.Join(h, ".codex")
	}
	sessionsDir := filepath.Join(codexHome, "sessions")
	info, err := os.Stat(sessionsDir)
	if err != nil || !info.IsDir() {
		return ""
	}
	cutoff := time.Now().Add(-7200 * time.Second)
	type cand struct {
		mtime time.Time
		path  string
	}
	var cands []cand
	_ = filepath.WalkDir(sessionsDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".jsonl") {
			if fi, fiErr := d.Info(); fiErr == nil && !fi.ModTime().Before(cutoff) {
				cands = append(cands, cand{mtime: fi.ModTime(), path: p})
			}
		}
		return nil
	})
	sort.Slice(cands, func(i, j int) bool { return cands[i].mtime.After(cands[j].mtime) })
	if len(cands) > 10 {
		cands = cands[:10]
	}
	for _, c := range cands {
		if firstLineCWDMatch(c.path, cwd) {
			return c.path
		}
	}
	return ""
}

// FindClaude locates the Claude Code transcript JSONL for a session ID.
func FindClaude(cwd, fullRawID, claudeHome string) string {
	if fullRawID == "" || strings.HasPrefix(fullRawID, "pid-") || strings.ContainsAny(fullRawID, `/\`) || strings.Contains(fullRawID, "..") {
		return ""
	}
	if claudeHome == "" {
		h, _ := os.UserHomeDir()
		claudeHome = filepath.Join(h, ".claude")
	}
	projectsDir := filepath.Join(claudeHome, "projects")
	filename := fullRawID + ".jsonl"
	if cwd != "" {
		slug := claudeProjectSlugRE.ReplaceAllString(cwd, "-")
		cand := filepath.Join(projectsDir, slug, filename)
		if isRegularFile(cand) {
			return cand
		}
	}
	matches, err := filepath.Glob(filepath.Join(projectsDir, "*", filename))
	if err != nil {
		return ""
	}
	for _, m := range matches {
		if isRegularFile(m) {
			return m
		}
	}
	return ""
}

// FindCodexForSession locates a Codex rollout JSONL matching fullRawID, falling back to CWD matching.
func FindCodexForSession(fullRawID, cwd, codexHome string) string {
	if codexHome == "" {
		h, _ := os.UserHomeDir()
		codexHome = filepath.Join(h, ".codex")
	}
	if fullRawID != "" && !strings.HasPrefix(fullRawID, "pid-") && !strings.ContainsAny(fullRawID, `/\`) && !strings.Contains(fullRawID, "..") {
		sessionsDir := filepath.Join(codexHome, "sessions")
		if info, err := os.Stat(sessionsDir); err == nil && info.IsDir() {
			exact := fullRawID + ".jsonl"
			suffix := "-" + exact
			var bestPath string
			var bestTime time.Time
			_ = filepath.WalkDir(sessionsDir, func(p string, d os.DirEntry, walkErr error) error {
				if walkErr == nil && !d.IsDir() {
					name := d.Name()
					if name == exact || strings.HasSuffix(name, suffix) {
						if fi, fiErr := d.Info(); fiErr == nil && (bestPath == "" || fi.ModTime().After(bestTime)) {
							bestPath = p
							bestTime = fi.ModTime()
						}
					}
				}
				return nil
			})
			if bestPath != "" {
				return bestPath
			}
		}
	}
	return FindCodex(cwd, codexHome)
}

// FindAntigravity locates the local Antigravity conversation transcript JSONL,
// preferring transcript_full.jsonl over transcript.jsonl when present.
func FindAntigravity(fullRawID, agyDataDir string) string {
	if fullRawID == "" || fullRawID == "agy" || strings.HasPrefix(fullRawID, "pid-") || strings.ContainsAny(fullRawID, `/\`) || strings.Contains(fullRawID, "..") {
		return ""
	}
	if agyDataDir == "" {
		if envDir := strings.TrimSpace(os.Getenv("FLEET_AGY_APP_DATA_DIR")); envDir != "" {
			agyDataDir = envDir
		} else {
			h, _ := os.UserHomeDir()
			agyDataDir = filepath.Join(h, ".gemini", "antigravity")
		}
	}
	logsDir := filepath.Join(agyDataDir, "brain", fullRawID, ".system_generated", "logs")
	for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		cand := filepath.Join(logsDir, name)
		if isRegularFile(cand) {
			return cand
		}
	}
	return ""
}

// FindSession resolves the local transcript file path for a harness session.
func FindSession(harness, fullRawID, cwd string) string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude":
		return FindClaude(cwd, fullRawID, "")
	case "codex":
		return FindCodexForSession(fullRawID, cwd, "")
	case "antigravity", "agy":
		return FindAntigravity(fullRawID, "")
	default:
		return ""
	}
}

func allowedTranscriptRoot(harness string) string {
	switch harness {
	case "claude":
		claudeHome := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if claudeHome == "" {
			h, _ := os.UserHomeDir()
			claudeHome = filepath.Join(h, ".claude")
		}
		return filepath.Join(claudeHome, "projects")
	case "codex":
		codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexHome == "" {
			h, _ := os.UserHomeDir()
			codexHome = filepath.Join(h, ".codex")
		}
		return filepath.Join(codexHome, "sessions")
	case "antigravity":
		agyDataDir := strings.TrimSpace(os.Getenv("FLEET_AGY_APP_DATA_DIR"))
		if agyDataDir == "" {
			h, _ := os.UserHomeDir()
			agyDataDir = filepath.Join(h, ".gemini", "antigravity")
		}
		return filepath.Join(agyDataDir, "brain")
	default:
		return ""
	}
}

func isContainedTranscriptPath(harness, path string) bool {
	if !strings.HasSuffix(strings.ToLower(path), ".jsonl") {
		return false
	}
	root := allowedTranscriptRoot(harness)
	if root == "" {
		return false
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return strings.HasPrefix(realPath, realRoot+string(filepath.Separator))
}

// ResolvePath resolves the best local transcript path for full reading.
func ResolvePath(harness, transcriptPath, fullRawID, cwd string) string {
	clean := strings.TrimSpace(transcriptPath)
	h := strings.ToLower(strings.TrimSpace(harness))
	if h == "agy" {
		h = "antigravity"
	}
	if clean != "" {
		if !isRegularFile(clean) || !isContainedTranscriptPath(h, clean) {
			return ""
		}
		if h == "antigravity" && filepath.Base(clean) == "transcript.jsonl" {
			fullSibling := filepath.Join(filepath.Dir(clean), "transcript_full.jsonl")
			if isRegularFile(fullSibling) && isContainedTranscriptPath(h, fullSibling) {
				return fullSibling
			}
		}
		return clean
	}
	return FindSession(h, fullRawID, cwd)
}

func extractTextBlocks(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if (b.Type == "text" || b.Type == "input_text" || b.Type == "output_text") && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// FmtTool formats a tool call name and arguments into a compact human-readable label.
func FmtTool(name string, args any) string {
	toolName := cmp.Or(name, "tool")
	if m, ok := args.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 3 {
			keys = keys[:3]
		}
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, agents.TruncateRunes(fmt.Sprint(m[k]), 60)))
		}
		if len(parts) > 0 {
			return fmt.Sprintf("%s(%s)", toolName, strings.Join(parts, ", "))
		}
		return toolName
	}
	if s, ok := args.(string); ok && strings.TrimSpace(s) != "" {
		return fmt.Sprintf("%s(%s)", toolName, agents.TruncateRunes(strings.TrimSpace(s), 100))
	}
	return toolName
}

func maybeTruncate(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	return agents.TruncateRunes(s, maxRunes)
}

func parseClaudeLine(raw []byte, itemMax, assistantMax int) []agents.TailItem {
	var ev struct {
		Type    string `json:"type"`
		IsMeta  bool   `json:"isMeta"`
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Message == nil {
		return nil
	}
	if ev.Type == "user" && !ev.IsMeta {
		if text := extractTextBlocks(ev.Message.Content); text != "" {
			return []agents.TailItem{{Role: "user", Text: maybeTruncate(text, itemMax)}}
		}
		return nil
	}
	if ev.Type != "assistant" {
		return nil
	}
	trimmed := bytes.TrimSpace(ev.Message.Content)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil && strings.TrimSpace(s) != "" {
			return []agents.TailItem{{Role: "assistant", Text: maybeTruncate(strings.TrimSpace(s), assistantMax)}}
		}
		return nil
	}
	var blocks []struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Name  string `json:"name"`
		Input any    `json:"input"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return nil
	}
	var items []agents.TailItem
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if txt := strings.TrimSpace(b.Text); txt != "" {
				items = append(items, agents.TailItem{Role: "assistant", Text: maybeTruncate(txt, assistantMax)})
			}
		case "tool_use":
			items = append(items, agents.TailItem{Role: "tool", Text: maybeTruncate(FmtTool(b.Name, b.Input), itemMax)})
		}
	}
	return items
}

func parseCodexLine(raw []byte, itemMax, assistantMax int) []agents.TailItem {
	var ev struct {
		Type    string `json:"type"`
		Payload *struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			Name      string          `json:"name"`
			Arguments any             `json:"arguments"`
			Input     any             `json:"input"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "response_item" || ev.Payload == nil {
		return nil
	}
	p := ev.Payload
	if p.Type == "message" && (p.Role == "user" || p.Role == "assistant") {
		text := extractTextBlocks(p.Content)
		if text == "" || strings.HasPrefix(text, "<environment_context>") || strings.HasPrefix(text, "<permissions") {
			return nil
		}
		limit := itemMax
		if p.Role == "assistant" {
			limit = assistantMax
		}
		return []agents.TailItem{{Role: p.Role, Text: maybeTruncate(text, limit)}}
	}
	if p.Type == "function_call" || p.Type == "custom_tool_call" || p.Type == "local_shell_call" {
		args := p.Arguments
		if args == nil {
			args = p.Input
		}
		return []agents.TailItem{{Role: "tool", Text: maybeTruncate(FmtTool(cmp.Or(p.Name, p.Type), args), itemMax)}}
	}
	return nil
}

func parseAntigravityLine(raw []byte, itemMax, assistantMax int) []agents.TailItem {
	var ev struct {
		Type      string `json:"type"`
		Content   string `json:"content"`
		ToolCalls []struct {
			Name string `json:"name"`
			Tool string `json:"tool"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return nil
	}
	if ev.Type == "USER_INPUT" {
		text := ev.Content
		if m := userRequestRE.FindStringSubmatch(text); len(m) > 1 {
			text = m[1]
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			return []agents.TailItem{{Role: "user", Text: maybeTruncate(trimmed, itemMax)}}
		}
		return nil
	}
	if ev.Type != "PLANNER_RESPONSE" && ev.Type != "EXECUTOR_RESPONSE" && ev.Type != "MODEL_RESPONSE" && len(ev.ToolCalls) == 0 {
		return nil
	}
	var items []agents.TailItem
	if txt := strings.TrimSpace(ev.Content); txt != "" {
		items = append(items, agents.TailItem{Role: "assistant", Text: maybeTruncate(txt, assistantMax)})
	}
	if len(ev.ToolCalls) > 0 {
		names := make([]string, len(ev.ToolCalls))
		for i, tc := range ev.ToolCalls {
			names[i] = cmp.Or(tc.Name, tc.Tool, "tool")
		}
		items = append(items, agents.TailItem{Role: "tool", Text: maybeTruncate(strings.Join(names, ", "), itemMax)})
	}
	return items
}

// NormalizeTailLengths trims all tail entries to MaxTailItemRunes except the last assistant message.
func NormalizeTailLengths(tail []agents.TailItem) {
	lastAssistantIdx := -1
	for i, it := range tail {
		if it.Role == "assistant" {
			lastAssistantIdx = i
		}
	}
	for i := range tail {
		limit := MaxTailItemRunes
		if i == lastAssistantIdx {
			limit = MaxLastAssistantRunes
		}
		tail[i].Text = agents.TruncateRunes(tail[i].Text, limit)
	}
}

func lineParser(harness string, itemMax, assistantMax int) func([]byte) []agents.TailItem {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude":
		return func(raw []byte) []agents.TailItem { return parseClaudeLine(raw, itemMax, assistantMax) }
	case "codex":
		return func(raw []byte) []agents.TailItem { return parseCodexLine(raw, itemMax, assistantMax) }
	case "antigravity", "agy":
		return func(raw []byte) []agents.TailItem { return parseAntigravityLine(raw, itemMax, assistantMax) }
	default:
		return nil
	}
}

func scanTranscriptTailWindow(f *os.File, start int64, parser func([]byte) []agents.TailItem) []agents.TailItem {
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil
		}
	}
	br := bufio.NewReader(f)
	if start > 0 {
		reachedEOF, _ := discardPartialTranscriptLine(br)
		if reachedEOF {
			return nil
		}
	}
	var items []agents.TailItem
	for {
		line, tooLong, err := readBoundedTranscriptLine(br)
		if !tooLong {
			if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
				items = append(items, parser(trimmed)...)
			}
		}
		if err != nil {
			break
		}
	}
	return items
}

func readTailSingleLargeLine(f *os.File, fileSize, start int64, parser func([]byte) []agents.TailItem) []agents.TailItem {
	lastStart, ok := findLastCompleteLineStart(f, fileSize, MaxTranscriptLineBytes)
	if !ok || lastStart >= start {
		return nil
	}
	if _, err := f.Seek(lastStart, io.SeekStart); err != nil {
		return nil
	}
	line, tooLong, rErr := readBoundedTranscriptLine(bufio.NewReaderSize(f, 64*1024))
	if tooLong || (rErr != nil && !errors.Is(rErr, io.EOF)) {
		return nil
	}
	if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
		return parser(trimmed)
	}
	return nil
}

// ReadTail reads up to the last maxItems normalized events from a harness transcript JSONL.
func ReadTail(harness, transcriptPath, cwd string, maxItems int) (string, []agents.TailItem) {
	if maxItems <= 0 {
		maxItems = 20
	}
	parser := lineParser(harness, MaxTailItemRunes, MaxLastAssistantRunes)
	resolved := transcriptPath
	if (resolved == "" || !isRegularFile(resolved)) && harness == "codex" && cwd != "" {
		resolved = FindCodex(cwd, "")
	}
	if parser == nil || resolved == "" || !isRegularFile(resolved) {
		return "", []agents.TailItem{}
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", []agents.TailItem{}
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", []agents.TailItem{}
	}
	start := max(fi.Size()-MaxTailScanBytes, 0)
	items := scanTranscriptTailWindow(f, start, parser)
	if len(items) == 0 && start > 0 {
		items = readTailSingleLargeLine(f, fi.Size(), start, parser)
	}
	tail := items
	if len(tail) > maxItems {
		tail = tail[len(tail)-maxItems:]
	}
	if tail == nil {
		tail = []agents.TailItem{}
	}
	NormalizeTailLengths(tail)
	summary := ""
	for _, it := range slices.Backward(items) {
		if it.Role == "user" && it.Text != "" {
			summary = agents.TruncateRunes(it.Text, 160)
			break
		}
	}
	return summary, tail
}

// ReadFull reads and parses the complete untruncated transcript JSONL for a local harness session.
func ReadFull(req agents.TranscriptRequest) (agents.TranscriptResult, error) {
	harness := strings.ToLower(strings.TrimSpace(req.Harness))
	if harness == "agy" {
		harness = "antigravity"
	}
	parser := lineParser(harness, 0, 0)
	if parser == nil {
		return agents.TranscriptResult{}, fmt.Errorf("unsupported harness %q", req.Harness)
	}
	resolved := ResolvePath(harness, req.TranscriptPath, req.FullRawID, req.CWD)
	if resolved == "" {
		return agents.TranscriptResult{}, fmt.Errorf("transcript file not found for %s session %s: %w", harness, cmp.Or(req.FullRawID, req.SessionID), os.ErrNotExist)
	}
	f, err := os.Open(resolved)
	if err != nil {
		return agents.TranscriptResult{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return agents.TranscriptResult{}, err
	}
	start := max(fi.Size()-MaxFullScanBytes, 0)
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return agents.TranscriptResult{}, err
		}
	}
	br := bufio.NewReaderSize(f, 256*1024)
	if start > 0 {
		_, _ = discardPartialTranscriptLine(br)
	}
	var all []agents.TailItem
	for {
		line, tooLong, readErr := readBoundedTranscriptLine(br)
		if !tooLong {
			if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
				all = append(all, parser(trimmed)...)
			}
		}
		if readErr != nil {
			break
		}
	}
	sliced, total, offset, truncated := agents.SliceTranscriptItems(all, req)
	return agents.TranscriptResult{
		SessionID:      req.SessionID,
		Harness:        harness,
		TranscriptPath: resolved,
		TotalItems:     total,
		Offset:         offset,
		ReturnedItems:  len(sliced),
		Truncated:      truncated || start > 0,
		Items:          sliced,
	}, nil
}
