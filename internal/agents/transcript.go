package agents

import (
	"slices"
	"strings"
)

const (
	// DefaultTranscriptMaxChars is the default total character budget returned by full transcript fetches.
	DefaultTranscriptMaxChars = 120_000
	// MaxTranscriptMaxChars is the hard upper bound on transcript response characters.
	MaxTranscriptMaxChars = 512_000
)

// TranscriptRequest configures a full agent transcript fetch (local or over the Mac worker queue).
type TranscriptRequest struct {
	Target         string   `json:"target,omitempty"`
	SessionID      string   `json:"session_id,omitempty"`
	Harness        string   `json:"harness,omitempty"`
	FullRawID      string   `json:"full_raw_id,omitempty"`
	CWD            string   `json:"cwd,omitempty"`
	TranscriptPath string   `json:"transcript_path,omitempty"`
	LastN          int      `json:"last_n,omitempty"`
	Offset         int      `json:"offset,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	Roles          []string `json:"roles,omitempty"`
	MaxChars       int      `json:"max_chars,omitempty"`
	FinalOnly      bool     `json:"final_only,omitempty"`
}

// TranscriptResult is returned by full agent transcript fetches.
type TranscriptResult struct {
	SessionID      string     `json:"session_id"`
	Device         string     `json:"device"`
	Harness        string     `json:"harness"`
	Name           string     `json:"name,omitempty"`
	TranscriptPath string     `json:"transcript_path,omitempty"`
	TotalItems     int        `json:"total_items"`
	Offset         int        `json:"offset"`
	ReturnedItems  int        `json:"returned_items"`
	Truncated      bool       `json:"truncated"`
	Source         string     `json:"source"`
	Warning        string     `json:"warning,omitempty"`
	Items          []TailItem `json:"items"`
}

func filterTranscriptRoles(all []TailItem, roles []string) []TailItem {
	if len(roles) == 0 {
		return all
	}
	allowed := make([]string, 0, len(roles))
	for _, r := range roles {
		if clean := strings.ToLower(strings.TrimSpace(r)); clean != "" {
			allowed = append(allowed, clean)
		}
	}
	if len(allowed) == 0 {
		return all
	}
	out := make([]TailItem, 0, len(all))
	for _, it := range all {
		if slices.Contains(allowed, strings.ToLower(it.Role)) {
			out = append(out, it)
		}
	}
	return out
}

func selectFinalAssistantItem(items []TailItem) []TailItem {
	for _, it := range slices.Backward(items) {
		if it.Role == "assistant" && strings.TrimSpace(it.Text) != "" {
			return []TailItem{it}
		}
	}
	return []TailItem{}
}

func applyTranscriptCharBudget(window []TailItem, maxChars int) ([]TailItem, bool) {
	if maxChars <= 0 {
		maxChars = DefaultTranscriptMaxChars
	}
	maxChars = max(min(maxChars, MaxTranscriptMaxChars), 1000)

	out := make([]TailItem, 0, len(window))
	used := 0
	for _, it := range window {
		runes := []rune(it.Text)
		if used+len(runes) <= maxChars {
			out = append(out, it)
			used += len(runes)
			continue
		}
		rem := maxChars - used
		if len(out) == 0 || rem >= 200 {
			out = append(out, TailItem{
				Role: it.Role,
				Text: TruncateRunes(it.Text, max(rem, 1)),
			})
		}
		return out, true
	}
	return out, false
}

// SliceTranscriptItems filters, slices, and applies the character budget to transcript items.
func SliceTranscriptItems(all []TailItem, req TranscriptRequest) (items []TailItem, total, offset int, truncated bool) {
	filtered := filterTranscriptRoles(all, req.Roles)
	if req.FinalOnly {
		filtered = selectFinalAssistantItem(filtered)
	}

	total = len(filtered)
	start := 0
	end := total
	if req.LastN > 0 && req.LastN < total {
		start = total - req.LastN
	} else if req.Offset > 0 {
		start = min(req.Offset, total)
	}
	if req.Limit > 0 && start+req.Limit < end {
		end = start + req.Limit
	}
	offset = start
	out, budgetClipped := applyTranscriptCharBudget(filtered[start:end], req.MaxChars)
	return out, total, offset, end < total || budgetClipped
}
