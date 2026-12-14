package node

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/skills"
)

const (
	nodeSkillsManifestFile = ".fleet-node-skills.json"
	legacyDynamicManifest  = ".fleet-synced-skills.json"
	gatewayCacheFile       = "node-gateway-cache.json"
)

var nodeSkillSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type persistedGatewayCache struct {
	Device            string                    `json:"device"`
	Profile           string                    `json:"profile"`
	EffectiveTags     []string                  `json:"effective_tags,omitempty"`
	SkillManifestHash string                    `json:"skill_manifest_hash,omitempty"`
	Skills            []agents.SkillBundle      `json:"skills,omitempty"`
	CatalogHash       string                    `json:"catalog_hash,omitempty"`
	Tools             []agents.ToolCatalogEntry `json:"tools,omitempty"`
	LastSyncEpoch     uint64                    `json:"last_sync_epoch,omitempty"`
}

func (d *Daemon) effectiveHomeDir() string {
	if h := strings.TrimSpace(d.opts.HomeDir); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func (d *Daemon) effectiveSkillsDir() string {
	if s := strings.TrimSpace(d.opts.SkillsDir); s != "" {
		return s
	}
	return paths.CanonicalSkillsDir(d.effectiveHomeDir())
}

func (d *Daemon) gatewayCachePath() string {
	dir := strings.TrimSpace(d.opts.StateDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, gatewayCacheFile)
}

func (d *Daemon) detectInstalledHarnesses() []string {
	home := d.effectiveHomeDir()
	var found []string
	hasBin := func(name string) bool {
		if _, err := exec.LookPath(name); err == nil {
			return true
		}
		for _, dir := range []string{filepath.Join(home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin"} {
			if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
				return true
			}
		}
		return false
	}
	pathExists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}
	if pathExists(filepath.Join(home, ".claude")) || pathExists(filepath.Join(home, ".claude.json")) || hasBin("claude") {
		found = append(found, "claude")
	}
	if pathExists(filepath.Join(home, ".codex")) || hasBin("codex") {
		found = append(found, "codex")
	}
	if pathExists(filepath.Join(home, ".gemini")) || hasBin("agy") {
		found = append(found, "antigravity")
	}
	return found
}

func isValidNodeSkillSlug(slug string) bool {
	if slug == "" || slug == "." || slug == ".." || strings.Contains(slug, "..") {
		return false
	}
	return nodeSkillSlugRE.MatchString(slug)
}

