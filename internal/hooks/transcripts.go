package hooks

import (
	"bufio"
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	// Register pure-Go SQLite driver for reading Antigravity conversation_summaries.db.
	_ "modernc.org/sqlite"

	"github.com/bdatdo0601/fleet/internal/transcript"
)

const (
	MaxTranscriptBytes         = transcript.MaxTailScanBytes
	maxTailItemRunes           = transcript.MaxTailItemRunes
	maxLastAssistantRunes      = transcript.MaxLastAssistantRunes
	maxTitleScanBytes          = 8 << 20
	maxTitleCacheEntries       = 256
	maxAntigravityAncestorWalk = 8
)

type claudeTitleCacheEntry struct {
	size     int64
	modNano  int64
	title    string
	explicit bool
}

type codexIndexCacheEntry struct {
	size    int64
	modNano int64
	titles  map[string]string
}

var (
	claudeTitleCacheMu sync.Mutex
	claudeTitleCache   = map[string]claudeTitleCacheEntry{}

	codexIndexCacheMu sync.Mutex
	codexIndexCache   = map[string]codexIndexCacheEntry{}
)

func isRegularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func openBoundedTailReader(f *os.File, size int64) (*bufio.Reader, error) {
	if size > maxTitleScanBytes {
		if _, err := f.Seek(size-maxTitleScanBytes, io.SeekStart); err != nil {
			return nil, err
		}
		br := bufio.NewReader(f)
		_, _ = br.ReadBytes('\n') // discard partial first line
		return br, nil
	}
	return bufio.NewReader(f), nil
}

func readClaudeTitle(transcriptPath string) (string, bool) {
	if transcriptPath == "" || !isRegularFile(transcriptPath) {
		return "", false
	}
	f, err := os.Open(transcriptPath)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", false
	}
	size, modNano := fi.Size(), fi.ModTime().UnixNano()
	claudeTitleCacheMu.Lock()
	if cached, ok := claudeTitleCache[transcriptPath]; ok && cached.size == size && cached.modNano == modNano {
		claudeTitleCacheMu.Unlock()
		return cached.title, cached.explicit
	}
	claudeTitleCacheMu.Unlock()

	br, err := openBoundedTailReader(f, size)
	if err != nil {
		return "", false
	}
	var customTitle, agentName, aiTitle string
	for {
		rawLine, err := br.ReadBytes('\n')
		if len(rawLine) > 0 && (bytes.Contains(rawLine, []byte(`"custom-title"`)) || bytes.Contains(rawLine, []byte(`"agent-name"`)) || bytes.Contains(rawLine, []byte(`"ai-title"`))) {
			var obj struct {
				Type        string `json:"type"`
				CustomTitle string `json:"customTitle"`
				AgentName   string `json:"agentName"`
				AITitle     string `json:"aiTitle"`
			}
			if json.Unmarshal(bytes.TrimSpace(rawLine), &obj) == nil {
				switch obj.Type {
				case "custom-title":
					customTitle = cmp.Or(strings.TrimSpace(obj.CustomTitle), customTitle)
				case "agent-name":
					agentName = cmp.Or(strings.TrimSpace(obj.AgentName), agentName)
				case "ai-title":
					aiTitle = cmp.Or(strings.TrimSpace(obj.AITitle), aiTitle)
				}
			}
		}
		if err != nil {
			break
		}
	}
	title, explicit := aiTitle, false
	if exp := cmp.Or(customTitle, agentName); exp != "" {
		title, explicit = exp, true
	}
	claudeTitleCacheMu.Lock()
	if len(claudeTitleCache) >= maxTitleCacheEntries {
		clear(claudeTitleCache)
	}
	claudeTitleCache[transcriptPath] = claudeTitleCacheEntry{
		size: size, modNano: modNano, title: title, explicit: explicit,
	}
	claudeTitleCacheMu.Unlock()
	return title, explicit
}

