package plugins

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func resolveManifestSource(manifestOrDirPath string) (string, string, error) {
	clean := filepath.Clean(strings.TrimSpace(manifestOrDirPath))
	if clean == "" || clean == "." && manifestOrDirPath == "" {
		return "", "", errors.New("manifest path is required")
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	if info.IsDir() {
		manifestPath := filepath.Join(abs, manifestFileName)
		if _, err := os.Stat(manifestPath); err != nil {
			return "", "", fmt.Errorf("plugin manifest not found in %s: %w", abs, err)
		}
		return abs, manifestPath, nil
	}
	return filepath.Dir(abs), abs, nil
}

func resolveSkillSourceDir(sourceRoot, rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", errors.New("empty skill path in manifest")
	}
	if filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("skill path %q must be relative to plugin directory", rel)
	}
	target := filepath.Clean(filepath.Join(sourceRoot, trimmed))
	rootWithSep := filepath.Clean(sourceRoot) + string(filepath.Separator)
	if target != filepath.Clean(sourceRoot) && !strings.HasPrefix(target, rootWithSep) {
		return "", fmt.Errorf("skill path %q escapes plugin directory", rel)
	}
	info, err := os.Stat(filepath.Join(target, "SKILL.md"))
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("skill directory %q is missing SKILL.md", rel)
	}
	return target, nil
}

func copyTreeBounded(srcDir, dstDir string, maxFiles int, maxFileBytes, maxTotalBytes int64, skipHidden bool) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	count := 0
	var totalBytes int64
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in plugin bundle (%s)", path)
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return err
		}
		if skipHidden && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		dst := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		count++
		if count > maxFiles {
			return fmt.Errorf("plugin directory %s exceeds %d file limit", filepath.Base(srcDir), maxFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if maxFileBytes > 0 && info.Size() > maxFileBytes {
			return fmt.Errorf("file %s exceeds %d byte limit", rel, maxFileBytes)
		}
		totalBytes += info.Size()
		if maxTotalBytes > 0 && totalBytes > maxTotalBytes {
			return fmt.Errorf("plugin directory %s exceeds %d byte total limit", filepath.Base(srcDir), maxTotalBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		return os.WriteFile(dst, data, mode)
	})
}

func installedSkillDirs(pluginDir string) []string {
	skillsRoot := filepath.Join(pluginDir, skillsSubdir)
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		cand := filepath.Join(skillsRoot, ent.Name())
		if info, sErr := os.Stat(filepath.Join(cand, "SKILL.md")); sErr == nil && !info.IsDir() {
			dirs = append(dirs, cand)
		}
	}
	slices.Sort(dirs)
	return dirs
}

// LoadAll reads and returns all valid installed plugins from stateDir/plugins.
func LoadAll(stateDir string) ([]InstalledPlugin, error) {
	pluginsRoot := paths.PluginsDir(stateDir)
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []InstalledPlugin
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		pDir := filepath.Join(pluginsRoot, ent.Name())
		raw, err := os.ReadFile(filepath.Join(pDir, manifestFileName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read plugin %q manifest: %w", ent.Name(), err)
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse plugin %q manifest: %w", ent.Name(), err)
		}
		m = normalizeManifest(m)
		if err := ValidateManifest(m); err != nil {
			return nil, fmt.Errorf("invalid installed plugin %q: %w", ent.Name(), err)
		}
		out = append(out, InstalledPlugin{
			Manifest:  m,
			Dir:       pDir,
			SkillDirs: installedSkillDirs(pDir),
		})
	}
	slices.SortFunc(out, func(a, b InstalledPlugin) int {
		return cmp.Compare(a.Manifest.Name, b.Manifest.Name)
	})
	return out, nil
}

// LoadOne reads and returns a single installed plugin by name.
func LoadOne(stateDir, name string) (InstalledPlugin, error) {
	clean := strings.ToLower(strings.TrimSpace(name))
	if !paths.NamePattern.MatchString(clean) {
		return InstalledPlugin{}, fmt.Errorf("invalid plugin name %q", name)
	}
	all, err := LoadAll(stateDir)
	if err != nil {
		return InstalledPlugin{}, err
	}
	for _, p := range all {
		if p.Manifest.Name == clean {
			return p, nil
		}
	}
	return InstalledPlugin{}, fmt.Errorf("plugin %q is not installed", clean)
}

func readAndValidateManifest(manifestOrDirPath string) (string, Manifest, error) {
	srcRoot, manifestPath, err := resolveManifestSource(manifestOrDirPath)
	if err != nil {
		return "", Manifest{}, err
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", Manifest{}, fmt.Errorf("parse plugin manifest: %w", err)
	}
	m = normalizeManifest(m)
	if err := ValidateManifest(m); err != nil {
		return "", Manifest{}, err
	}
	return srcRoot, m, nil
}

