package mcpinstall

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var tomlHooksRE = regexp.MustCompile(`^\s*hooks\s*=`)

func scanTOMLOutsideQuotes(s string, onUnquoted func(i int, ch byte) bool) bool {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch ch {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		default:
			if onUnquoted(i, ch) {
				return true
			}
		}
	}
	return !inDouble && !inSingle
}

func stripTOMLComment(line string) string {
	cut := len(line)
	scanTOMLOutsideQuotes(line, func(i int, ch byte) bool {
		if ch == '#' {
			cut = i
			return true
		}
		return false
	})
	return line[:cut]
}

func validTOMLTableBody(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	bad := false
	closed := scanTOMLOutsideQuotes(body, func(_ int, ch byte) bool {
		if ch == '[' || ch == ']' || ch == ',' || ch == '=' {
			bad = true
			return true
		}
		return false
	})
	return closed && !bad
}

func parseTOMLSectionHeader(line string) (string, bool) {
	trimmed := strings.TrimSpace(stripTOMLComment(line))
	if strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]]") && len(trimmed) > 4 {
		if validTOMLTableBody(trimmed[2 : len(trimmed)-2]) {
			return trimmed, true
		}
		return "", false
	}
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") && !strings.HasPrefix(trimmed, "[[") && len(trimmed) > 2 {
		if validTOMLTableBody(trimmed[1 : len(trimmed)-1]) {
			return trimmed, true
		}
	}
	return "", false
}

func stripTOMLSection(lines []string, header string) []string {
	var cleaned []string
	skipping := false
	for _, line := range lines {
		if hdr, isHdr := parseTOMLSectionHeader(line); isHdr {
			if hdr == header {
				skipping = true
				continue
			}
			skipping = false
		}
		if !skipping {
			cleaned = append(cleaned, line)
		}
	}
	return cleaned
}

func ensureCodexFeaturesHook(lines []string) []string {
	featIdx := slices.IndexFunc(lines, func(ln string) bool {
		hdr, ok := parseTOMLSectionHeader(ln)
		return ok && hdr == "[features]"
	})
	if featIdx < 0 {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		return append(lines, "[features]", "hooks = true")
	}
	endIdx := len(lines)
	for i := featIdx + 1; i < len(lines); i++ {
		if _, ok := parseTOMLSectionHeader(lines[i]); ok {
			endIdx = i
			break
		}
	}
	for i := featIdx + 1; i < endIdx; i++ {
		if tomlHooksRE.MatchString(lines[i]) {
			lines[i] = "hooks = true"
			return lines
		}
	}
	return slices.Insert(lines, featIdx+1, "hooks = true")
}

func updateCodexTOML(raw, cmdBin string, remove bool) string {
	var lines []string
	if raw != "" {
		clean := strings.TrimSuffix(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		if clean != "" || strings.Contains(raw, "\n") {
			lines = strings.Split(clean, "\n")
		}
	}
	cleaned := stripTOMLSection(lines, "[mcp_servers.fleet]")
	if remove {
		for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
			cleaned = cleaned[:len(cleaned)-1]
		}
		if len(cleaned) == 0 {
			return ""
		}
		return strings.Join(cleaned, "\n") + "\n"
	}

	cleaned = ensureCodexFeaturesHook(cleaned)
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	if len(cleaned) > 0 {
		cleaned = append(cleaned, "")
	}
	cleaned = append(cleaned,
		"[mcp_servers.fleet]",
		"command = "+strconv.Quote(cmdBin),
		`args = ["mcp", "bridge", "--harness", "codex"]`,
	)
	return strings.Join(cleaned, "\n") + "\n"
}

func hasCodexFleetMCP(raw string) bool {
	clean := strings.ReplaceAll(raw, "\r\n", "\n")
	inFleet := false
	hasBridge := false
	for line := range strings.SplitSeq(clean, "\n") {
		if hdr, ok := parseTOMLSectionHeader(line); ok {
			inFleet = hdr == "[mcp_servers.fleet]"
			continue
		}
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" {
			continue
		}
		if inFleet && strings.Contains(trimmed, "bridge") {
			hasBridge = true
		}
	}
	return hasBridge
}

func codexHooksEnabled(raw string) bool {
	clean := strings.ReplaceAll(raw, "\r\n", "\n")
	inFeatures := false
	for line := range strings.SplitSeq(clean, "\n") {
		if hdr, ok := parseTOMLSectionHeader(line); ok {
			inFeatures = hdr == "[features]"
			continue
		}
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" || !inFeatures {
			continue
		}
		if k, v, ok := strings.Cut(trimmed, "="); ok {
			if strings.TrimSpace(k) == "hooks" && strings.TrimSpace(v) == "true" {
				return true
			}
		}
	}
	return false
}
