package assistant

import (
	"cmp"
	"path"
	"regexp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
)

var wikilinkRe = regexp.MustCompile(`\[\[([^\]|#]+)(?:#[^\]|]+)?(?:\|[^\]]+)?\]\]`)

func normalizeWikiLinkTarget(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	t = strings.TrimPrefix(t, "./")
	t = strings.TrimPrefix(t, "/")
	if !strings.HasSuffix(strings.ToLower(t), ".md") {
		t += ".md"
	}
	if !strings.HasPrefix(strings.ToLower(t), "wiki/") && !strings.HasPrefix(strings.ToLower(t), "raw/") {
		t = path.Join("wiki", t)
	}
	return path.Clean(t)
}

func parseWikiFrontmatter(content string, p *memory.WikiResourceParams) string {
	if !strings.HasPrefix(content, "---\n") && !strings.HasPrefix(content, "---\r\n") {
		return content
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(content, "---\r\n"), "---\n")
	fm, after, ok := strings.Cut(rest, "\n---")
	if !ok {
		return content
	}
	for line := range strings.SplitSeq(fm, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, found := strings.Cut(trimmed, ":")
		if !found {
			continue
		}
		applyWikiFrontmatterKV(p, strings.ToLower(strings.TrimSpace(k)), strings.Trim(strings.TrimSpace(v), `"'`))
	}
	return strings.TrimSpace(after)
}

func applyWikiFrontmatterKV(p *memory.WikiResourceParams, k, v string) {
	switch k {
	case "title":
		p.Title = v
	case "summary", "description":
		p.Summary = v
	case "sources":
		inner := strings.Trim(strings.TrimSpace(v), "[]")
		for part := range strings.SplitSeq(inner, ",") {
			if s := strings.Trim(strings.TrimSpace(part), `"'`); s != "" {
				p.Sources = append(p.Sources, s)
			}
		}
	}
}

func extractWikiTitleAndLead(body string, currentTitle string) (string, string) {
	title := currentTitle
	var firstPara strings.Builder
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if firstPara.Len() > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(trimmed, "# ") && title == "" {
			title = strings.TrimSpace(trimmed[2:])
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if firstPara.Len() > 0 {
			firstPara.WriteByte(' ')
		}
		firstPara.WriteString(trimmed)
		if firstPara.Len() >= 220 {
			break
		}
	}
	return title, firstPara.String()
}

func parseWikiPageMetadata(relPath, content string) memory.WikiResourceParams {
	p := memory.WikiResourceParams{
		WikiID:  primaryAgentWikiID,
		RelPath: relPath,
	}
	body := parseWikiFrontmatter(content, &p)
	title, lead := extractWikiTitleAndLead(body, p.Title)
	p.Title = cmp.Or(title, memory.WikiResourceKey(relPath))
	if p.Summary == "" {
		p.Summary = memory.DeriveSummary(lead, p.Title)
	}

	seenLinks := map[string]bool{}
	for _, m := range wikilinkRe.FindAllStringSubmatch(content, -1) {
		if len(m) < 2 {
			continue
		}
		norm := normalizeWikiLinkTarget(m[1])
		if norm == "" || norm == relPath || seenLinks[norm] {
			continue
		}
		seenLinks[norm] = true
		p.Links = append(p.Links, norm)
	}
	return p
}

func isSyncableWikiMarkdown(relPath string) bool {
	low := strings.ToLower(strings.Trim(strings.TrimSpace(relPath), "/"))
	if !strings.HasPrefix(low, "wiki/") || !strings.HasSuffix(low, ".md") {
		return false
	}
	return !isWikiMetaFile(low)
}

func (e *Engine) syncWikiResourceToMemory(relPath, content, sourceMtime string) {
	if e == nil || e.deps == nil || !isSyncableWikiMarkdown(relPath) {
		return
	}
	v2, ok := e.deps.(MemoryV2Deps)
	if !ok {
		return
	}
	params := parseWikiPageMetadata(relPath, content)
	params.SourceMtime = cmp.Or(strings.TrimSpace(sourceMtime), "")
	_, _ = v2.MemorySyncWikiResource(params)
}

func (e *Engine) archiveMissingWikiResourcesInMemory(seenPaths map[string]struct{}) {
	if e == nil || e.deps == nil {
		return
	}
	v2, ok := e.deps.(MemoryV2Deps)
	if !ok {
		return
	}
	present := make(map[string]bool, len(seenPaths))
	for rel := range seenPaths {
		if isSyncableWikiMarkdown(rel) {
			if k := memory.WikiResourceKey(rel); k != "" {
				present[k] = true
			}
		}
	}
	_, _ = v2.MemoryArchiveMissingWikiResources(primaryAgentWikiID, present)
}
