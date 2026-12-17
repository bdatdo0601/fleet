package assistant

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Reset optionally clears /work/out for channelID.
func (m *SandboxManager) Reset(_ context.Context, channelID string, clearOutput bool) error {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	if clearOutput {
		workDir, err := m.WorkDir(channelID)
		if err != nil {
			return err
		}
		outDir := filepath.Join(workDir, "out")
		_ = os.RemoveAll(outDir)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Close is a no-op retained for lifecycle parity during engine shutdown.
func (m *SandboxManager) Close(_ context.Context) {}

type pruneChannelTarget struct {
	metaKey string
	dirName string
}

func listPruneChannelTargets(rootDir, onlyChannel string) []pruneChannelTarget {
	if cleanOnly := strings.TrimSpace(onlyChannel); cleanOnly != "" {
		return []pruneChannelTarget{{metaKey: cleanOnly, dirName: SanitizeFileName(cleanOnly)}}
	}
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	out := make([]pruneChannelTarget, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		out = append(out, pruneChannelTarget{metaKey: ent.Name(), dirName: ent.Name()})
	}
	return out
}

func pruneOldFilesInSubdir(workDir, sub string, cutoff time.Time, stats *SandboxCleanupStats) []string {
	subDir := filepath.Join(workDir, sub)
	subFI, sErr := os.Stat(subDir)
	if sErr != nil || !subFI.IsDir() {
		return nil
	}
	var subdirs []string
	var removed []string
	_ = filepath.WalkDir(subDir, func(path string, d os.DirEntry, wErr error) error {
		if wErr == nil && d != nil {
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if path != subDir {
					subdirs = append(subdirs, path)
				}
				return nil
			}
			if !strings.HasPrefix(d.Name(), ".fleet_run_") {
				if info, iErr := d.Info(); iErr == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
					if os.Remove(path) == nil {
						stats.RemovedFiles++
						stats.RemovedBytes += info.Size()
						if rel, rErr := filepath.Rel(workDir, path); rErr == nil {
							removed = append(removed, filepath.ToSlash(rel))
						}
					}
				}
			}
		}
		return nil
	})
	sort.Slice(subdirs, func(i, j int) bool { return len(subdirs[i]) > len(subdirs[j]) })
	for _, d := range subdirs {
		if os.Remove(d) == nil {
			stats.RemovedDirs++
		}
	}
	return removed
}

// PruneOldFiles removes regular files older than maxAge inside /work/in and /work/out across all or one channel.
func (m *SandboxManager) PruneOldFiles(now time.Time, maxAge time.Duration, onlyChannel string) (SandboxCleanupStats, map[string][]string) {
	var stats SandboxCleanupStats
	if maxAge <= 0 {
		return stats, nil
	}
	cutoff := now.Add(-maxAge)
	channels := listPruneChannelTargets(m.rootDir, onlyChannel)
	removedByChannel := make(map[string][]string)
	for _, ch := range channels {
		workDir := filepath.Join(m.rootDir, ch.dirName, "work")
		fi, err := os.Stat(workDir)
		if err != nil || !fi.IsDir() {
			continue
		}
		stats.ChannelsScanned++
		for _, sub := range []string{"in", "out"} {
			if rels := pruneOldFilesInSubdir(workDir, sub, cutoff, &stats); len(rels) > 0 {
				removedByChannel[ch.metaKey] = append(removedByChannel[ch.metaKey], rels...)
			}
		}
	}
	return stats, removedByChannel
}

// ClearWorkSubdirs empties /work/in and/or /work/out for channelID while preserving both directories.
func (m *SandboxManager) ClearWorkSubdirs(channelID string, clearIn, clearOut bool) (SandboxCleanupStats, error) {
	var stats SandboxCleanupStats
	if !clearIn && !clearOut {
		return stats, nil
	}
	safeCh := SanitizeFileName(cmp.Or(strings.TrimSpace(channelID), "general"))
	workDir := filepath.Join(m.rootDir, safeCh, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return stats, err
	}
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		workDir = realWork
	}
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return stats, err
	}
	defer func() { _ = root.Close() }()

	targets := make([]string, 0, 2)
	if clearIn {
		targets = append(targets, "in")
	}
	if clearOut {
		targets = append(targets, "out")
	}
	for _, sub := range targets {
		if err := clearWorkSubdirInRoot(root, sub, &stats); err != nil {
			return stats, err
		}
	}
	stats.ChannelsScanned = 1
	return stats, nil
}

func clearWorkSubdirInRoot(root *os.Root, sub string, stats *SandboxCleanupStats) error {
	fi, err := root.Lstat(sub)
	if err != nil {
		if os.IsNotExist(err) {
			return root.Mkdir(sub, 0o755)
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		if rmErr := root.Remove(sub); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		return root.Mkdir(sub, 0o755)
	}
	if err := removeDirContents(root, sub, stats); err != nil {
		return err
	}
	if err := root.Mkdir(sub, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func removeDirContents(root *os.Root, relDir string, stats *SandboxCleanupStats) error {
	fi, err := root.Lstat(relDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if rmErr := root.Remove(relDir); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		return nil
	}
	f, err := root.Open(relDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	entries, readErr := f.ReadDir(-1)
	_ = f.Close()
	if readErr != nil {
		return readErr
	}
	for _, ent := range entries {
		childRel := filepath.Join(relDir, ent.Name())
		if ent.Type()&os.ModeSymlink != 0 {
			if rmErr := root.Remove(childRel); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			continue
		}
		if ent.IsDir() {
			if err := removeDirContents(root, childRel, stats); err != nil {
				return err
			}
			if rmErr := root.Remove(childRel); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			stats.RemovedDirs++
			continue
		}
		var sz int64
		if info, iErr := ent.Info(); iErr == nil && info.Mode().IsRegular() {
			sz = info.Size()
		}
		if rmErr := root.Remove(childRel); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		stats.RemovedFiles++
		stats.RemovedBytes += sz
	}
	return nil
}

func pruneEmptyParentDirs(stopDir, startDir string) int {
	stopClean := filepath.Clean(stopDir)
	cur := filepath.Clean(startDir)
	removed := 0
	for cur != stopClean && strings.HasPrefix(cur, stopClean+string(filepath.Separator)) {
		if os.Remove(cur) != nil {
			break
		}
		removed++
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return removed
}
