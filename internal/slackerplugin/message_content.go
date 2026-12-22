package slackerplugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// SlackFlexText unmarshals either a JSON string or a Slack text object `{"type":"...","text":"..."}`.
type SlackFlexText string

// UnmarshalJSON decodes either a plain string or a Slack Block Kit text object.
func (t *SlackFlexText) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*t = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*t = SlackFlexText(s)
		return nil
	}
	var obj struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		*t = SlackFlexText(obj.Text)
		return nil
	}
	*t = ""
	return nil
}

// SlackBotProfile holds lightweight bot identity metadata attached to Slack app messages.
type SlackBotProfile struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
	AppID string `json:"app_id,omitempty"`
}

// SlackAttachmentField represents a key/value field inside a Slack message attachment.
type SlackAttachmentField struct {
	Title string `json:"title,omitempty"`
	Value string `json:"value,omitempty"`
	Short bool   `json:"short,omitempty"`
}

// SlackAttachment represents one entry in a Slack message's `attachments` array
// (used by Datadog, PagerDuty, incoming webhooks, and link unfurls).
type SlackAttachment struct {
	AuthorName string                 `json:"author_name,omitempty"`
	Pretext    string                 `json:"pretext,omitempty"`
	Title      string                 `json:"title,omitempty"`
	TitleLink  string                 `json:"title_link,omitempty"`
	Text       string                 `json:"text,omitempty"`
	Fallback   string                 `json:"fallback,omitempty"`
	Footer     string                 `json:"footer,omitempty"`
	Color      string                 `json:"color,omitempty"`
	Fields     []SlackAttachmentField `json:"fields,omitempty"`
	Blocks     []SlackBlock           `json:"blocks,omitempty"`
}

// SlackTextObject represents a Block Kit plain_text or mrkdwn text object.
type SlackTextObject struct {
	Type string `json:"type,omitempty"`
	Text string `json:"text,omitempty"`
}

// SlackBlockElement represents an element inside context, actions, accessory, or rich_text blocks.
type SlackBlockElement struct {
	Type      string              `json:"type,omitempty"`
	Text      SlackFlexText       `json:"text,omitempty"`
	URL       string              `json:"url,omitempty"`
	UserID    string              `json:"user_id,omitempty"`
	ChannelID string              `json:"channel_id,omitempty"`
	Name      string              `json:"name,omitempty"`
	Range     string              `json:"range,omitempty"`
	Elements  []SlackBlockElement `json:"elements,omitempty"`
}

// SlackBlock represents a top-level or attachment-embedded Slack Block Kit block.
type SlackBlock struct {
	Type      string              `json:"type,omitempty"`
	Text      *SlackTextObject    `json:"text,omitempty"`
	Title     *SlackTextObject    `json:"title,omitempty"`
	AltText   string              `json:"alt_text,omitempty"`
	Fields    []SlackTextObject   `json:"fields,omitempty"`
	Elements  []SlackBlockElement `json:"elements,omitempty"`
	Accessory *SlackBlockElement  `json:"accessory,omitempty"`
}

// RenderedText returns the combined readable text from a SlackMessage's text, blocks, and attachments.
func (m SlackMessage) RenderedText() string {
	return renderSlackParts(m.Text, m.Blocks, m.Attachments)
}

func renderSlackParts(text string, blocks []SlackBlock, attachments []SlackAttachment) string {
	combined := strings.TrimSpace(text)
	if blocksText := renderSlackBlocks(blocks); blocksText != "" {
		combined = mergeSlackTextParts(combined, blocksText)
	}
	if attachText := renderSlackAttachments(attachments); attachText != "" {
		combined = mergeSlackTextParts(combined, attachText)
	}
	return strings.TrimSpace(combined)
}

func normalizeSlackCompare(s string) string {
	repl := strings.NewReplacer("*", "", "_", "", "`", "", "~", "")
	return strings.ToLower(strings.Join(strings.Fields(repl.Replace(s)), " "))
}

func mergeSlackTextParts(base, extra string) string {
	base = strings.TrimSpace(base)
	extra = strings.TrimSpace(extra)
	if base == "" {
		return extra
	}
	if extra == "" {
		return base
	}
	normBase := normalizeSlackCompare(base)
	normExtra := normalizeSlackCompare(extra)
	if normBase == "" {
		return extra
	}
	if normExtra == "" || normBase == normExtra || strings.Contains(normBase, normExtra) {
		return base
	}
	if strings.Contains(normExtra, normBase) {
		return extra
	}
	return base + "\n" + extra
}

func renderSlackBlocks(blocks []SlackBlock) string {
	var parts []string
	for _, b := range blocks {
		if rendered := renderSlackBlock(b); rendered != "" {
			parts = append(parts, rendered)
		}
	}
	return strings.Join(parts, "\n")
}