func checkEdgeSubdomainAvailable(stateDir string, m Manifest) error {
	if m.Edge == nil || m.Edge.Subdomain == "" {
		return nil
	}
	existing, err := LoadAll(stateDir)
	if err != nil {
		return err
	}
	for _, ex := range existing {
		if ex.Manifest.Name != m.Name && ex.Manifest.Edge != nil && ex.Manifest.Edge.Subdomain == m.Edge.Subdomain {
			return fmt.Errorf("edge subdomain %q is already claimed by plugin %q", m.Edge.Subdomain, ex.Manifest.Name)
		}
	}
	return nil
}

func resolveSkillDirs(srcRoot string, relSkills []string) ([]string, error) {
	out := make([]string, 0, len(relSkills))
	for _, relSkill := range relSkills {
		sd, err := resolveSkillSourceDir(srcRoot, relSkill)
		if err != nil {
			return nil, err
		}
		out = append(out, sd)
	}
	return out, nil
}

func stagePluginDir(manifestOrDirPath, dstDir string) (Manifest, error) {
	srcRoot, m, err := readAndValidateManifest(manifestOrDirPath)
	if err != nil {
		return Manifest{}, err
	}
	return stagePluginFromManifest(srcRoot, m, dstDir)
}

func stagePluginFromManifest(srcRoot string, m Manifest, dstDir string) (Manifest, error) {
	resolvedSkills, err := resolveSkillDirs(srcRoot, m.Skills)
	if err != nil {
		return Manifest{}, err
	}

	installedRelSkills := make([]string, 0, len(resolvedSkills))
	for _, srcSkillDir := range resolvedSkills {
		slug := filepath.Base(srcSkillDir)
		if err := copyTreeBounded(srcSkillDir, filepath.Join(dstDir, skillsSubdir, slug), maxPluginSkillFiles, maxPluginSkillBytes, 0, true); err != nil {
			return Manifest{}, err
		}
		installedRelSkills = append(installedRelSkills, "./"+skillsSubdir+"/"+slug)
	}
	m.Skills = installedRelSkills

	srcRuntime := filepath.Join(srcRoot, runtimeSubdir)
	if info, sErr := os.Stat(srcRuntime); sErr == nil && info.IsDir() {
		if err := copyTreeBounded(srcRuntime, filepath.Join(dstDir, runtimeSubdir), maxPluginRuntimeFiles, 0, maxPluginRuntimeBytes, false); err != nil {
			return Manifest{}, err
		}
	}
	if err := copyAndValidateSchemas(srcRoot, dstDir, m.Storage, m.Config); err != nil {
		return Manifest{}, err
	}

	outBytes, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	outBytes = append(outBytes, '\n')
	if err := os.WriteFile(filepath.Join(dstDir, manifestFileName), outBytes, 0o600); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Install validates a manifest and installs the plugin, skills, and optional runtime directory under stateDir/plugins/<name>.
func Install(stateDir, manifestOrDirPath string) (InstalledPlugin, error) {
	srcRoot, m, err := readAndValidateManifest(manifestOrDirPath)
	if err != nil {
		return InstalledPlugin{}, err
	}
	if err := checkEdgeSubdomainAvailable(stateDir, m); err != nil {
		return InstalledPlugin{}, err
	}

	pluginsRoot := paths.PluginsDir(stateDir)
	if err := os.MkdirAll(pluginsRoot, 0o755); err != nil {
		return InstalledPlugin{}, err
	}
	tmpDir, err := os.MkdirTemp(pluginsRoot, ".install-"+m.Name+"-*")
	if err != nil {
		return InstalledPlugin{}, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	m, err = stagePluginFromManifest(srcRoot, m, tmpDir)
	if err != nil {
		return InstalledPlugin{}, err
	}

	destDir := filepath.Join(pluginsRoot, m.Name)
	if prevState, sErr := os.ReadFile(filepath.Join(destDir, releaseStateFileName)); sErr == nil {
		_ = os.WriteFile(filepath.Join(tmpDir, releaseStateFileName), prevState, 0o600)
	}
	if err := os.RemoveAll(destDir); err != nil {
		return InstalledPlugin{}, err
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		return InstalledPlugin{}, err
	}
	cleanupTmp = false

	return InstalledPlugin{
		Manifest:  m,
		Dir:       destDir,
		SkillDirs: installedSkillDirs(destDir),
	}, nil
}

// PackLocalBundle validates and stages a local plugin manifest or directory into a gzipped tar archive.
func PackLocalBundle(manifestOrDirPath string) ([]byte, Manifest, error) {
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-pack-*")
	if err != nil {
		return nil, Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	m, err := stagePluginDir(manifestOrDirPath, tmpDir)
	if err != nil {
		return nil, Manifest{}, err
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	walkErr := filepath.WalkDir(tmpDir, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in plugin bundle (%s)", path)
		}
		rel, rErr := filepath.Rel(tmpDir, path)
		if rErr != nil || rel == "." {
			return rErr
		}
		posixRel := filepath.ToSlash(rel)
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{
				Name:     posixRel + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			})
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		data, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		mode := int64(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     posixRel,
			Mode:     mode,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		if buf.Len() > maxReleaseTarBytes {
			return fmt.Errorf("plugin bundle exceeds %d byte limit", maxReleaseTarBytes)
		}
		return nil
	})
	if walkErr != nil {
		_ = tw.Close()
		_ = gz.Close()
		return nil, Manifest{}, walkErr
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return nil, Manifest{}, err
	}
	if err := gz.Close(); err != nil {
		return nil, Manifest{}, err
	}
	if buf.Len() > maxReleaseTarBytes {
		return nil, Manifest{}, fmt.Errorf("plugin bundle exceeds %d byte limit", maxReleaseTarBytes)
	}
	return buf.Bytes(), m, nil
}

// InstallFromBundle validates and installs a plugin from a gzipped tar archive stream.
func InstallFromBundle(stateDir string, r io.Reader) (InstalledPlugin, error) {
	if r == nil {
		return InstalledPlugin{}, errors.New("plugin bundle stream is required")
	}
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-bundle-*")
	if err != nil {
		return InstalledPlugin{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	tarPath := filepath.Join(tmpDir, "bundle.tar.gz")
	out, err := os.OpenFile(tarPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return InstalledPlugin{}, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, maxReleaseTarBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return InstalledPlugin{}, copyErr
	}
	if closeErr != nil {
		return InstalledPlugin{}, closeErr
	}
	if n > maxReleaseTarBytes {
		return InstalledPlugin{}, fmt.Errorf("plugin bundle exceeds %d byte limit", maxReleaseTarBytes)
	}

	extractDir := filepath.Join(tmpDir, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return InstalledPlugin{}, err
	}
	extractedRoot, err := extractTarGzSafe(tarPath, extractDir)
	if err != nil {
		return InstalledPlugin{}, err
	}
	return Install(stateDir, extractedRoot)
}

// UpdateManifestSecretsTarget persists custom --vault / --item overrides into an installed plugin manifest.
func UpdateManifestSecretsTarget(stateDir, name, vault, item string) error {
	if strings.TrimSpace(vault) == "" && strings.TrimSpace(item) == "" {
		return nil
	}
	inst, err := LoadOne(stateDir, name)
	if err != nil {
		return err
	}
	if inst.Manifest.Secrets == nil {
		return nil
	}
	if v := strings.TrimSpace(vault); v != "" {
		inst.Manifest.Secrets.Vault = v
	}
	if it := strings.TrimSpace(item); it != "" {
		inst.Manifest.Secrets.Item = it
	}
	return persistManifestSource(inst.Dir, inst.Manifest)
}

// AddManifestSecretsProfiles merges profile names into an installed plugin manifest's secrets.profiles list.
func AddManifestSecretsProfiles(stateDir, name string, profiles ...string) error {
	norm := normalizeStringList(profiles)
	if len(norm) == 0 {
		return nil
	}
	for _, p := range norm {
		if !profileNamePattern.MatchString(p) {
			return fmt.Errorf("invalid secrets profile %q", p)
		}
	}
	inst, err := LoadOne(stateDir, name)
	if err != nil {
		return err
	}
	if inst.Manifest.Secrets == nil {
		return fmt.Errorf("plugin %q does not declare a secrets schema", inst.Manifest.Name)
	}
	merged := append(slices.Clone(inst.Manifest.Secrets.Profiles), norm...)
	inst.Manifest.Secrets.Profiles = normalizeStringList(merged)
	return persistManifestSource(inst.Dir, inst.Manifest)
}

// Remove deletes an installed plugin directory from stateDir/plugins/<name>.
func Remove(stateDir, name string) error {
	clean := strings.ToLower(strings.TrimSpace(name))
	if !paths.NamePattern.MatchString(clean) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	destDir := filepath.Join(paths.PluginsDir(stateDir), clean)
	if _, err := os.Stat(destDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("plugin %q is not installed", clean)
		}
		return err
	}
	return os.RemoveAll(destDir)
}
