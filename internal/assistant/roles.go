package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var roleSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// RolePermissions defines tool/mode permissions declared by an Agent Role.
type RolePermissions struct {
	Mode         string   `json:"mode,omitempty"`
	AllowedTools []string `json:"allowed_tools,omitempty"`
	DeniedTools  []string `json:"denied_tools,omitempty"`
}

// AgentRole represents a resolved Markdown role definition from repo or Vault _agents/.
type AgentRole struct {
	Slug         string          `json:"slug"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Model        string          `json:"model,omitempty"`
	Harness      string          `json:"harness,omitempty"`
	Permissions  RolePermissions `json:"permissions"`
	SystemPrompt string          `json:"system_prompt,omitempty"`
	Source       string          `json:"source"`
	SourcePath   string          `json:"source_path"`
	RoleSHA256   string          `json:"role_sha256"`
	RawMarkdown  string          `json:"raw_markdown,omitempty"`
}

// AppliedRoleSnapshot is the immutable role payload frozen onto a session owner or run.
type AppliedRoleSnapshot struct {
	Slug        string          `json:"slug"`
	Name        string          `json:"name"`
	Model       string          `json:"model,omitempty"`
	Harness     string          `json:"harness,omitempty"`
	Source      string          `json:"source"`
	RoleSHA256  string          `json:"role_sha256"`
	Permissions RolePermissions `json:"permissions"`
}

func validateRoleSlug(slug string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(slug))
	if !roleSlugRE.MatchString(clean) {
		return "", newErr(fmt.Sprintf("invalid role slug %q (use lowercase [a-z0-9_-])", slug), http.StatusBadRequest)
	}
	return clean, nil
}

// ParseAgentRoleMarkdown parses YAML frontmatter and Markdown system instructions into AgentRole.
func ParseAgentRoleMarkdown(slug, source, sourcePath, raw string) AgentRole {
	sum := sha256.Sum256([]byte(raw))
	role := AgentRole{
		Slug:        slug,
		Name:        slug,
		Source:      source,
		SourcePath:  sourcePath,
		RoleSHA256:  hex.EncodeToString(sum[:]),
		RawMarkdown: raw,
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		role.SystemPrompt = strings.TrimSpace(norm)
		return role
	}
	rest := norm[4:]
	before, after, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		role.SystemPrompt = strings.TrimSpace(norm)
		return role
	}
	fm := before
	role.SystemPrompt = strings.TrimSpace(after)
	listKey := ""
	for line := range strings.SplitSeq(fm, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasPrefix(trim, "- ") && listKey != "" {
			item := strings.Trim(strings.TrimSpace(trim[2:]), `"'`)
			switch listKey {
			case "allowed_tools":
				role.Permissions.AllowedTools = append(role.Permissions.AllowedTools, item)
			case "denied_tools":
				role.Permissions.DeniedTools = append(role.Permissions.DeniedTools, item)
			}
			continue
		}
		k, v, ok := strings.Cut(trim, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		listKey = ""
		switch k {
		case "name":
			role.Name = cmp.Or(v, role.Slug)
		case "description":
			role.Description = v
		case "model":
			role.Model = v
		case "harness":
			role.Harness = v
		case "mode", "permission_mode":
			role.Permissions.Mode = strings.ToLower(v)
		case "allowed_tools":
			if v == "" {
				listKey = "allowed_tools"
			} else {
				role.Permissions.AllowedTools = parseInlineYAMLList(v)
			}
		case "denied_tools":
			if v == "" {
				listKey = "denied_tools"
			} else {
				role.Permissions.DeniedTools = parseInlineYAMLList(v)
			}
		}
	}
	role.Permissions.AllowedTools = normalizeStringSlice(role.Permissions.AllowedTools)
	role.Permissions.DeniedTools = normalizeStringSlice(role.Permissions.DeniedTools)
	return role
}