func isSafeRelativeSkillFile(rel string) bool {
	if rel == "" || rel == "SKILL.md" || filepath.IsAbs(rel) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return false
	}
	for seg := range strings.SplitSeq(clean, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

func parseCoreSkillDescription(content string) string {
	trimmed := strings.TrimSpace(content)
	if !strings.HasPrefix(trimmed, "---") {
		return ""
	}
	rest := strings.TrimPrefix(trimmed, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	fm, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return ""
	}
	var lines []string
	collecting := false
	for ln := range strings.SplitSeq(fm, "\n") {
		t := strings.TrimSpace(ln)
		if collecting {
			if strings.HasPrefix(ln, " ") || strings.HasPrefix(ln, "\t") {
				lines = append(lines, t)
				continue
			}
			collecting = false
		}
		if k, v, ok := strings.Cut(t, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "description") {
			val := strings.Trim(strings.TrimSpace(v), `"'`)
			if val == ">-" || val == ">" || val == "|" {
				collecting = true
				continue
			}
			return val
		}
	}
	return strings.Join(lines, " ")
}

func coreSkillBundles() []agents.SkillBundle {
	all := skills.All()
	out := make([]agents.SkillBundle, 0, len(all))
	for _, sk := range all {
		sum := sha256.Sum256(sk.Content)
		content := string(sk.Content)
		out = append(out, agents.SkillBundle{
			Name:        sk.Name,
			Description: parseCoreSkillDescription(content),
			Delivery:    "disk",
			Content:     content,
			SHA256:      hex.EncodeToString(sum[:]),
			Core:        true,
		})
	}
	return out
}

func mergeNodeSkills(remote []agents.SkillBundle) map[string]agents.SkillBundle {
	out := make(map[string]agents.SkillBundle)
	for _, c := range coreSkillBundles() {
		out[c.Name] = c
	}
	for _, r := range remote {
		slug := strings.TrimSpace(r.Name)
		if !isValidNodeSkillSlug(slug) {
			continue
		}
		r.Name = slug
		if r.Delivery != "disk" && r.Delivery != "mcp" {
			r.Delivery = "mcp"
		}
		out[slug] = r
	}
	return out
}

func writeFileIfChanged(path string, content []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if cur, err := os.ReadFile(path); err == nil && slices.Equal(cur, content) {
		if fi, sErr := os.Stat(path); sErr == nil && fi.Mode().Perm() != perm {
			return os.Chmod(path, perm)
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func syncCanonicalBundleFiles(bundleDir string, sk agents.SkillBundle) {
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		return
	}
	keepFiles := map[string]bool{"SKILL.md": true}
	_ = writeFileIfChanged(filepath.Join(bundleDir, "SKILL.md"), []byte(sk.Content), 0o644)
	for _, f := range sk.Files {
		if !isSafeRelativeSkillFile(f.Path) {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(f.Path))
		keepFiles[rel] = true
		perm := os.FileMode(0o644)
		if f.Executable || strings.HasPrefix(rel, "scripts/") {
			perm = 0o755
		}
		_ = writeFileIfChanged(filepath.Join(bundleDir, filepath.FromSlash(rel)), []byte(f.Content), perm)
	}
	_ = filepath.WalkDir(bundleDir, func(p string, ent os.DirEntry, wErr error) error {
		if wErr == nil && !ent.IsDir() {
			if rel, err := filepath.Rel(bundleDir, p); err == nil && !keepFiles[filepath.ToSlash(rel)] {
				_ = os.Remove(p)
			}
		}
		return nil
	})
}

func isPathWithin(base, target string) bool {
	absBase, err := filepath.Abs(base)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func ensureHarnessSkillSymlink(harnessDir, slug, targetBundleDir string) {
	linkPath := filepath.Join(harnessDir, slug)
	if err := os.MkdirAll(harnessDir, 0o755); err != nil {
		return
	}
	if fi, err := os.Lstat(linkPath); err == nil {
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			if dest, rErr := os.Readlink(linkPath); rErr == nil && dest == targetBundleDir {
				return
			}
			_ = os.Remove(linkPath)
		case fi.IsDir():
			// Replace Fleet-managed legacy non-symlink directory when syncing core/Fleet skills.
			_ = os.RemoveAll(linkPath)
		default:
			return
		}
	}
	_ = os.Symlink(targetBundleDir, linkPath)
}

func removeManagedHarnessSkillSymlink(harnessDir, canonicalRoot, slug string) {
	linkPath := filepath.Join(harnessDir, slug)
	fi, err := os.Lstat(linkPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return
	}
	dest, err := os.Readlink(linkPath)
	if err != nil {
		return
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(harnessDir, dest)
	}
	if isPathWithin(canonicalRoot, dest) {
		_ = os.Remove(linkPath)
	}
}

func (d *Daemon) materializeSkills(merged map[string]agents.SkillBundle) {
	if !d.opts.EnableSkillSync && strings.TrimSpace(d.opts.SkillsDir) == "" && strings.TrimSpace(d.opts.HomeDir) == "" {
		return
	}
	canonicalRoot := d.effectiveSkillsDir()
	if err := os.MkdirAll(canonicalRoot, 0o755); err != nil {
		return
	}
	manifestPath := filepath.Join(canonicalRoot, nodeSkillsManifestFile)
	var prevSlugs []string
	if raw, err := os.ReadFile(manifestPath); err == nil {
		_ = json.Unmarshal(raw, &prevSlugs)
	}

	harnesses := d.detectInstalledHarnesses()
	var harnessDirs []string
	if !d.opts.DisableSkillSymlinks {
		for _, h := range harnesses {
			if dir := paths.HarnessSkillDir(d.effectiveHomeDir(), h); dir != "" {
				harnessDirs = append(harnessDirs, dir)
			}
		}
	}

	cleanLegacyDynamicSkillManifests(harnessDirs, merged)

	for _, oldSlug := range prevSlugs {
		if _, keep := merged[oldSlug]; keep || !isValidNodeSkillSlug(oldSlug) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(canonicalRoot, oldSlug))
		for _, hDir := range harnessDirs {
			removeManagedHarnessSkillSymlink(hDir, canonicalRoot, oldSlug)
		}
	}

	wantSlugs := make([]string, 0, len(merged))
	for slug, sk := range merged {
		if !isValidNodeSkillSlug(slug) {
			continue
		}
		wantSlugs = append(wantSlugs, slug)
		bundleDir := filepath.Join(canonicalRoot, slug)
		syncCanonicalBundleFiles(bundleDir, sk)
		for _, hDir := range harnessDirs {
			if sk.Delivery == "disk" {
				ensureHarnessSkillSymlink(hDir, slug, bundleDir)
			} else {
				removeManagedHarnessSkillSymlink(hDir, canonicalRoot, slug)
			}
		}
	}
	slices.Sort(wantSlugs)
	if b, err := json.Marshal(wantSlugs); err == nil {
		_ = writeFileIfChanged(manifestPath, append(b, '\n'), 0o644)
	}
}

func (d *Daemon) loadGatewayCache() {
	d.gatewayMu.Lock()
	defer d.gatewayMu.Unlock()
	d.skills = mergeNodeSkills(nil)

	p := d.gatewayCachePath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var cached persistedGatewayCache
	if json.Unmarshal(raw, &cached) != nil {
		return
	}
	d.deviceProfile = cached.Profile
	d.effectiveTags = slices.Clone(cached.EffectiveTags)
	d.skillManifestHash = cached.SkillManifestHash
	d.catalogHash = cached.CatalogHash
	d.remoteSkills = slices.Clone(cached.Skills)
	d.skills = mergeNodeSkills(cached.Skills)
	d.tools = slices.Clone(cached.Tools)
	d.lastSyncEpoch = cached.LastSyncEpoch
}

func (d *Daemon) saveGatewayCacheLocked() {
	p := d.gatewayCachePath()
	if p == "" {
		return
	}
	payload := persistedGatewayCache{
		Device:            d.device,
		Profile:           d.deviceProfile,
		EffectiveTags:     slices.Clone(d.effectiveTags),
		SkillManifestHash: d.skillManifestHash,
		Skills:            slices.Clone(d.remoteSkills),
		CatalogHash:       d.catalogHash,
		Tools:             slices.Clone(d.tools),
		LastSyncEpoch:     d.lastSyncEpoch,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileIfChanged(p, append(b, '\n'), 0o600)
}

func (d *Daemon) currentHelloHashes() (skillHash, catalogHash string) {
	d.gatewayMu.RLock()
	defer d.gatewayMu.RUnlock()
	return d.skillManifestHash, d.catalogHash
}

func (d *Daemon) applyWelcome(w *agents.NodeWelcome) {
	if w == nil {
		return
	}
	d.gatewayMu.Lock()
	d.deviceProfile = cmp.Or(w.Profile, d.deviceProfile)
	d.effectiveTags = slices.Clone(w.EffectiveTags)
	var toMaterialize map[string]agents.SkillBundle
	if w.SkillsChanged {
		d.skillManifestHash = w.SkillManifestHash
		d.remoteSkills = slices.Clone(w.Skills)
		d.skills = mergeNodeSkills(w.Skills)
		toMaterialize = make(map[string]agents.SkillBundle, len(d.skills))
		maps.Copy(toMaterialize, d.skills)
	}
	if w.CatalogChanged {
		d.catalogHash = w.CatalogHash
		d.tools = slices.Clone(w.Tools)
	}
	d.peers = slices.Clone(w.Peers)
	prevSyncEpoch := d.lastSyncEpoch
	if w.SyncEpoch > d.lastSyncEpoch {
		d.lastSyncEpoch = w.SyncEpoch
	}
	d.saveGatewayCacheLocked()
	d.gatewayMu.Unlock()

	if toMaterialize != nil {
		d.materializeSkills(toMaterialize)
	}
	d.maybeTriggerWelcomeSync(prevSyncEpoch, w)
}

func (d *Daemon) applySkillsDelta(delta *agents.NodeSkillsDelta) {
	if delta == nil {
		return
	}
	d.gatewayMu.Lock()
	d.effectiveTags = slices.Clone(delta.EffectiveTags)
	d.skillManifestHash = delta.SkillManifestHash
	d.remoteSkills = slices.Clone(delta.Skills)
	d.skills = mergeNodeSkills(delta.Skills)
	toMaterialize := make(map[string]agents.SkillBundle, len(d.skills))
	maps.Copy(toMaterialize, d.skills)
	d.saveGatewayCacheLocked()
	d.gatewayMu.Unlock()

	d.materializeSkills(toMaterialize)
}

func (d *Daemon) applyCatalogDelta(delta *agents.NodeCatalogDelta) {
	if delta == nil {
		return
	}
	d.gatewayMu.Lock()
	d.effectiveTags = slices.Clone(delta.EffectiveTags)
	d.catalogHash = delta.CatalogHash
	d.tools = slices.Clone(delta.Tools)
	d.saveGatewayCacheLocked()
	d.gatewayMu.Unlock()
}

func (d *Daemon) applyPeersDelta(delta *agents.NodePeersDelta) {
	if delta == nil {
		return
	}
	d.gatewayMu.Lock()
	d.peers = slices.Clone(delta.Peers)
	d.gatewayMu.Unlock()
}

func cleanLegacyDynamicSkillManifests(harnessDirs []string, merged map[string]agents.SkillBundle) {
	for _, hDir := range harnessDirs {
		legPath := filepath.Join(hDir, legacyDynamicManifest)
		if raw, err := os.ReadFile(legPath); err == nil {
			var legacySlugs []string
			if json.Unmarshal(raw, &legacySlugs) == nil {
				for _, old := range legacySlugs {
					if _, keep := merged[old]; !keep && isValidNodeSkillSlug(old) {
						_ = os.RemoveAll(filepath.Join(hDir, old))
					}
				}
			}
			_ = os.Remove(legPath)
		}
	}
}

func (d *Daemon) enqueuePeerInbox(item *agents.PeerInboxItem) {
	if item == nil || strings.TrimSpace(item.TargetSession) == "" {
		return
	}
	d.gatewayMu.Lock()
	defer d.gatewayMu.Unlock()
	if d.peerInbox == nil {
		d.peerInbox = make(map[string][]agents.PeerInboxItem)
	}
	key := strings.TrimSpace(item.TargetSession)
	d.peerInbox[key] = append(d.peerInbox[key], *item)
	if len(d.peerInbox[key]) > 32 {
		d.peerInbox[key] = d.peerInbox[key][len(d.peerInbox[key])-32:]
	}
}
