package vault

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const (
	// ExposureAssistantOnly restricts a skill to the lighthouse assistant.
	ExposureAssistantOnly = "assistant_only"
	// ExposurePersonalDevices limits delivery to personal Fleet nodes.
	ExposurePersonalDevices = "personal_devices"
	// ExposureAllDevices allows delivery to all Fleet nodes.
	ExposureAllDevices = "all_devices"
	// ExposureTagged limits delivery to nodes matching fleet_tags.
	ExposureTagged = "tagged"

	// MaxSkillBundleFiles caps the total number of files in a skill bundle (including SKILL.md).
	MaxSkillBundleFiles = 32
	// MaxSkillFileBytes caps the size of any single file in a skill bundle.
	MaxSkillFileBytes = 256 * 1024
	// MaxSkillBundleBytes caps the combined byte size of a skill bundle.
	MaxSkillBundleBytes = 1024 * 1024

	skillProvenanceFile = ".fleet-skill.json"
)

// SkillSlugRE matches valid skill directory names.
var SkillSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// SkillProvenance records upstream source metadata for an installed skill bundle.
type SkillProvenance struct {
	Source      string `json:"source"`
	SkillID     string `json:"skill_id,omitempty"`
	Repo        string `json:"repo,omitempty"`
	Subpath     string `json:"subpath,omitempty"`
	Ref         string `json:"ref,omitempty"`
	CommitSHA   string `json:"commit_sha,omitempty"`
	URL         string `json:"url,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
}

// PluginSkillBundle holds a read-only skill bundle loaded from an installed plugin.
type PluginSkillBundle struct {
	Slug            string            `json:"slug"`
	PluginName      string            `json:"plugin_name"`
	Exposure        string            `json:"exposure,omitempty"`
	RequirePersonal *bool             `json:"require_personal,omitempty"`
	Content         string            `json:"content"`
	Files           map[string]string `json:"files,omitempty"`
}

// Skill describes one SKILL.md bundle inside <vault>/_skills/<name>/SKILL.md.
type Skill struct {
	Name            string           `json:"name"`
	Description     string           `json:"description"`
	PluginName      string           `json:"plugin_name,omitempty"`
	Exposure        string           `json:"exposure,omitempty"`
	RequirePersonal *bool            `json:"require_personal,omitempty"`
	Model           string           `json:"model,omitempty"`
	Approval        string           `json:"approval,omitempty"`
	SyncToFleet     bool             `json:"sync_to_fleet,omitempty"`
	FleetTags       []string         `json:"fleet_tags,omitempty"`
	FleetDelivery   string           `json:"fleet_delivery,omitempty"`
	FleetRepos      []string         `json:"fleet_repos,omitempty"`
	LocalMCPServers []string         `json:"local_mcp_servers,omitempty"`
	Tags            []string         `json:"tags,omitempty"`
	MCPServers      []string         `json:"mcp_servers,omitempty"`
	ToolPacks       []string         `json:"tool_packs,omitempty"`
	Path            string           `json:"path"`
	Content         string           `json:"content,omitempty"`
	Files           []string         `json:"files,omitempty"`
	Source          *SkillProvenance `json:"source,omitempty"`
}

// AppendUniqueString appends item to dst if non-empty and not already present.
func AppendUniqueString(dst []string, item string) []string {
	if item == "" || slices.Contains(dst, item) {
		return dst
	}
	return append(dst, item)
}

func cloneBoolPtr(src *bool) *bool {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

// ParseSkillFrontmatter extracts metadata from a SKILL.md file's YAML frontmatter.
func ParseSkillFrontmatter(slug, content string) Skill {
	sk := Skill{Name: slug}
	trimmed := strings.TrimSpace(content)
	if !strings.HasPrefix(trimmed, "---") {
		return sk
	}
	rest := strings.TrimPrefix(trimmed, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	fm, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return sk
	}
	listField := ""
	for line := range strings.SplitSeq(fm, "\n") {
		raw := strings.TrimSpace(line)
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if listField != "" && strings.HasPrefix(raw, "- ") {
			appendFrontmatterListItem(&sk, listField, strings.Trim(strings.TrimSpace(raw[2:]), `"'`))
			continue
		}
		listField = ""
		k, val, ok := strings.Cut(raw, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		listField = applyFrontmatterField(&sk, k, val)
	}
	return sk
}

