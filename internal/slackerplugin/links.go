package slackerplugin

import (
	"cmp"
	"net/url"
	"regexp"
	"strings"
)

var (
	slackTSRE      = regexp.MustCompile(`^\d+\.\d+$`)
	slackTeamIDRE  = regexp.MustCompile(`^[TE][A-Z0-9]{2,}$`)
	slackChanRefRE = regexp.MustCompile(`^<#([CGD][A-Z0-9]+)(?:\|([^>]+))?>$`)
)

// SlackRef holds parsed fields from a Slack channel ID, #channel-name, @username,
// mrkdwn channel mention, or Slack channel/message/thread URL.
type SlackRef struct {
	Raw           string
	WorkspaceHost string
	TeamID        string
	ChannelID     string
	ChannelName   string
	UserMention   string
	MessageTS     string
	ThreadTS      string
}

// NormalizeTeamURL trims whitespace and trailing slashes from a Slack workspace URL.
func NormalizeTeamURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	return strings.TrimRight(u, "/")
}

// ChannelURL returns the canonical Slack web URL for channelID on meta, or "" if unknown.
func ChannelURL(meta AccountMeta, channelID string) string {
	cid := strings.TrimSpace(channelID)
	if cid == "" {
		return ""
	}
	if u := NormalizeTeamURL(meta.TeamURL); u != "" {
		return u + "/archives/" + cid
	}
	if tid := strings.TrimSpace(meta.TeamID); tid != "" {
		return "https://app.slack.com/client/" + tid + "/" + cid
	}
	return ""
}

// MessagePermalink builds a Slack message or thread reply URL from workspace metadata,
// falling back to ChannelURL when TeamURL or msgTS is unavailable.
func MessagePermalink(meta AccountMeta, channelID, msgTS, threadTS string) string {
	cid := strings.TrimSpace(channelID)
	if cid == "" {
		return ""
	}
	ts := strings.TrimSpace(msgTS)
	if u := NormalizeTeamURL(meta.TeamURL); u != "" && ts != "" {
		p := u + "/archives/" + cid + "/p" + strings.ReplaceAll(ts, ".", "")
		th := strings.TrimSpace(threadTS)
		if th != "" && th != ts {
			p += "?thread_ts=" + url.QueryEscape(th) + "&cid=" + url.QueryEscape(cid)
		}
		return p
	}
	return ChannelURL(meta, cid)
}

// FormatChannelDisplay renders a human-friendly Slack channel or DM label.
func FormatChannelDisplay(name, channelType, channelID string) string {
	clean := strings.TrimSpace(name)
	ct := strings.ToLower(strings.TrimSpace(channelType))
	if ct == "im" {
		if clean != "" {
			return "@" + strings.TrimPrefix(clean, "@")
		}
		return cmp.Or(strings.TrimSpace(channelID), "DM")
	}
	if clean != "" {
		return "#" + strings.TrimPrefix(clean, "#")
	}
	return strings.TrimSpace(channelID)
}

func parseSlackPermalinkTS(tok string) string {
	clean := strings.TrimSpace(tok)
	if clean == "" {
		return ""
	}
	if slackTSRE.MatchString(clean) {
		return clean
	}
	if len(clean) > 1 && (clean[0] == 'p' || clean[0] == 'P') {
		digits := clean[1:]
		if len(digits) > 6 && isAllDigits(digits) {
			return digits[:len(digits)-6] + "." + digits[len(digits)-6:]
		}
	}
	return ""
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func unwrapSlackAngleURL(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>' {
		inner := s[1 : len(s)-1]
		if target, _, ok := strings.Cut(inner, "|"); ok {
			inner = target
		}
		if strings.HasPrefix(inner, "https://") || strings.HasPrefix(inner, "http://") {
			return strings.TrimSpace(inner)
		}
	}
	return s
}

// ParseSlackRef parses a Slack channel ID, #channel-name, @username, mrkdwn channel mention,
// or Slack channel/message/thread URL into structured components.
func ParseSlackRef(raw string) SlackRef {
	clean := unwrapSlackAngleURL(raw)
	ref := SlackRef{Raw: strings.TrimSpace(raw)}
	if clean == "" {
		return ref
	}

	if m := slackChanRefRE.FindStringSubmatch(clean); len(m) > 0 {
		ref.ChannelID = m[1]
		if len(m) > 2 {
			ref.ChannelName = strings.TrimPrefix(strings.TrimSpace(m[2]), "#")
		}
		return ref
	}

	if strings.HasPrefix(clean, "https://") || strings.HasPrefix(clean, "http://") {
		if parsed, ok := parseSlackHTTPURL(clean); ok {
			parsed.Raw = ref.Raw
			return parsed
		}
	}

	if slackChannelIDRE.MatchString(clean) {
		ref.ChannelID = clean
		return ref
	}
	if after, ok := strings.CutPrefix(clean, "@"); ok {
		ref.UserMention = strings.TrimSpace(after)
		return ref
	}
	ref.ChannelName = strings.TrimSpace(strings.TrimPrefix(clean, "#"))
	return ref
}

func parseSlackHTTPURL(rawURL string) (SlackRef, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return SlackRef{}, false
	}
	host := strings.ToLower(u.Hostname())
	if host != "app.slack.com" && !strings.HasSuffix(host, ".slack.com") {
		return SlackRef{}, false
	}
	ref := SlackRef{WorkspaceHost: host}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	q := u.Query()
	if th := strings.TrimSpace(q.Get("thread_ts")); slackTSRE.MatchString(th) {
		ref.ThreadTS = th
	}
	if cid := strings.TrimSpace(q.Get("cid")); slackPathChannelIDRE.MatchString(cid) {
		ref.ChannelID = cid
	}

	switch {
	case len(segs) >= 2 && segs[0] == "archives":
		return parseSlackArchivesPath(ref, segs)
	case len(segs) >= 3 && segs[0] == "client":
		return parseSlackClientPath(ref, segs)
	default:
		return SlackRef{}, false
	}
}

func parseSlackArchivesPath(ref SlackRef, segs []string) (SlackRef, bool) {
	if slackPathChannelIDRE.MatchString(segs[1]) {
		ref.ChannelID = segs[1]
	}
	if len(segs) >= 3 {
		if ts := parseSlackPermalinkTS(segs[2]); ts != "" {
			ref.MessageTS = ts
		}
	}
	return ref, ref.ChannelID != ""
}

func parseSlackClientPath(ref SlackRef, segs []string) (SlackRef, bool) {
	if slackTeamIDRE.MatchString(segs[1]) {
		ref.TeamID = segs[1]
	}
	if slackPathChannelIDRE.MatchString(segs[2]) {
		ref.ChannelID = segs[2]
	}
	if len(segs) >= 5 && segs[3] == "thread" {
		if _, after, ok := strings.Cut(segs[4], "-"); ok && slackTSRE.MatchString(after) {
			ref.ThreadTS = after
		}
	} else if len(segs) >= 4 {
		if ts := parseSlackPermalinkTS(segs[3]); ts != "" {
			ref.MessageTS = ts
		}
	}
	return ref, ref.ChannelID != ""
}
