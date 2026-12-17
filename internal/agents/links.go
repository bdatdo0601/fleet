package agents

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const maxSessionExternalLinks = 5

var (
	ghPRIssueTextRE = regexp.MustCompile(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(pull|issues)/(\d+)\b`)
	glMRTextRE      = regexp.MustCompile(`https://gitlab\.com/([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+)/-/merge_requests/(\d+)\b`)
)

// NormalizeGitRemoteWebURL converts SSH or HTTPS git remote URLs (without leaking credentials)
// into a canonical https://<host>/<owner>/<repo> URL, or returns "" if unsupported.
func NormalizeGitRemoteWebURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return ""
	}
	var host, cleanPath string
	if !strings.Contains(trimmed, "://") {
		atIdx := strings.Index(trimmed, "@")
		colonIdx := strings.Index(trimmed, ":")
		if atIdx <= 0 || colonIdx <= atIdx+1 {
			return ""
		}
		if slashIdx := strings.Index(trimmed, "/"); slashIdx >= 0 && slashIdx < colonIdx {
			return ""
		}
		host = strings.TrimSpace(trimmed[atIdx+1 : colonIdx])
		cleanPath = trimmed[colonIdx+1:]
	} else {
		u, err := url.Parse(trimmed)
		if err != nil {
			return ""
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			host = u.Host
		case "ssh":
			host = u.Hostname()
			if port := u.Port(); port != "" && port != "22" {
				host = host + ":" + port
			}
		default:
			return ""
		}
		cleanPath = u.Path
	}

	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	cleanPath = strings.Trim(cleanPath, "/")
	cleanPath = strings.TrimSuffix(cleanPath, ".git")
	cleanPath = strings.Trim(cleanPath, "/")
	if cleanPath == "" || !strings.Contains(cleanPath, "/") {
		return ""
	}
	return events.SanitizeExternalWebURL("https://" + host + "/" + cleanPath)
}

func escapeGitBranchPath(branch string) string {
	parts := strings.Split(strings.TrimSpace(branch), "/")
	escaped := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		escaped = append(escaped, url.PathEscape(part))
	}
	return strings.Join(escaped, "/")
}

// ExtractPRLinksFromText extracts unique GitHub PR/issue and GitLab MR URLs from freeform text.
func ExtractPRLinksFromText(text string) []events.EventLink {
	clean := strings.TrimSpace(text)
	if clean == "" {
		return nil
	}
	out := make([]events.EventLink, 0, 4)
	for _, m := range ghPRIssueTextRE.FindAllStringSubmatch(clean, 8) {
		if len(m) != 4 {
			continue
		}
		noun := "PR"
		if m[2] == "issues" {
			noun = "Issue"
		}
		out = append(out, events.EventLink{
			Rel:      "related",
			Provider: "github",
			Label:    fmt.Sprintf("%s #%s", noun, m[3]),
			URL:      m[0],
		})
	}
	for _, m := range glMRTextRE.FindAllStringSubmatch(clean, 4) {
		if len(m) != 3 {
			continue
		}
		out = append(out, events.EventLink{
			Rel:      "related",
			Provider: "web",
			Label:    fmt.Sprintf("MR !%s", m[2]),
			URL:      m[0],
		})
	}
	return events.MergeLinks(maxSessionExternalLinks, out)
}

// BuildSessionDerivedLinks constructs repository, active branch, and PR/issue links for a session.
func BuildSessionDerivedLinks(gitRemoteURL, branch string, digest *TurnDigest) []events.EventLink {
	var links []events.EventLink
	if webRepo := NormalizeGitRemoteWebURL(gitRemoteURL); webRepo != "" {
		prov := events.InferProviderFromURL(webRepo, nil)
		u, err := url.Parse(webRepo)
		repoLabel := ""
		host := ""
		if err == nil {
			host = strings.ToLower(u.Hostname())
			repoLabel = strings.Trim(u.Path, "/")
		}
		cleanBranch := strings.TrimSpace(branch)
		if cleanBranch != "" && cleanBranch != "HEAD" && cleanBranch != "main" && cleanBranch != "master" {
			if escaped := escapeGitBranchPath(cleanBranch); escaped != "" {
				var branchURL string
				switch host {
				case "github.com":
					branchURL = webRepo + "/tree/" + escaped
				case "gitlab.com":
					branchURL = webRepo + "/-/tree/" + escaped
				}
				if branchURL != "" {
					branchLabel := cleanBranch
					if repoName := repoLabel; repoName != "" {
						if _, tail, ok := strings.Cut(repoName, "/"); ok && tail != "" {
							branchLabel = tail + "@" + cleanBranch
						}
					}
					links = append(links, events.EventLink{
						Rel:      "web",
						Provider: prov,
						Label:    TruncateRunes(branchLabel, 40),
						URL:      branchURL,
					})
				}
			}
		}
		links = append(links, events.EventLink{
			Rel:      "web",
			Provider: prov,
			Label:    TruncateRunes(cmp.Or(repoLabel, events.InferLinkLabel(prov, webRepo)), 40),
			URL:      webRepo,
		})
	}
	if digest != nil {
		links = append(links, ExtractPRLinksFromText(digest.UserPrompt+"\n"+digest.FinalAssistant)...)
	}
	return events.MergeLinks(maxSessionExternalLinks, links)
}

func unmarshalSessionExternalLinksJSON(raw string) []events.EventLink {
	clean := strings.TrimSpace(raw)
	if clean == "" || clean == "[]" || clean == "null" {
		return nil
	}
	var links []events.EventLink
	if err := json.Unmarshal([]byte(clean), &links); err != nil {
		return nil
	}
	return events.MergeLinks(maxSessionExternalLinks, links)
}

func marshalSessionExternalLinksJSON(links []events.EventLink) string {
	norm := events.MergeLinks(maxSessionExternalLinks, links)
	if len(norm) == 0 {
		return "[]"
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// AddSessionLinks merges and persists spawn- or tool-originated external links on a session row.
func (h *Hub) AddSessionLinks(sessionID string, links []events.EventLink) (Session, error) {
	if h == nil {
		return Session{}, ErrHubClosed
	}
	norm := events.MergeLinks(maxSessionExternalLinks, links)
	if len(norm) == 0 {
		return h.GetSession(sessionID)
	}
	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return Session{}, err
	}
	row, err := h.resolveSessionRowLocked(sessionID)
	if err != nil {
		return Session{}, err
	}
	merged := events.MergeLinks(maxSessionExternalLinks, norm, unmarshalSessionExternalLinksJSON(row.externalLinksJSON))
	mergedJSON := marshalSessionExternalLinksJSON(merged)
	nowISO := registry.NowISO()
	if _, err := h.db.Exec(
		`UPDATE sessions SET external_links_json = ?, updated_at = ? WHERE session_id = ?`,
		mergedJSON, nowISO, row.sessionID,
	); err != nil {
		return Session{}, err
	}
	updated, err := scanSessionRow(h.db.QueryRow("SELECT "+sessionCols+" FROM sessions WHERE session_id = ?", row.sessionID))
	if err != nil {
		return Session{}, err
	}
	if updated == nil {
		return Session{}, newAgentErr("session not found", 404)
	}
	return rowToSessionForDevice(updated, time.Now().UTC().Truncate(time.Second), online[updated.device]), nil
}
