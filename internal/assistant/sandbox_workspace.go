package assistant

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SandboxManager manages per-channel workspaces, ephemeral untrusted workdirs, and native Seatbelt execution.
type SandboxManager struct {
	mu           sync.Mutex
	rootDir      string
	stateRoot    string
	fleetRPCSock string
	runner       SandboxRunner
}

// NewSandboxManager creates a SandboxManager rooted at rootDir using runner (or LocalSeatbeltRunner by default).
func NewSandboxManager(rootDir string, runner SandboxRunner) *SandboxManager {
	if runner == nil {
		runner = NewLocalSeatbeltRunner()
	}
	stateRoot := ""
	if rootDir != "" {
		stateRoot = filepath.Dir(rootDir)
	}
	return &SandboxManager{
		rootDir:   rootDir,
		stateRoot: stateRoot,
		runner:    runner,
	}
}

// SetPaths configures the assistant state root and owner fleet-rpc.sock path for Seatbelt Secret Shield rules.
func (m *SandboxManager) SetPaths(stateRoot, fleetRPCSock string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(stateRoot) != "" {
		m.stateRoot = stateRoot
	}
	if strings.TrimSpace(fleetRPCSock) != "" {
		m.fleetRPCSock = fleetRPCSock
	}
}

func (m *SandboxManager) getRunnerAndPaths() (SandboxRunner, string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runner, m.stateRoot, m.fleetRPCSock
}

// WorkDir ensures and returns the host /work directory for channelID.
func (m *SandboxManager) WorkDir(channelID string) (string, error) {
	safeCh := SanitizeFileName(cmp.Or(strings.TrimSpace(channelID), "general"))
	workDir := filepath.Join(m.rootDir, safeCh, "work")
	for _, sub := range []string{"in", "out"} {
		if err := os.MkdirAll(filepath.Join(workDir, sub), 0o755); err != nil {
			return "", err
		}
	}
	return workDir, nil
}

// CleanupStaleEphemeralWorkDirs sweeps leftover untrusted ephemeral directories after an unclean shutdown.
func (m *SandboxManager) CleanupStaleEphemeralWorkDirs() {
	m.CleanupStaleEphemeralWorkDirsExcept(nil)
}

// CleanupStaleEphemeralWorkDirsExcept sweeps leftover ephemeral directories except those pinned by unsettled run steps.
func (m *SandboxManager) CleanupStaleEphemeralWorkDirsExcept(pinned map[string]bool) {
	if m == nil || m.rootDir == "" {
		return
	}
	ephemBase := filepath.Join(m.rootDir, ".ephemeral")
	entries, err := os.ReadDir(ephemBase)
	if err != nil {
		return
	}
	for _, ent := range entries {
		full := filepath.Join(ephemBase, ent.Name())
		if pinned != nil && (pinned[full] || pinned[filepath.Clean(full)]) {
			continue
		}
		_ = os.RemoveAll(full)
	}
}

// openWorkRoot returns a symlink-jailed *os.Root for channelID's /work directory.
func (m *SandboxManager) openWorkRoot(channelID string) (*os.Root, error) {
	workDir, err := m.WorkDir(channelID)
	if err != nil {
		return nil, err
	}
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		workDir = realWork
	}
	return os.OpenRoot(workDir)
}

