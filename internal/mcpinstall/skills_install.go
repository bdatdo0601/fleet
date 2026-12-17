package mcpinstall

import (
	"os"
	"path/filepath"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/skills"
)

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