func renderSlackBlock(b SlackBlock) string {
	var parts []string
	if b.Text != nil {
		if t := strings.TrimSpace(b.Text.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if b.Title != nil {
		if t := strings.TrimSpace(b.Title.Text); t != "" {
			parts = append(parts, t)
		}
	} else if b.Type == "image" {
		if t := strings.TrimSpace(b.AltText); t != "" {
			parts = append(parts, t)
		}
	}
	for _, f := range b.Fields {
		if t := strings.TrimSpace(f.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if len(b.Elements) > 0 {
		switch b.Type {
		case "rich_text":
			for _, el := range b.Elements {
				if rendered := renderSlackElement(el); rendered != "" {
					parts = append(parts, rendered)
				}
			}
		case "context", "actions":
			var inline []string
			for _, el := range b.Elements {
				if rendered := renderSlackElement(el); rendered != "" {
					inline = append(inline, rendered)
				}
			}
			if len(inline) > 0 {
				parts = append(parts, strings.Join(inline, " | "))
			}
		default:
			for _, el := range b.Elements {
				if rendered := renderSlackElement(el); rendered != "" {
					parts = append(parts, rendered)
				}
			}
		}
	}
	if b.Accessory != nil {
		if acc := renderSlackElement(*b.Accessory); acc != "" {
			parts = append(parts, acc)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func renderSlackElement(el SlackBlockElement) string {
	switch el.Type {
	case "text":
		return string(el.Text)
	case "link":
		return formatSlackLabelURL(string(el.Text), el.URL, true)
	case "button":
		return formatSlackLabelURL(string(el.Text), el.URL, false)
	case "user", "channel", "broadcast", "emoji":
		return renderSlackTokenElement(el)
	case "rich_text_section", "rich_text_quote", "rich_text_preformatted":
		return renderSlackInlineElements(el.Elements)
	case "rich_text_list":
		return renderSlackListElements(el.Elements)
	case "mrkdwn", "plain_text":
		return strings.TrimSpace(string(el.Text))
	default:
		return renderSlackFallbackElement(el)
	}
}

func formatSlackLabelURL(rawLabel, rawURL string, fallbackLabel bool) string {
	label := strings.TrimSpace(rawLabel)
	u := strings.TrimSpace(rawURL)
	if u == "" {
		if fallbackLabel {
			return label
		}
		return ""
	}
	if label != "" && label != u && !strings.Contains(label, u) {
		return fmt.Sprintf("%s (%s)", label, u)
	}
	return u
}

func renderSlackTokenElement(el SlackBlockElement) string {
	switch el.Type {
	case "user":
		if id := strings.TrimSpace(el.UserID); id != "" {
			return "<@" + id + ">"
		}
	case "channel":
		if id := strings.TrimSpace(el.ChannelID); id != "" {
			return "<#" + id + ">"
		}
	case "broadcast":
		if rng := strings.TrimSpace(el.Range); rng != "" {
			return "<!" + rng + ">"
		}
	case "emoji":
		if name := strings.TrimSpace(el.Name); name != "" {
			return ":" + name + ":"
		}
	}
	return ""
}

func renderSlackInlineElements(els []SlackBlockElement) string {
	var b strings.Builder
	for _, child := range els {
		b.WriteString(renderSlackElement(child))
	}
	return strings.TrimSpace(b.String())
}

func renderSlackListElements(els []SlackBlockElement) string {
	var lines []string
	for _, child := range els {
		if line := strings.TrimSpace(renderSlackElement(child)); line != "" {
			lines = append(lines, "- "+line)
		}
	}
	return strings.Join(lines, "\n")
}

func renderSlackFallbackElement(el SlackBlockElement) string {
	if len(el.Elements) == 0 {
		return strings.TrimSpace(string(el.Text))
	}
	var parts []string
	for _, child := range el.Elements {
		if s := strings.TrimSpace(renderSlackElement(child)); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func renderSlackAttachments(attachments []SlackAttachment) string {
	var parts []string
	for _, a := range attachments {
		if rendered := renderSlackAttachment(a); rendered != "" {
			parts = append(parts, rendered)
		}
	}
	return strings.Join(parts, "\n\n")
}

func renderSlackAttachment(a SlackAttachment) string {
	var lines []string
	if pre := strings.TrimSpace(a.Pretext); pre != "" {
		lines = append(lines, pre)
	}
	title := strings.TrimSpace(a.Title)
	titleLink := strings.TrimSpace(a.TitleLink)
	switch {
	case title != "" && titleLink != "" && !strings.Contains(title, titleLink):
		lines = append(lines, fmt.Sprintf("%s (%s)", title, titleLink))
	case title != "":
		lines = append(lines, title)
	case titleLink != "":
		lines = append(lines, titleLink)
	}
	if txt := strings.TrimSpace(a.Text); txt != "" {
		lines = append(lines, txt)
	}
	for _, f := range a.Fields {
		ft := strings.TrimSpace(f.Title)
		fv := strings.TrimSpace(f.Value)
		switch {
		case ft != "" && fv != "":
			lines = append(lines, ft+": "+fv)
		case ft != "":
			lines = append(lines, ft)
		case fv != "":
			lines = append(lines, fv)
		}
	}
	joined := strings.Join(lines, "\n")
	if bText := renderSlackBlocks(a.Blocks); bText != "" {
		joined = mergeSlackTextParts(joined, bText)
	}
	if joined == "" {
		if author := strings.TrimSpace(a.AuthorName); author != "" {
			joined = author
		}
		if fb := strings.TrimSpace(a.Fallback); fb != "" {
			joined = mergeSlackTextParts(joined, fb)
		}
	}
	if footer := strings.TrimSpace(a.Footer); footer != "" && !hasMatchingLine(joined, footer) {
		if joined == "" {
			joined = footer
		} else {
			joined += "\n" + footer
		}
	}
	return strings.TrimSpace(joined)
}

func hasMatchingLine(text, candidate string) bool {
	want := normalizeSlackCompare(candidate)
	if want == "" {
		return true
	}
	for line := range strings.SplitSeq(text, "\n") {
		if normalizeSlackCompare(line) == want {
			return true
		}
	}
	return false
}