func parseInlineYAMLList(raw string) []string {
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]"))
	if trimmed == "" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(trimmed, ",") {
		if item := strings.Trim(strings.TrimSpace(part), `"'`); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func permissionModeRank(mode string) int {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "read_only":
		return 1
	case "ask", "require_approval":
		return 2
	case "auto", "full":
		return 3
	default:
		return 0
	}
}

// IntersectRolePermissions intersects role-requested permissions with caller ceiling; it NEVER widens.
func IntersectRolePermissions(rolePerms, ceiling RolePermissions) RolePermissions {
	out := RolePermissions{}
	rRank := permissionModeRank(rolePerms.Mode)
	cRank := permissionModeRank(ceiling.Mode)
	switch {
	case rRank > 0 && cRank > 0:
		if rRank <= cRank {
			out.Mode = strings.ToLower(strings.TrimSpace(rolePerms.Mode))
		} else {
			out.Mode = strings.ToLower(strings.TrimSpace(ceiling.Mode))
		}
	case cRank > 0:
		out.Mode = strings.ToLower(strings.TrimSpace(ceiling.Mode))
	case rRank > 0:
		out.Mode = strings.ToLower(strings.TrimSpace(rolePerms.Mode))
	}

	rAllow := normalizeStringSlice(rolePerms.AllowedTools)
	cAllow := normalizeStringSlice(ceiling.AllowedTools)
	switch {
	case len(rAllow) > 0 && len(cAllow) > 0:
		for _, t := range rAllow {
			if slices.Contains(cAllow, t) {
				out.AllowedTools = append(out.AllowedTools, t)
			}
		}
	case len(cAllow) > 0:
		out.AllowedTools = slices.Clone(cAllow)
	case len(rAllow) > 0:
		out.AllowedTools = slices.Clone(rAllow)
	}

	deniedSet := make(map[string]bool)
	var denied []string
	for _, d := range append(slices.Clone(rolePerms.DeniedTools), ceiling.DeniedTools...) {
		norm := strings.ToLower(strings.TrimSpace(d))
		if norm != "" && !deniedSet[norm] {
			deniedSet[norm] = true
			denied = append(denied, norm)
		}
	}
	sort.Strings(denied)
	out.DeniedTools = denied
	if len(out.AllowedTools) > 0 && len(deniedSet) > 0 {
		filtered := out.AllowedTools[:0]
		for _, t := range out.AllowedTools {
			if !deniedSet[t] {
				filtered = append(filtered, t)
			}
		}
		out.AllowedTools = filtered
	}
	return out
}

func (e *Engine) roleSearchCandidates(repoPath, slug string) []struct {
	source string
	path   string
} {
	var cands []struct {
		source string
		path   string
	}
	cleanRepo := strings.TrimSpace(repoPath)
	if cleanRepo != "" {
		cands = append(cands,
			struct{ source, path string }{"repo:.fleet", filepath.Join(cleanRepo, ".fleet", "agents", slug+".md")},
			struct{ source, path string }{"repo:.agents", filepath.Join(cleanRepo, ".agents", "agents", slug+".md")},
		)
	}
	if v, err := e.vault(); err == nil && v != nil {
		cands = append(cands, struct{ source, path string }{"vault:_agents", filepath.Join(v.Root, "_agents", slug+".md")})
	}
	return cands
}

// ResolveAgentRole resolves slug using precedence:
// <repo>/.fleet/agents/<slug>.md -> <repo>/.agents/agents/<slug>.md -> Vault _agents/<slug>.md.
func (e *Engine) ResolveAgentRole(slug, repoPath string) (*AgentRole, error) {
	clean, err := validateRoleSlug(slug)
	if err != nil {
		return nil, err
	}
	for _, cand := range e.roleSearchCandidates(repoPath, clean) {
		data, rErr := os.ReadFile(cand.path)
		if rErr != nil {
			continue
		}
		role := ParseAgentRoleMarkdown(clean, cand.source, cand.path, string(data))
		return &role, nil
	}
	return nil, newErr(fmt.Sprintf("agent role %q not found", clean), http.StatusNotFound)
}