func cleanWorkRelPath(rawPath string) (string, error) {
	if strings.ContainsRune(rawPath, 0) {
		return "", newErr("invalid sandbox path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(rawPath)
	trimmed = strings.TrimPrefix(trimmed, "/work/")
	if trimmed == "/work" || trimmed == "" || trimmed == "." {
		trimmed = "."
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("sandbox path must stay inside /work", http.StatusBadRequest)
	}
	clean := filepath.Clean(trimmed)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", newErr("sandbox path traversal rejected", http.StatusBadRequest)
	}
	return clean, nil
}

func mkdirAllInRoot(root *os.Root, relDir string) error {
	clean := filepath.Clean(relDir)
	if clean == "" || clean == "." {
		return nil
	}
	parts := strings.Split(clean, string(filepath.Separator))
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = filepath.Join(cur, p)
		}
		if err := root.Mkdir(cur, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

func writeFileInRoot(root *os.Root, relPath string, data []byte, mode os.FileMode) error {
	if dir := filepath.Dir(relPath); dir != "." && dir != "" {
		if err := mkdirAllInRoot(root, dir); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, wErr := f.Write(data)
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	return cErr
}

// ResolveWorkPath resolves a relative or /work-prefixed path safely inside the channel workspace.
func (m *SandboxManager) ResolveWorkPath(channelID, rawPath string) (abs, cleanRel string, err error) {
	workDir, err := m.WorkDir(channelID)
	if err != nil {
		return "", "", err
	}
	clean, err := cleanWorkRelPath(rawPath)
	if err != nil {
		return "", "", err
	}
	full, err := resolveJailedPath(workDir, clean, "symlink escapes sandbox /work")
	if err != nil {
		return "", "", err
	}
	return full, filepath.ToSlash(clean), nil
}

// ListFiles lists files inside /work (or a relative subdirectory such as in or out).
func (m *SandboxManager) ListFiles(channelID, relDir string) ([]SandboxFileInfo, error) {
	absDir, cleanRel, err := m.ResolveWorkPath(channelID, cmp.Or(strings.TrimSpace(relDir), "."))
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []SandboxFileInfo{}, nil
		}
		return nil, err
	}
	out := make([]SandboxFileInfo, 0, len(entries))
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".fleet_run_") {
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil {
			continue
		}
		rel := ent.Name()
		if cleanRel != "." {
			rel = cleanRel + "/" + ent.Name()
		}
		item := SandboxFileInfo{
			Path:       rel,
			SizeBytes:  info.Size(),
			IsDir:      ent.IsDir(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
		}
		if !ent.IsDir() {
			item.MimeType = detectFileMIME(ent.Name(), "", readHeadSample(filepath.Join(absDir, ent.Name()), 256))
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// ListWorkSubdirFiles recursively lists regular files inside /work/<subdir> sorted newest-first.
func (m *SandboxManager) ListWorkSubdirFiles(channelID, subdir string) ([]SandboxFileInfo, error) {
	absSub, cleanSub, err := m.ResolveWorkPath(channelID, cmp.Or(strings.TrimSpace(subdir), "."))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(absSub); err != nil {
		if os.IsNotExist(err) {
			return []SandboxFileInfo{}, nil
		}
		return nil, err
	}
	type timedFile struct {
		info    SandboxFileInfo
		modUnix int64
	}
	var items []timedFile
	walkErr := filepath.WalkDir(absSub, func(path string, d os.DirEntry, wErr error) error {
		if wErr != nil && !os.IsNotExist(wErr) {
			return wErr
		}
		if wErr == nil && d != nil {
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() && !strings.HasPrefix(d.Name(), ".fleet_run_") {
				if fi, iErr := d.Info(); iErr == nil && fi.Mode().IsRegular() {
					if rel, rErr := filepath.Rel(absSub, path); rErr == nil {
						relSlash := filepath.ToSlash(rel)
						if cleanSub != "." {
							relSlash = cleanSub + "/" + relSlash
						}
						items = append(items, timedFile{
							info: SandboxFileInfo{
								Path:       relSlash,
								SizeBytes:  fi.Size(),
								MimeType:   detectFileMIME(d.Name(), "", readHeadSample(path, 256)),
								ModifiedAt: fi.ModTime().UTC().Format(time.RFC3339),
							},
							modUnix: fi.ModTime().UnixNano(),
						})
					}
				}
			}
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].modUnix != items[j].modUnix {
			return items[i].modUnix > items[j].modUnix
		}
		return items[i].info.Path < items[j].info.Path
	})
	out := make([]SandboxFileInfo, len(items))
	for i := range items {
		out[i] = items[i].info
	}
	return out, nil
}

// ReadTextFile reads UTF-8 text from a file inside /work up to maxBytes.
func (m *SandboxManager) ReadTextFile(channelID, relPath string, maxBytes int) (string, int64, bool, error) {
	clean, err := cleanWorkRelPath(relPath)
	if err != nil {
		return "", 0, false, err
	}
	if maxBytes <= 0 || maxBytes > 256*1024 {
		maxBytes = 64 * 1024
	}
	root, err := m.openWorkRoot(channelID)
	if err != nil {
		return "", 0, false, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return "", 0, false, newErr(fmt.Sprintf("sandbox file %q not found", relPath), http.StatusNotFound)
		}
		return "", 0, false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", 0, false, err
	}
	if info.IsDir() {
		return "", 0, false, newErr(fmt.Sprintf("%q is a directory", relPath), http.StatusBadRequest)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return "", 0, false, err
	}
	truncated := len(data) > maxBytes
	if truncated {
		data = data[:maxBytes]
	}
	return string(data), info.Size(), truncated, nil
}

// WriteTextFile writes UTF-8 content inside /work.
func (m *SandboxManager) WriteTextFile(channelID, relPath, content string) (string, error) {
	clean, err := cleanWorkRelPath(relPath)
	if err != nil {
		return "", err
	}
	cleanRel := filepath.ToSlash(clean)
	if cleanRel == "." {
		return "", newErr("file path is required", http.StatusBadRequest)
	}
	root, err := m.openWorkRoot(channelID)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if err := writeFileInRoot(root, clean, []byte(content), 0o644); err != nil {
		return "", err
	}
	return cleanRel, nil
}

func snapshotDirMtimes(dir string) map[string]int64 {
	out := make(map[string]int64)
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil {
			if rel, rErr := filepath.Rel(dir, path); rErr == nil {
				out[filepath.ToSlash(rel)] = info.ModTime().UnixNano()
			}
		}
		return nil
	})
	return out
}
