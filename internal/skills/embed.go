// Package skills embeds the Fleet agent skills distributed to Claude, Codex, and Antigravity.
package skills

import _ "embed"

// Skill describes one embedded SKILL.md bundle.
type Skill struct {
	Name    string
	Content []byte
}

// Names lists all embedded Fleet skill directory names.
var Names = []string{"fleet-agents", "fleet-browser", "fleet-memory"}

//go:embed fleet-agents/SKILL.md
var fleetAgentsSkill []byte

//go:embed fleet-browser/SKILL.md
var fleetBrowserSkill []byte

//go:embed fleet-memory/SKILL.md
var fleetMemorySkill []byte

// All returns all embedded Fleet skills in deterministic order.
func All() []Skill {
	return []Skill{
		{Name: "fleet-agents", Content: fleetAgentsSkill},
		{Name: "fleet-browser", Content: fleetBrowserSkill},
		{Name: "fleet-memory", Content: fleetMemorySkill},
	}
}
