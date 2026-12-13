package assistant

import _ "embed"

//go:embed builtin_skills/generative-ui.md
var generativeUISkill string

//go:embed builtin_skills/self-extension.md
var selfExtensionSkill string

//go:embed builtin_skills/fleet-ops-routing.md
var fleetOpsRoutingSkill string

//go:embed builtin_skills/credentials-and-mcp.md
var credentialsAndMCPSkill string

//go:embed builtin_skills/llm-wiki.md
var llmWikiSkill string