func readCodexTitle(fullRawID, codexHome string) (string, bool) {
	if fullRawID == "" || strings.HasPrefix(fullRawID, "pid-") {
		return "", false
	}
	if codexHome == "" {
		h, _ := os.UserHomeDir()
		codexHome = filepath.Join(h, ".codex")
	}
	indexPath := filepath.Join(codexHome, "session_index.jsonl")
	f, err := os.Open(indexPath)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", false
	}
	size, modNano := fi.Size(), fi.ModTime().UnixNano()
	codexIndexCacheMu.Lock()
	if cached, ok := codexIndexCache[indexPath]; ok && cached.size == size && cached.modNano == modNano {
		title := cached.titles[fullRawID]
		codexIndexCacheMu.Unlock()
		return title, false
	}
	codexIndexCacheMu.Unlock()

	br, err := openBoundedTailReader(f, size)
	if err != nil {
		return "", false
	}
	titles := make(map[string]string)
	for {
		rawLine, err := br.ReadBytes('\n')
		if len(rawLine) > 0 {
			var obj struct {
				ID         string `json:"id"`
				ThreadName string `json:"thread_name"`
			}
			if json.Unmarshal(bytes.TrimSpace(rawLine), &obj) == nil && obj.ID != "" {
				if tn := strings.TrimSpace(obj.ThreadName); tn != "" {
					titles[obj.ID] = tn
				}
			}
		}
		if err != nil {
			break
		}
	}
	codexIndexCacheMu.Lock()
	if len(codexIndexCache) >= maxTitleCacheEntries {
		clear(codexIndexCache)
	}
	codexIndexCache[indexPath] = codexIndexCacheEntry{
		size: size, modNano: modNano, titles: titles,
	}
	codexIndexCacheMu.Unlock()
	return titles[fullRawID], false
}

func isRestrictedWalkRoot(dir string) bool {
	switch filepath.Clean(dir) {
	case "/", ".", "/tmp", "/private/tmp", "/var", "/private/var", "/var/tmp", "/private/var/tmp", "/Users", "/home":
		return true
	default:
		return false
	}
}

func isRepoRoot(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func collectAntigravityDBFromAncestors(transcriptPath, geminiHome string, addCand func(string)) {
	if transcriptPath == "" {
		return
	}
	homeDir, _ := os.UserHomeDir()
	cleanHome := ""
	if homeDir != "" {
		cleanHome = filepath.Clean(homeDir)
	}
	cleanGemini := ""
	if geminiHome != "" {
		cleanGemini = filepath.Clean(geminiHome)
	}
	cur := filepath.Clean(filepath.Dir(transcriptPath))
	for range maxAntigravityAncestorWalk {
		if isRestrictedWalkRoot(cur) {
			break
		}
		addCand(filepath.Join(cur, "conversation_summaries.db"))
		if (cleanHome != "" && cur == cleanHome) || (cleanGemini != "" && cur == cleanGemini) || isRepoRoot(cur) {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
}

func readAntigravityTitle(fullRawID, transcriptPath, geminiHome string) (string, bool) {
	if fullRawID == "" || strings.HasPrefix(fullRawID, "pid-") {
		return "", false
	}
	var candidates []string
	seen := map[string]bool{}
	addCand := func(p string) {
		if isRegularFile(p) && !seen[p] {
			seen[p] = true
			candidates = append(candidates, p)
		}
	}
	collectAntigravityDBFromAncestors(transcriptPath, geminiHome, addCand)
	if geminiHome == "" {
		h, _ := os.UserHomeDir()
		geminiHome = filepath.Join(h, ".gemini")
	}
	for _, sub := range []string{"antigravity", "antigravity-cli", "antigravity-ide"} {
		addCand(filepath.Join(geminiHome, sub, "conversation_summaries.db"))
	}
	for _, dbPath := range candidates {
		dsn := (&url.URL{
			Scheme:   "file",
			Path:     filepath.ToSlash(dbPath),
			RawQuery: "mode=ro&_pragma=busy_timeout(500)",
		}).String()
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			continue
		}
		var title string
		err = db.QueryRow("SELECT title FROM conversation_summaries WHERE conversation_id = ?", fullRawID).Scan(&title)
		_ = db.Close()
		if err == nil && strings.TrimSpace(title) != "" {
			return strings.TrimSpace(title), false
		}
	}
	return "", false
}

// ReadSessionTitle discovers (title, isExplicitName) from local harness state.
func ReadSessionTitle(harness, fullRawID, transcriptPath, codexHome, geminiHome string) (string, bool) {
	switch harness {
	case "claude":
		return readClaudeTitle(transcriptPath)
	case "codex":
		return readCodexTitle(fullRawID, codexHome)
	case "antigravity":
		return readAntigravityTitle(fullRawID, transcriptPath, geminiHome)
	default:
		return "", false
	}
}
