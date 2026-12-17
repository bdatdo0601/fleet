package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

type ghTreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

func (r *SkillRegistry) fetchGitHub(ctx context.Context, parsed ParsedSkillSource, slugOverride string) (*FetchedSkillBundle, error) {
	_, apiBase, rawBase := r.baseURLs()
	if err := r.validateOutboundURL(apiBase); err != nil {
		return nil, err
	}
	if err := r.validateOutboundURL(rawBase); err != nil {
		return nil, err
	}

	ref := cmp.Or(parsed.Ref, "HEAD")
	commitSHA := r.resolveGitHubCommitSHA(ctx, apiBase, parsed.Owner, parsed.Repo, ref)
	resolvedRef := cmp.Or(commitSHA, ref)

	entries, status, err := r.fetchGitHubTree(ctx, apiBase, parsed.Owner, parsed.Repo, resolvedRef)
	if err == nil && status == http.StatusOK {
		return r.buildGitHubBundleFromTree(ctx, rawBase, parsed, ref, resolvedRef, commitSHA, entries, slugOverride)
	}
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		if fallback, ok := r.fetchGitHubRawFallback(ctx, rawBase, parsed, resolvedRef, ref, commitSHA, slugOverride); ok {
			return fallback, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, newErr(fmt.Sprintf("GitHub repository %s/%s (ref %s) not found", parsed.Owner, parsed.Repo, ref), http.StatusNotFound)
	}
	return nil, newErr(fmt.Sprintf("GitHub tree lookup failed (%d)", status), http.StatusBadGateway)
}

