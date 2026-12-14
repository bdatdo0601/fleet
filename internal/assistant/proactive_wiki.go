package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"
)

const (
	maxPromptWikiIndexBytes        = 4096
	proactiveTurnWikiLimit         = 5
	proactiveTurnWikiBudgetBytes   = 1800
	proactiveTurnWikiSnippetMax    = 240
	proactiveTurnWikiSearchTimeout = 800 * time.Millisecond
)

func formatPromptWikiIndex(raw string) string {
	if !NonEmptyBody(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	const truncNote = "\n... [truncated; use vault_read(\"wiki/index.md\") or vault_search(path_prefix=\"wiki/\")]"
	if len(trimmed) > maxPromptWikiIndexBytes {
		trimmed = strings.TrimSpace(truncateUTF8Bytes(trimmed, maxPromptWikiIndexBytes)) + truncNote
	}
	return "## Wiki Index (wiki/index.md)\n" + trimmed + "\n\n"
}

func buildVaultMemPrefix(v *Vault) string {
	if v == nil {
		return ""
	}
	reflections, _ := v.ReadFile("_agent/memory/REFLECTIONS.md")
	observations, _ := v.ReadFile("_agent/memory/OBSERVATIONS.md")
	wikiIndex, _ := v.ReadFile("wiki/index.md")
	var memPrefix strings.Builder
	if reflections != "" {
		memPrefix.WriteString("## Reflections\n" + reflections + "\n\n")
	}
	if observations != "" {
		memPrefix.WriteString("## Observations\n" + observations + "\n\n")
	}
	if wikiSection := formatPromptWikiIndex(wikiIndex); wikiSection != "" {
		memPrefix.WriteString(wikiSection)
	}
	return memPrefix.String()
}

func isWikiMetaFile(relPath string) bool {
	low := strings.ToLower(strings.Trim(strings.TrimSpace(relPath), "/"))
	return low == "wiki/index.md" || low == "wiki/log.md" || low == "auto/index.md"
}

func (e *Engine) appendTurnContextHints(ctx context.Context, txt, rawUserText string) string {
	if memBlock := e.buildTurnMemoryBlock(ctx, rawUserText); memBlock != "" {
		txt += "\n" + memBlock
	}
	if wikiBlock := e.buildTurnWikiBlock(ctx, rawUserText); wikiBlock != "" {
		txt += "\n" + wikiBlock
	}
	return txt
}

func (e *Engine) buildTurnWikiBlock(ctx context.Context, userText string) string {
	if e == nil || ctx == nil || ctx.Err() != nil {
		return ""
	}
	query := extractMemorySearchQuery(userText)
	if query == "" {
		return ""
	}
	wikiCtx, cancel := context.WithTimeout(ctx, proactiveTurnWikiSearchTimeout)
	defer cancel()

	hits := e.SearchFederatedWikis(wikiCtx, query, nil, "", proactiveTurnWikiLimit+2)
	if len(hits) == 0 {
		return ""
	}

	const header = "[Relevant Wiki — ground answers in compiled knowledge; use `vault_read` or `bigboi_vault_read` for full pages]"
	var b strings.Builder
	b.WriteString(header)
	seen := make(map[string]struct{}, len(hits))
	count := 0
	for _, h := range hits {
		if count >= proactiveTurnWikiLimit {
			break
		}
		if isWikiMetaFile(h.Path) {
			continue
		}
		wikiID := cmp.Or(strings.TrimSpace(h.WikiID), primaryAgentWikiID)
		key := wikiID + "\x00" + strings.ToLower(strings.TrimSpace(h.Path))
		if strings.TrimSpace(h.Path) == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		label := wikiID + ": " + h.Path
		if meta := cmp.Or(strings.TrimSpace(h.Heading), strings.TrimSpace(h.Title)); meta != "" {
			label += " (" + meta + ")"
		}
		snippet := strings.Join(strings.Fields(h.Snippet), " ")
		if snippet == "" {
			continue
		}
		prefix := "\n- [" + label + "]: "
		remaining := proactiveTurnWikiBudgetBytes - b.Len() - len(prefix)
		if remaining <= 24 {
			break
		}
		maxSnip := min(remaining, proactiveTurnWikiSnippetMax)
		snippet = truncateUTF8Bytes(snippet, maxSnip)
		if snippet == "" {
			continue
		}
		line := prefix + snippet
		if b.Len()+len(line) > proactiveTurnWikiBudgetBytes {
			break
		}
		b.WriteString(line)
		count++
	}
	if count == 0 {
		return ""
	}
	return b.String()
}