func appendFrontmatterListItem(sk *Skill, field, item string) {
	switch field {
	case "tags":
		if item != "" {
			sk.Tags = append(sk.Tags, item)
		}
	case "mcp_servers":
		sk.MCPServers = AppendUniqueString(sk.MCPServers, strings.ToLower(item))
	case "tool_packs":
		low := strings.ToLower(item)
		sk.ToolPacks = AppendUniqueString(sk.ToolPacks, low)
		sk.MCPServers = AppendUniqueString(sk.MCPServers, low)
	case "local_mcp_servers":
		sk.LocalMCPServers = AppendUniqueString(sk.LocalMCPServers, strings.ToLower(item))
	case "fleet_tags":
		sk.FleetTags = AppendUniqueString(sk.FleetTags, strings.ToLower(item))
	case "fleet_repos":
		sk.FleetRepos = AppendUniqueString(sk.FleetRepos, strings.ToLower(item))
	}
}

func parseFrontmatterList(val string, lower bool) []string {
	val = strings.Trim(val, "[]")
	var out []string
	for s := range strings.SplitSeq(val, ",") {
		clean := strings.Trim(strings.TrimSpace(s), `"'`)
		if lower {
			clean = strings.ToLower(clean)
		}
		out = AppendUniqueString(out, clean)
	}
	return out
}

func applyFrontmatterField(sk *Skill, k, val string) string {
	switch k {
	case "name":
		if val != "" {
			sk.Name = val
		}
	case "description":
		sk.Description = val
	case "model":
		sk.Model = val
	case "approval":
		sk.Approval = val
	case "exposure":
		clean := strings.ToLower(strings.TrimSpace(val))
		if clean == ExposureAssistantOnly || clean == ExposurePersonalDevices || clean == ExposureAllDevices || clean == ExposureTagged {
			sk.Exposure = clean
		}
	case "require_personal":
		if strings.EqualFold(val, "true") {
			v := true
			sk.RequirePersonal = &v
		} else if strings.EqualFold(val, "false") {
			v := false
			sk.RequirePersonal = &v
		}
	case "sync_to_fleet":
		sk.SyncToFleet = strings.EqualFold(val, "true")
	case "fleet_delivery":
		clean := strings.ToLower(strings.TrimSpace(val))
		if clean == "mcp" || clean == "disk" {
			sk.FleetDelivery = clean
		}
	default:
		return applyFrontmatterListField(sk, k, val)
	}
	return ""
}

func applyFrontmatterListField(sk *Skill, k, val string) string {
	switch k {
	case "fleet_tags":
		if val == "" {
			return "fleet_tags"
		}
		for _, t := range parseFrontmatterList(val, true) {
			sk.FleetTags = AppendUniqueString(sk.FleetTags, t)
		}
	case "fleet_repos":
		if val == "" {
			return "fleet_repos"
		}
		for _, r := range parseFrontmatterList(val, true) {
			sk.FleetRepos = AppendUniqueString(sk.FleetRepos, r)
		}
	case "local_mcp_servers":
		if val == "" {
			return "local_mcp_servers"
		}
		for _, srv := range parseFrontmatterList(val, true) {
			sk.LocalMCPServers = AppendUniqueString(sk.LocalMCPServers, srv)
		}
	case "tags":
		if val == "" {
			return "tags"
		}
		sk.Tags = append(sk.Tags, parseFrontmatterList(val, false)...)
	case "mcp_servers":
		if val == "" {
			return "mcp_servers"
		}
		for _, srv := range parseFrontmatterList(val, true) {
			sk.MCPServers = AppendUniqueString(sk.MCPServers, srv)
		}
	case "tool_packs":
		if val == "" {
			return "tool_packs"
		}
		for _, pk := range parseFrontmatterList(val, true) {
			sk.ToolPacks = AppendUniqueString(sk.ToolPacks, pk)
			sk.MCPServers = AppendUniqueString(sk.MCPServers, pk)
		}
	}
	return ""
}

// MatchSkillForNodeWithProfile enforces exposure/personal ceilings before matching tags for delivery ("mcp" or "disk").
func MatchSkillForNodeWithProfile(sk Skill, effectiveTags []string, isPersonal bool) (bool, string) {
	switch sk.Exposure {
	case ExposureAssistantOnly:
		return false, ""
	case ExposurePersonalDevices:
		if !isPersonal {
			return false, ""
		}
	}
	if sk.RequirePersonal != nil && *sk.RequirePersonal && !isPersonal {
		return false, ""
	}
	if sk.SyncToFleet {
		return true, cmp.Or(sk.FleetDelivery, "disk")
	}
	if len(sk.FleetTags) == 0 {
		return false, ""
	}
	for _, want := range sk.FleetTags {
		if want == "*" {
			return true, cmp.Or(sk.FleetDelivery, "mcp")
		}
		for _, have := range effectiveTags {
			if strings.EqualFold(strings.TrimSpace(have), strings.TrimSpace(want)) {
				return true, cmp.Or(sk.FleetDelivery, "mcp")
			}
		}
	}
	return false, ""
}