func (r *SkillRegistry) resolveGitHubCommitSHA(ctx context.Context, apiBase, owner, repo, ref string) string {
	if ghCommitSHARE.MatchString(ref) {
		return strings.ToLower(ref)
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/commits/%s", apiBase, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(ref))
	body, status, err := r.doGET(ctx, endpoint, "application/vnd.github.sha", 1024)
	if err != nil || status != http.StatusOK {
		return ""
	}
	sha := strings.TrimSpace(string(body))
	if ghCommitSHARE.MatchString(sha) {
		return strings.ToLower(sha)
	}
	return ""
}

func (r *SkillRegistry) fetchGitHubTree(ctx context.Context, apiBase, owner, repo, resolvedRef string) ([]ghTreeEntry, int, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s?recursive=1", apiBase, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(resolvedRef))
	body, status, err := r.doGET(ctx, endpoint, "application/vnd.github+json", 2*1024*1024)
	if err != nil || status != http.StatusOK {
		return nil, status, err
	}
	var treeResp struct {
		Tree []ghTreeEntry `json:"tree"`
	}
	if err := json.Unmarshal(body, &treeResp); err != nil {
		return nil, status, fmt.Errorf("parse GitHub tree response: %w", err)
	}
	return treeResp.Tree, status, nil
}

func (r *SkillRegistry) buildGitHubBundleFromTree(
	ctx context.Context,
	rawBase string,
	parsed ParsedSkillSource,
	ref, resolvedRef, commitSHA string,
	entries []ghTreeEntry,
	slugOverride string,
) (*FetchedSkillBundle, error) {
	skillMDPath, skillDir, err := selectGitHubSkillMD(entries, parsed)
	if err != nil {
		return nil, err
	}
	rawSkillURL := buildGitHubRawURL(rawBase, parsed.Owner, parsed.Repo, resolvedRef, skillMDPath)
	rawSkillMD, status, err := r.doGET(ctx, rawSkillURL, "text/plain", maxSkillFileBytes)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK || len(strings.TrimSpace(string(rawSkillMD))) == 0 || !isSafeUTF8Text(rawSkillMD) {
		return nil, newErr(fmt.Sprintf("failed to download %s (HTTP %d)", skillMDPath, status), http.StatusBadGateway)
	}
	sanitized, stripped := SanitizeExternalSkillContent(string(rawSkillMD))

	extraFiles, files, skipped, hasScripts := r.downloadGitHubCompanions(ctx, rawBase, parsed.Owner, parsed.Repo, resolvedRef, skillDir, len(rawSkillMD), entries)
	dirName := path.Base(skillDir)
	if skillDir == "" || dirName == "." {
		dirName = parsed.Repo
	}
	meta := ParseSkillFrontmatter(dirName, sanitized)
	slug := resolveFinalSkillSlug(slugOverride, parsed.SkillID, dirName, meta.Name, parsed.Repo)
	if slug == "" {
		return nil, newErr("could not derive valid skill slug", http.StatusBadRequest)
	}
	skillID := cmp.Or(parsed.SkillID, dirName)
	installSpec := parsed.Owner + "/" + parsed.Repo
	if skillID != "" && skillDir != "" {
		installSpec += "@" + skillID
	}
	ghURL := fmt.Sprintf("https://github.com/%s/%s", parsed.Owner, parsed.Repo)
	if skillDir != "" {
		ghURL = fmt.Sprintf("%s/tree/%s/%s", ghURL, cmp.Or(commitSHA, ref), skillDir)
	}
	return &FetchedSkillBundle{
		Slug:                slug,
		Name:                cmp.Or(meta.Name, slug),
		Description:         meta.Description,
		Content:             sanitized,
		ExtraFiles:          extraFiles,
		Files:               files,
		SkippedFiles:        skipped,
		HasScripts:          hasScripts,
		SyncToFleetStripped: stripped,
		Provenance: SkillProvenance{
			Source:      installSpec,
			SkillID:     skillID,
			Repo:        parsed.Owner + "/" + parsed.Repo,
			Subpath:     skillDir,
			Ref:         ref,
			CommitSHA:   commitSHA,
			URL:         ghURL,
			InstalledAt: registry.NowISO(),
		},
	}, nil
}

func (r *SkillRegistry) downloadGitHubCompanions(
	ctx context.Context,
	rawBase, owner, repo, resolvedRef, skillDir string,
	initialBytes int,
	entries []ghTreeEntry,
) (extra map[string][]byte, files, skipped []string, hasScripts bool) {
	extra = make(map[string][]byte)
	totalBytes := initialBytes
	prefix := ""
	if skillDir != "" {
		prefix = skillDir + "/"
	}
	for _, ent := range entries {
		if ent.Type != "blob" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(ent.Path, prefix) {
			continue
		}
		rel := strings.TrimPrefix(ent.Path, prefix)
		if rel == "" || rel == "SKILL.md" {
			continue
		}
		if hasHiddenSegment(rel) || ent.Mode == "120000" {
			skipped = append(skipped, rel)
			continue
		}
		if len(files) >= maxSkillBundleFiles-1 || ent.Size > maxSkillFileBytes || totalBytes+int(ent.Size) > maxSkillBundleBytes {
			skipped = append(skipped, rel)
			continue
		}
		rawURL := buildGitHubRawURL(rawBase, owner, repo, resolvedRef, ent.Path)
		data, status, err := r.doGET(ctx, rawURL, "text/plain", maxSkillFileBytes)
		if err != nil || status != http.StatusOK || !isSafeUTF8Text(data) || totalBytes+len(data) > maxSkillBundleBytes {
			skipped = append(skipped, rel)
			continue
		}
		totalBytes += len(data)
		extra[rel] = data
		files = append(files, rel)
		if isScriptRelPath(rel) {
			hasScripts = true
		}
	}
	slices.Sort(files)
	slices.Sort(skipped)
	return extra, files, skipped, hasScripts
}

func (r *SkillRegistry) fetchGitHubRawFallback(
	ctx context.Context,
	rawBase string,
	parsed ParsedSkillSource,
	resolvedRef, ref, commitSHA, slugOverride string,
) (*FetchedSkillBundle, bool) {
	var candidates []string
	if parsed.Subpath != "" {
		candidates = append(candidates, parsed.Subpath+"/SKILL.md")
	}
	if parsed.SkillID != "" {
		s := parsed.SkillID
		candidates = append(candidates,
			"skills/"+s+"/SKILL.md",
			s+"/SKILL.md",
			".agents/skills/"+s+"/SKILL.md",
			".claude/skills/"+s+"/SKILL.md",
		)
	}
	if parsed.Subpath == "" && parsed.SkillID == "" {
		candidates = append(candidates, "SKILL.md")
	}
	for _, cand := range candidates {
		rawURL := buildGitHubRawURL(rawBase, parsed.Owner, parsed.Repo, resolvedRef, cand)
		data, status, err := r.doGET(ctx, rawURL, "text/plain", maxSkillFileBytes)
		if err != nil || status != http.StatusOK || len(strings.TrimSpace(string(data))) == 0 || !isSafeUTF8Text(data) {
			continue
		}
		sanitized, stripped := SanitizeExternalSkillContent(string(data))
		skillDir := trimSkillMDParent(cand)
		dirName := path.Base(skillDir)
		if skillDir == "" || dirName == "." {
			dirName = parsed.Repo
		}
		meta := ParseSkillFrontmatter(dirName, sanitized)
		slug := resolveFinalSkillSlug(slugOverride, parsed.SkillID, dirName, meta.Name, parsed.Repo)
		if slug == "" {
			continue
		}
		skillID := cmp.Or(parsed.SkillID, dirName)
		installSpec := parsed.Owner + "/" + parsed.Repo
		if skillID != "" && skillDir != "" {
			installSpec += "@" + skillID
		}
		return &FetchedSkillBundle{
			Slug:                slug,
			Name:                cmp.Or(meta.Name, slug),
			Description:         meta.Description,
			Content:             sanitized,
			SyncToFleetStripped: stripped,
			Provenance: SkillProvenance{
				Source:      installSpec,
				SkillID:     skillID,
				Repo:        parsed.Owner + "/" + parsed.Repo,
				Subpath:     skillDir,
				Ref:         ref,
				CommitSHA:   commitSHA,
				URL:         rawURL,
				InstalledAt: registry.NowISO(),
			},
		}, true
	}
	return nil, false
}

func selectGitHubSkillMD(entries []ghTreeEntry, parsed ParsedSkillSource) (skillMDPath, skillDir string, err error) {
	var skillFiles []string
	for _, ent := range entries {
		if ent.Type == "blob" && path.Base(ent.Path) == "SKILL.md" {
			skillFiles = append(skillFiles, ent.Path)
		}
	}
	slices.Sort(skillFiles)
	if len(skillFiles) == 0 {
		return "", "", newErr(fmt.Sprintf("no SKILL.md found in %s/%s", parsed.Owner, parsed.Repo), http.StatusNotFound)
	}
	if parsed.Subpath != "" {
		want := parsed.Subpath + "/SKILL.md"
		for _, p := range skillFiles {
			if p == want {
				return p, parsed.Subpath, nil
			}
		}
		return "", "", newErr(fmt.Sprintf("SKILL.md not found at subpath %q in %s/%s", parsed.Subpath, parsed.Owner, parsed.Repo), http.StatusNotFound)
	}
	if parsed.SkillID != "" {
		return matchSkillIDInPaths(skillFiles, parsed.Owner, parsed.Repo, parsed.SkillID)
	}
	if len(skillFiles) == 1 {
		p := skillFiles[0]
		return p, trimSkillMDParent(p), nil
	}
	var names []string
	for _, p := range skillFiles {
		dir := trimSkillMDParent(p)
		if dir == "" {
			names = append(names, parsed.Repo)
		} else {
			names = append(names, path.Base(dir))
		}
		if len(names) >= 20 {
			break
		}
	}
	return "", "", newErr(fmt.Sprintf("repository %s/%s contains multiple skills (%s); specify %s/%s@<skill>", parsed.Owner, parsed.Repo, strings.Join(names, ", "), parsed.Owner, parsed.Repo), http.StatusBadRequest)
}

func matchSkillIDInPaths(skillFiles []string, owner, repo, skillID string) (string, string, error) {
	preferred := []string{
		"skills/" + skillID + "/SKILL.md",
		skillID + "/SKILL.md",
		".agents/skills/" + skillID + "/SKILL.md",
		".claude/skills/" + skillID + "/SKILL.md",
	}
	for _, want := range preferred {
		for _, p := range skillFiles {
			if strings.EqualFold(p, want) {
				return p, trimSkillMDParent(p), nil
			}
		}
	}
	suffix := "/" + strings.ToLower(skillID) + "/skill.md"
	for _, p := range skillFiles {
		if strings.HasSuffix(strings.ToLower(p), suffix) {
			return p, trimSkillMDParent(p), nil
		}
	}
	if len(skillFiles) == 1 && skillFiles[0] == "SKILL.md" && strings.EqualFold(skillID, repo) {
		return "SKILL.md", "", nil
	}
	return "", "", newErr(fmt.Sprintf("skill %q not found in %s/%s", skillID, owner, repo), http.StatusNotFound)
}

func buildGitHubRawURL(rawBase, owner, repo, ref, filePath string) string {
	segs := strings.Split(filePath, "/")
	escaped := make([]string, 0, len(segs))
	for _, s := range segs {
		escaped = append(escaped, url.PathEscape(s))
	}
	return fmt.Sprintf("%s/%s/%s/%s/%s", rawBase, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(ref), strings.Join(escaped, "/"))
}

func resolveFinalSkillSlug(candidates ...string) string {
	for _, c := range candidates {
		if slug := NormalizeSkillSlug(c); slug != "" {
			return slug
		}
	}
	return ""
}

func hasHiddenSegment(rel string) bool {
	for seg := range strings.SplitSeq(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func isScriptRelPath(rel string) bool {
	low := strings.ToLower(rel)
	if strings.HasPrefix(low, "scripts/") {
		return true
	}
	switch path.Ext(low) {
	case ".sh", ".bash", ".zsh", ".py", ".js", ".ts", ".rb":
		return true
	default:
		return false
	}
}
