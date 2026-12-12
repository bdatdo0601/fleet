package vault

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Search scans Markdown files in the vault for query terms.
func (v *Vault) Search(query string, limit int) ([]VaultSearchHit, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	var hits []VaultSearchHit
	err := filepath.WalkDir(v.Root, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d == nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == ".obsidian" || name == ".trash" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		hit, ok := matchVaultFile(v.Root, path, terms)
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