func (v *Vault) extraSkillDirMap() map[string]string {
	if v == nil || len(v.ExtraSkillDirs) == 0 {
		return nil
	}
	out := make(map[string]string)
	for _, rawDir := range v.ExtraSkillDirs {
		dir := filepath.Clean(strings.TrimSpace(rawDir))
		if dir == "" || dir == "." {
			continue
		}
		slug := strings.ToLower(strings.TrimSpace(filepath.Base(dir)))
		if !SkillSlugRE.MatchString(slug) {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil && !info.IsDir() {
			if _, exists := out[slug]; !exists {
				out[slug] = dir
			}
		}
	}
	return out
}

func (v *Vault) extraSkillBundleMap() map[string]PluginSkillBundle {
	if v == nil || len(v.ExtraSkills) == 0 {
		return nil
	}
	out := make(map[string]PluginSkillBundle, len(v.ExtraSkills))
	for _, b := range v.ExtraSkills {
		slug := strings.ToLower(strings.TrimSpace(b.Slug))
		if !SkillSlugRE.MatchString(slug) || strings.TrimSpace(b.Content) == "" {
			continue
		}
		if _, exists := out[slug]; !exists {
			b.Slug = slug
			out[slug] = b
		}
	}
	return out
}

func applyPluginSkillBundleDefaults(sk Skill, b PluginSkillBundle) Skill {
	sk.PluginName = b.PluginName
	if sk.Exposure == "" && b.Exposure != "" {
		sk.Exposure = b.Exposure
	}
	if sk.RequirePersonal == nil && b.RequirePersonal != nil {
		sk.RequirePersonal = cloneBoolPtr(b.RequirePersonal)
	}
	return sk
}

func sortedSkillBundleFileKeys(files map[string]string) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for k := range files {
		if clean, err := validateSkillSubpath(k); err == nil {
			out = append(out, clean)
		}
	}
	slices.Sort(out)
	return out
}