// ListAgentRoles lists all resolved roles across optional repoPath and Vault _agents/ using precedence deduplication.
func (e *Engine) ListAgentRoles(repoPath string) ([]AgentRole, error) {
	bySlug := make(map[string]AgentRole)
	addDir := func(source, dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
				continue
			}
			slug := strings.TrimSuffix(ent.Name(), ".md")
			if _, exists := bySlug[slug]; exists {
				continue
			}
			if _, err := validateRoleSlug(slug); err != nil {
				continue
			}
			full := filepath.Join(dir, ent.Name())
			data, rErr := os.ReadFile(full)
			if rErr != nil {
				continue
			}
			role := ParseAgentRoleMarkdown(slug, source, full, string(data))
			role.RawMarkdown = ""
			bySlug[slug] = role
		}
	}
	if cleanRepo := strings.TrimSpace(repoPath); cleanRepo != "" {
		addDir("repo:.fleet", filepath.Join(cleanRepo, ".fleet", "agents"))
		addDir("repo:.agents", filepath.Join(cleanRepo, ".agents", "agents"))
	}
	if v, err := e.vault(); err == nil && v != nil {
		addDir("vault:_agents", filepath.Join(v.Root, "_agents"))
	}
	out := make([]AgentRole, 0, len(bySlug))
	for _, r := range bySlug {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (e *Engine) SaveVaultAgentRoleContext(ctx context.Context, slug, content string) (AgentRole, error) {
	clean, err := validateRoleSlug(slug)
	if err != nil {
		return AgentRole{}, err
	}
	v, err := e.vault()
	if err != nil || v == nil {
		return AgentRole{}, newErr("vault unavailable", http.StatusServiceUnavailable)
	}
	rel := "_agents/" + clean + ".md"
	if _, err := v.WriteFile(rel, content); err != nil {
		return AgentRole{}, err
	}
	v.MaybeGitCommitContext(ctx, e.Config().GitAutoCommit, "assistant: save agent role "+clean)
	return ParseAgentRoleMarkdown(clean, "vault:_agents", filepath.Join(v.Root, rel), content), nil
}

// SaveVaultAgentRole persists a role Markdown file in Vault _agents/<slug>.md.
func (e *Engine) SaveVaultAgentRole(slug, content string) (AgentRole, error) {
	return e.SaveVaultAgentRoleContext(context.Background(), slug, content)
}

// DeleteVaultAgentRoleContext deletes Vault _agents/<slug>.md using ctx for git auto-commit.
func (e *Engine) DeleteVaultAgentRoleContext(ctx context.Context, slug string) error {
	clean, err := validateRoleSlug(slug)
	if err != nil {
		return err
	}
	v, err := e.vault()
	if err != nil || v == nil {
		return newErr("vault unavailable", http.StatusServiceUnavailable)
	}
	if _, err := v.DeleteFile("_agents/" + clean + ".md"); err != nil {
		return err
	}
	v.MaybeGitCommitContext(ctx, e.Config().GitAutoCommit, "assistant: delete agent role "+clean)
	return nil
}

// DeleteVaultAgentRole deletes Vault _agents/<slug>.md.
func (e *Engine) DeleteVaultAgentRole(slug string) error {
	return e.DeleteVaultAgentRoleContext(context.Background(), slug)
}

// FreezeRoleSnapshot builds a deterministic JSON snapshot after intersecting permissions with ceiling.
func FreezeRoleSnapshot(role AgentRole, ceiling RolePermissions) (AppliedRoleSnapshot, string) {
	snap := AppliedRoleSnapshot{
		Slug:        role.Slug,
		Name:        role.Name,
		Model:       role.Model,
		Harness:     role.Harness,
		Source:      role.Source,
		RoleSHA256:  role.RoleSHA256,
		Permissions: IntersectRolePermissions(role.Permissions, ceiling),
	}
	b, _ := json.Marshal(snap)
	return snap, string(b)
}
