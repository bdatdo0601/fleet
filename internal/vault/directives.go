package vault

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bdatdo0601/fleet/internal/styleguide"
)

const (
	// SoulRelPath is the canonical assistant identity directive inside the vault.
	SoulRelPath = "_agent/SOUL.md"
	// StyleRelPath is the canonical communication style guide inside the vault.
	StyleRelPath = styleguide.VaultRelPath
	// TriagePolicyRelPath is the canonical triage editorial policy inside the vault.
	TriagePolicyRelPath = "_agent/memory/TRIAGE_POLICY.md"
	// StreamPrefsRelPath is the canonical event stream preferences file inside the vault.
	StreamPrefsRelPath = "_agent/memory/STREAM_PREFS.md"
	// RolesDir is the directory storing agent role prompt definitions inside the vault.
	RolesDir = "_agents"
)

// DirectivePath maps a short directive name to its jailed relative path inside the vault.
func DirectivePath(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "soul":
		return SoulRelPath, true
	case "style":
		return StyleRelPath, true
	case "triage":
		return TriagePolicyRelPath, true
	case "streams", "stream_prefs":
		return StreamPrefsRelPath, true
	default:
		return "", false
	}
}

// ReadDirective reads one named directive file from the vault.
func (v *Vault) ReadDirective(name string) (relPath, content string, err error) {
	rel, ok := DirectivePath(name)
	if !ok {
		return "", "", newErr(fmt.Sprintf("unknown directive %q", name), http.StatusBadRequest)
	}
	content, err = v.ReadFile(rel)
	if err != nil {
		return "", "", err
	}
	return rel, content, nil
}

// WriteDirective writes one named directive file into the vault (normalizing style guide content).
func (v *Vault) WriteDirective(name, content string, gitCommit bool) (string, string, error) {
	rel, ok := DirectivePath(name)
	if !ok {
		return "", "", newErr(fmt.Sprintf("unknown directive %q", name), http.StatusBadRequest)
	}
	if rel == StyleRelPath {
		norm, err := styleguide.Normalize(content)
		if err != nil {
			return "", "", newErr(err.Error(), http.StatusBadRequest)
		}
		content = norm
	}
	if _, err := v.WriteFile(rel, content); err != nil {
		return "", "", err
	}
	if gitCommit {
		v.MaybeGitCommit(true, "directive: update "+rel)
	}
	return rel, content, nil
}

// ListRoles returns the sorted list of role markdown files under _agents/.
func (v *Vault) ListRoles() ([]string, error) {
	dir := filepath.Join(v.Root, RolesDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	var out []string
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
			continue
		}
		out = append(out, strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name())))
	}
	sort.Strings(out)
	return out, nil
}

// ReadRole reads one role prompt markdown file from _agents/<name>.md.
func (v *Vault) ReadRole(name string) (string, error) {
	clean := strings.TrimSuffix(strings.TrimSpace(name), ".md")
	if clean == "" || strings.ContainsAny(clean, `/\`) {
		return "", newErr("invalid role name", http.StatusBadRequest)
	}
	return v.ReadFile(RolesDir + "/" + clean + ".md")
}

// WriteRole saves one role prompt markdown file to _agents/<name>.md.
func (v *Vault) WriteRole(name, content string) error {
	clean := strings.TrimSuffix(strings.TrimSpace(name), ".md")
	if clean == "" || strings.ContainsAny(clean, `/\`) {
		return newErr("invalid role name", http.StatusBadRequest)
	}
	_, err := v.WriteFile(RolesDir+"/"+clean+".md", content)
	return err
}

// DeleteRole removes one role prompt markdown file from _agents/<name>.md.
func (v *Vault) DeleteRole(name string) error {
	clean := strings.TrimSuffix(strings.TrimSpace(name), ".md")
	if clean == "" || strings.ContainsAny(clean, `/\`) {
		return newErr("invalid role name", http.StatusBadRequest)
	}
	_, err := v.DeleteFile(RolesDir + "/" + clean + ".md")
	return err
}
