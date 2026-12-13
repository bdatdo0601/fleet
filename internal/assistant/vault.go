package assistant

import "github.com/bdatdo0601/fleet/internal/assistant/vault"

// Skill describes one SKILL.md bundle inside <vault>/_skills/<name>/SKILL.md.
type Skill = vault.Skill

// SkillProvenance records upstream source metadata for an installed skill bundle.
type SkillProvenance = vault.SkillProvenance

// PluginSkillBundle holds a read-only skill bundle loaded from an installed plugin.
type PluginSkillBundle = vault.PluginSkillBundle

// VaultSearchHit represents one search match in the Obsidian vault.
type VaultSearchHit = vault.VaultSearchHit

// VaultSearchOptions configures vault search filtering.
type VaultSearchOptions = vault.VaultSearchOptions

// VaultFileInfo describes a file inside a mounted Obsidian vault for UI/sandbox import.
type VaultFileInfo = vault.VaultFileInfo

// VaultTarget describes the resolved primary assistant vault and its auto-write policy.
type VaultTarget = vault.VaultTarget

// Vault manages path-jailed Markdown operations on an Obsidian vault or local assistant workspace.
type Vault struct {
	*vault.Vault
}

// VaultCommit describes one git commit inside a git-backed Obsidian vault.
type VaultCommit = vault.VaultCommit

var skillSlugRE = vault.SkillSlugRE

func builtinScaffoldSkills() map[string]string {
	return map[string]string{
		"_skills/fleet-session-supervisor/SKILL.md": fleetSessionSupervisorSkill,
		"_skills/generative-ui/SKILL.md":            generativeUISkill,
		"_skills/self-extension/SKILL.md":           selfExtensionSkill,
		"_skills/fleet-ops-routing/SKILL.md":        fleetOpsRoutingSkill,
		"_skills/credentials-and-mcp/SKILL.md":      credentialsAndMCPSkill,
		"_skills/llm-wiki/SKILL.md":                 llmWikiSkill,
	}
}

// ResolveVaultRoot resolves cfg.VaultPath (expanding ~) or defaults to fallbackRoot.
func ResolveVaultRoot(configured, fallbackRoot string) string {
	return vault.ResolveVaultRoot(configured, fallbackRoot)
}

// OpenVault returns a Vault rooted at dir (creating default agent files if missing).
func OpenVault(dir string) (*Vault, error) {
	inner, err := vault.OpenVault(dir, builtinScaffoldSkills())
	if err != nil {
		return nil, err
	}
	return &Vault{Vault: inner}, nil
}

// IsAutoWritable reports whether rel sits inside an auto-writable vault folder.
func IsAutoWritable(rel string, allowedDirs []string) bool {
	return vault.IsAutoWritable(rel, allowedDirs)
}

// ParseSkillFrontmatter extracts metadata from a SKILL.md file's YAML frontmatter.
func ParseSkillFrontmatter(slug, content string) Skill {
	return vault.ParseSkillFrontmatter(slug, content)
}

// MatchSkillForNodeWithProfile enforces exposure/personal ceilings before matching tags for delivery ("mcp" or "disk").
func MatchSkillForNodeWithProfile(sk Skill, effectiveTags []string, isPersonal bool) (bool, string) {
	return vault.MatchSkillForNodeWithProfile(sk, effectiveTags, isPersonal)
}

// NonEmptyBody reports whether a markdown file has non-comment, non-heading content.
func NonEmptyBody(content string) bool {
	return vault.NonEmptyBody(content)
}

func appendUniqueString(dst []string, item string) []string {
	return vault.AppendUniqueString(dst, item)
}

func firstMatchingSnippet(text string, terms []string) string {
	return vault.FirstMatchingSnippet(text, terms)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	return vault.TruncateUTF8Bytes(s, maxBytes)
}

func truncateText(s string, maxLen int) string {
	return vault.TruncateText(s, maxLen)
}

func checkDeletableFile(norm, full string) error {
	return vault.CheckDeletableFile(norm, full)
}

func readExtraSkillFile(dir, relFile string) (string, error) {
	return vault.ReadExtraSkillFile(dir, relFile)
}

func listFilesInSkillDir(dirFull string) []string {
	return vault.ListFilesInSkillDir(dirFull)
}
