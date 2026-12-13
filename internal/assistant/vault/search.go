package vault

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// VaultSearchOptions configures vault search path scoping and raw/ source visibility.
type VaultSearchOptions struct {
	PathPrefix string
	IncludeRaw bool
}

// SearchWithOptions scans Markdown files in the vault matching query terms and opts (excluding raw/ by default).
func (v *Vault) SearchWithOptions(query string, limit int, opts VaultSearchOptions) ([]VaultSearchHit, error) {
	normPrefix, err := NormalizeVaultPrefix(opts.PathPrefix)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	includeRaw := opts.IncludeRaw || IsRawVaultPath(normPrefix)
	rootClean := filepath.Clean(v.Root)
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	var hits []VaultSearchHit
	err = filepath.WalkDir(rootClean, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d == nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == ".obsidian" || name == ".trash" {
				return filepath.SkipDir
			}
			if !includeRaw && filepath.Dir(path) == rootClean && strings.EqualFold(name, "raw") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		rel, rErr := filepath.Rel(rootClean, path)
		if rErr != nil {
			return rErr
		}
		if !MatchVaultPrefix(filepath.ToSlash(rel), normPrefix) {
			return nil
		}
		hit, ok := matchVaultFile(rootClean, path, terms)
		if !ok {
			return nil
		}
		hits = append(hits, hit)
		if len(hits) >= limit {
			return fs.SkipAll
		}
		return nil
	})
	return hits, err
}

func matchVaultFile(root, path string, terms []string) (VaultSearchHit, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return VaultSearchHit{}, false
	}
	rel = filepath.ToSlash(rel)
	data, err := os.ReadFile(path)
	if err != nil {
		return VaultSearchHit{}, false
	}
	text := string(data)
	low := strings.ToLower(rel + "\n" + text)
	for _, term := range terms {
		if !strings.Contains(low, term) {
			return VaultSearchHit{}, false
		}
	}
	return VaultSearchHit{
		Path:    rel,
		Title:   strings.TrimSuffix(filepath.Base(rel), ".md"),
		Snippet: FirstMatchingSnippet(text, terms),
	}, true
}

// FirstMatchingSnippet returns the first non-empty non-divider line matching any term, truncated to 180 bytes.
func FirstMatchingSnippet(text string, terms []string) string {
	for ln := range strings.SplitSeq(text, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || t == "---" {
			continue
		}
		if len(terms) == 0 {
			return TruncateText(t, 180)
		}
		low := strings.ToLower(t)
		for _, term := range terms {
			if strings.Contains(low, term) {
				return TruncateText(t, 180)
			}
		}
	}
	return TruncateText(strings.TrimSpace(text), 180)
}