// ReadExtraSkillFile reads SKILL.md or a validated companion file from an extra plugin skill directory.
func ReadExtraSkillFile(dir, relFile string) (string, error) {
	sub := "SKILL.md"
	if trimmed := strings.TrimSpace(relFile); trimmed != "" && trimmed != "SKILL.md" {
		cleanSub, err := validateSkillSubpath(trimmed)
		if err != nil {
			return "", err
		}
		sub = cleanSub
	}
	full := filepath.Join(dir, filepath.FromSlash(sub))
	info, err := os.Lstat(full)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return "", newErr("invalid plugin skill file", http.StatusBadRequest)
	}
	if info.Size() > MaxSkillFileBytes {
		return "", newErr(fmt.Sprintf("skill file %s exceeds %d byte limit", sub, MaxSkillFileBytes), http.StatusBadRequest)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ListSkills returns metadata for all _skills/*/SKILL.md files and installed plugin skills.
func (v *Vault) ListSkills() ([]Skill, error) {
	skillsDir := filepath.Join(v.Root, "_skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []Skill
	seen := make(map[string]bool)
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		slug := ent.Name()
		rel := "_skills/" + slug + "/SKILL.md"
		content, rErr := v.ReadFile(rel)
		if rErr != nil {
			continue
		}
		sk := ParseSkillFrontmatter(slug, content)
		sk.Name = slug
		sk.Path = rel
		sk.Files = v.listSkillFiles(slug)
		sk.Source = v.readSkillProvenance(slug)
		seen[strings.ToLower(slug)] = true
		out = append(out, sk)
	}
	for slug, dir := range v.extraSkillDirMap() {
		if seen[slug] {
			continue
		}
		content, rErr := ReadExtraSkillFile(dir, "SKILL.md")
		if rErr != nil {
			continue
		}
		sk := ParseSkillFrontmatter(slug, content)
		sk.Name = slug
		sk.Path = "_skills/" + slug + "/SKILL.md"
		sk.Files = ListFilesInSkillDir(dir)
		seen[slug] = true
		out = append(out, sk)
	}
	for slug, b := range v.extraSkillBundleMap() {
		if seen[slug] {
			continue
		}
		sk := applyPluginSkillBundleDefaults(ParseSkillFrontmatter(slug, b.Content), b)
		sk.Name = slug
		sk.Path = "_skills/" + slug + "/SKILL.md"
		sk.Files = sortedSkillBundleFileKeys(b.Files)
		seen[slug] = true
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetSkill reads one skill bundle including full Markdown content.
func (v *Vault) GetSkill(name string) (Skill, error) {
	slug := strings.TrimSpace(name)
	if !SkillSlugRE.MatchString(slug) {
		return Skill{}, newErr("invalid skill name", http.StatusBadRequest)
	}
	rel := "_skills/" + slug + "/SKILL.md"
	content, err := v.ReadFile(rel)
	if err != nil {
		if extraDir, ok := v.extraSkillDirMap()[strings.ToLower(slug)]; ok {
			extraContent, eErr := ReadExtraSkillFile(extraDir, "SKILL.md")
			if eErr != nil {
				return Skill{}, eErr
			}
			sk := ParseSkillFrontmatter(slug, extraContent)
			sk.Name = slug
			sk.Path = rel
			sk.Content = extraContent
			sk.Files = ListFilesInSkillDir(extraDir)
			return sk, nil
		}
		if b, ok := v.extraSkillBundleMap()[strings.ToLower(slug)]; ok {
			sk := applyPluginSkillBundleDefaults(ParseSkillFrontmatter(slug, b.Content), b)
			sk.Name = slug
			sk.Path = rel
			sk.Content = b.Content
			sk.Files = sortedSkillBundleFileKeys(b.Files)
			return sk, nil
		}
		return Skill{}, err
	}
	sk := ParseSkillFrontmatter(slug, content)
	sk.Name = slug
	sk.Path = rel
	sk.Content = content
	sk.Files = v.listSkillFiles(slug)
	sk.Source = v.readSkillProvenance(slug)
	return sk, nil
}

// ReadSkillFile reads SKILL.md or a validated companion file inside _skills/<name>/ or an extra plugin skill directory.
func (v *Vault) ReadSkillFile(name, relFile string) (string, error) {
	slug := strings.TrimSpace(name)
	if !SkillSlugRE.MatchString(slug) {
		return "", newErr("invalid skill name", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(relFile)
	if trimmed == "" || trimmed == "SKILL.md" {
		content, err := v.ReadFile("_skills/" + slug + "/SKILL.md")
		if err != nil {
			if extraDir, ok := v.extraSkillDirMap()[strings.ToLower(slug)]; ok {
				return ReadExtraSkillFile(extraDir, "SKILL.md")
			}
			if b, ok := v.extraSkillBundleMap()[strings.ToLower(slug)]; ok {
				return b.Content, nil
			}
		}
		return content, err
	}
	cleanSub, err := validateSkillSubpath(trimmed)
	if err != nil {
		return "", err
	}
	b, err := v.ReadFileBytes("_skills/"+slug+"/"+cleanSub, MaxSkillFileBytes)
	if err != nil {
		if extraDir, ok := v.extraSkillDirMap()[strings.ToLower(slug)]; ok {
			return ReadExtraSkillFile(extraDir, cleanSub)
		}
		if bundle, ok := v.extraSkillBundleMap()[strings.ToLower(slug)]; ok {
			if txt, exists := bundle.Files[cleanSub]; exists {
				return txt, nil
			}
			return "", os.ErrNotExist
		}
		return "", err
	}
	return string(b), nil
}

// SaveSkill writes _skills/<name>/SKILL.md.
func (v *Vault) SaveSkill(name, content string) (Skill, error) {
	slug := strings.TrimSpace(name)
	if !SkillSlugRE.MatchString(slug) {
		return Skill{}, newErr("skill name must match [a-z0-9][a-z0-9_-]*", http.StatusBadRequest)
	}
	rel := "_skills/" + slug + "/SKILL.md"
	if _, err := v.WriteFile(rel, content); err != nil {
		return Skill{}, err
	}
	return v.GetSkill(slug)
}

// SaveSkillBundle atomically replaces _skills/<name>/ with SKILL.md, companion files, and optional provenance.
func (v *Vault) SaveSkillBundle(name, skillMD string, extraFiles map[string][]byte, prov *SkillProvenance) (Skill, error) {
	slug := strings.TrimSpace(name)
	if !SkillSlugRE.MatchString(slug) {
		return Skill{}, newErr("skill name must match [a-z0-9][a-z0-9_-]*", http.StatusBadRequest)
	}
	if len(extraFiles)+1 > MaxSkillBundleFiles {
		return Skill{}, newErr(fmt.Sprintf("skill bundle exceeds %d file limit", MaxSkillBundleFiles), http.StatusBadRequest)
	}
	totalBytes := len(skillMD)
	cleanExtra := make(map[string][]byte, len(extraFiles))
	for rawSub, data := range extraFiles {
		cleanSub, err := validateSkillSubpath(rawSub)
		if err != nil {
			return Skill{}, err
		}
		if len(data) > MaxSkillFileBytes {
			return Skill{}, newErr(fmt.Sprintf("skill file %q exceeds %d byte limit", cleanSub, MaxSkillFileBytes), http.StatusBadRequest)
		}
		totalBytes += len(data)
		if totalBytes > MaxSkillBundleBytes {
			return Skill{}, newErr(fmt.Sprintf("skill bundle exceeds %d byte total limit", MaxSkillBundleBytes), http.StatusBadRequest)
		}
		cleanExtra[cleanSub] = data
	}

	_, dirFull, err := v.ResolveRel("_skills/" + slug)
	if err != nil {
		return Skill{}, err
	}
	if err := os.RemoveAll(dirFull); err != nil {
		return Skill{}, err
	}
	if _, err := v.WriteFile("_skills/"+slug+"/SKILL.md", skillMD); err != nil {
		return Skill{}, err
	}
	for cleanSub, data := range cleanExtra {
		_, fileFull, rErr := v.ResolveRel("_skills/" + slug + "/" + cleanSub)
		if rErr != nil {
			return Skill{}, rErr
		}
		if mkErr := os.MkdirAll(filepath.Dir(fileFull), 0o755); mkErr != nil {
			return Skill{}, mkErr
		}
		if wErr := os.WriteFile(fileFull, data, 0o644); wErr != nil {
			return Skill{}, wErr
		}
	}
	if prov != nil {
		rawProv, mErr := json.MarshalIndent(prov, "", "  ")
		if mErr != nil {
			return Skill{}, mErr
		}
		_, provFull, rErr := v.ResolveRel("_skills/" + slug + "/" + skillProvenanceFile)
		if rErr != nil {
			return Skill{}, rErr
		}
		if wErr := os.WriteFile(provFull, append(rawProv, '\n'), 0o644); wErr != nil {
			return Skill{}, wErr
		}
	}
	return v.GetSkill(slug)
}

// DeleteSkill removes the entire _skills/<name>/ bundle directory.
func (v *Vault) DeleteSkill(name string) error {
	slug := strings.TrimSpace(name)
	if !SkillSlugRE.MatchString(slug) {
		return newErr("invalid skill name", http.StatusBadRequest)
	}
	rel := "_skills/" + slug + "/SKILL.md"
	_, full, err := v.ResolveRel(rel)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(full); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return newErr(fmt.Sprintf("skill %q not found", slug), http.StatusNotFound)
		}
		return statErr
	}
	_, dirFull, err := v.ResolveRel("_skills/" + slug)
	if err != nil {
		return err
	}
	return os.RemoveAll(dirFull)
}

func validateSkillSubpath(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", newErr("invalid skill file path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("skill file path must be relative", http.StatusBadRequest)
	}
	slash := filepath.ToSlash(filepath.Clean(trimmed))
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") || strings.Contains(slash, "/../") {
		return "", newErr("skill file path escapes bundle directory", http.StatusBadRequest)
	}
	if slash == "SKILL.md" || slash == skillProvenanceFile {
		return "", newErr(fmt.Sprintf("%s cannot be addressed as a companion file", slash), http.StatusBadRequest)
	}
	for seg := range strings.SplitSeq(slash, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", newErr("hidden files are not allowed in skill bundles", http.StatusBadRequest)
		}
	}
	return slash, nil
}

func (v *Vault) listSkillFiles(slug string) []string {
	_, dirFull, err := v.ResolveRel("_skills/" + slug)
	if err != nil {
		return nil
	}
	return ListFilesInSkillDir(dirFull)
}

// ListFilesInSkillDir returns sorted relative paths of companion files inside dirFull (excluding SKILL.md and hidden entries).
func ListFilesInSkillDir(dirFull string) []string {
	var files []string
	_ = filepath.WalkDir(dirFull, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d == nil || p == dirFull {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if rel, rErr := filepath.Rel(dirFull, p); rErr == nil {
			if slash := filepath.ToSlash(rel); slash != "SKILL.md" {
				files = append(files, slash)
			}
		}
		return nil
	})
	slices.Sort(files)
	return files
}

func (v *Vault) readSkillProvenance(slug string) *SkillProvenance {
	b, err := v.ReadFileBytes("_skills/"+slug+"/"+skillProvenanceFile, 64*1024)
	if err != nil {
		return nil
	}
	var prov SkillProvenance
	if err := json.Unmarshal(b, &prov); err != nil || strings.TrimSpace(prov.Source) == "" {
		return nil
	}
	return &prov
}
