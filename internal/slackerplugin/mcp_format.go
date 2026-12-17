package slackerplugin

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/mcpfmt"
)

func mcpErrorResult(id any, msg string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": msg}},
		},
	}
}

func formatSlackerMCPResult(toolName string, args map[string]any, res any) map[string]any {
	if strings.EqualFold(strArg(args, "detail"), "full") {
		return mcpfmt.ToolResult(marshalSlackerCompact(res), res)
	}
	switch toolName {
	case "read_messages":
		switch r := res.(type) {
		case ReadMessagesResult:
			return mcpfmt.ToolResult(formatReadMessagesConcise(r), r)
		case *ReadMessagesResult:
			if r != nil {
				return mcpfmt.ToolResult(formatReadMessagesConcise(*r), r)
			}
		}
	case "list_channels":
		if m, ok := res.(map[string]any); ok {
			return mcpfmt.ToolResult(formatListChannelsConcise(m), m)
		}
	case "resolve_identities":
		return mcpfmt.ToolResult(marshalSlackerCompact(res), res)
	}
	return mcpfmt.ToolResult(marshalSlackerCompact(res), nil)
}

func marshalSlackerCompact(res any) string {
	compact, err := mcpfmt.MarshalCompact(res)
	if err != nil {
		b, _ := json.Marshal(res)
		return string(b)
	}
	return compact
}

func formatReadMessagesConcise(r ReadMessagesResult) string {
	var header []string
	if r.Account != "" {
		header = append(header, "account="+r.Account)
	}
	switch {
	case r.ChannelName != "" && r.ChannelID != "":
		header = append(header, fmt.Sprintf("channel=%s (%s)", FormatChannelDisplay(r.ChannelName, r.ChannelType, r.ChannelID), r.ChannelID))
	case r.ChannelID != "":
		header = append(header, "channel="+r.ChannelID)
	case r.ChannelName != "":
		header = append(header, "channel="+FormatChannelDisplay(r.ChannelName, r.ChannelType, ""))
	}
	if r.ChannelURL != "" {
		header = append(header, "link="+r.ChannelURL)
	}
	if r.ThreadTS != "" {
		header = append(header, "thread="+r.ThreadTS)
	}
	if r.Mode != "" {
		header = append(header, "mode="+r.Mode)
	}
	header = append(header, "count="+strconv.Itoa(len(r.Messages)))

	lines := make([]string, 0, len(r.Messages)+1)
	lines = append(lines, strings.Join(header, " "))
	for _, msg := range r.Messages {
		author := cmp.Or(msg.AuthorName, msg.User, "unknown")
		text := strings.Join(strings.Fields(msg.Text), " ")
		line := fmt.Sprintf("%s | %s | %s", msg.TS, author, text)
		if r.ChannelID == "" && (msg.ChannelName != "" || msg.ChannelID != "") {
			chDisp := FormatChannelDisplay(msg.ChannelName, "", msg.ChannelID)
			line = fmt.Sprintf("%s | %s | %s | %s", msg.TS, chDisp, author, text)
		}
		if msg.ThreadTS != "" && msg.ThreadTS != msg.TS {
			if msg.ReplyCount > 0 {
				line += fmt.Sprintf(" [thread=%s replies=%d]", msg.ThreadTS, msg.ReplyCount)
			} else {
				line += fmt.Sprintf(" [thread=%s]", msg.ThreadTS)
			}
		} else if msg.ReplyCount > 0 {
			line += fmt.Sprintf(" [replies=%d]", msg.ReplyCount)
		}
		line += formatFileEvidence(msg.Files)
		if len(msg.Reactions) > 0 {
			rx := make([]string, 0, len(msg.Reactions))
			for _, r := range msg.Reactions {
				rx = append(rx, fmt.Sprintf("%sx%d", r.Name, r.Count))
			}
			line += " [reactions: " + strings.Join(rx, ",") + "]"
		}
		if msg.Permalink != "" && (r.ChannelID == "" || r.Mode == "search") {
			line += " " + msg.Permalink
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func formatListChannelsConcise(m map[string]any) string {
	mapped, _ := m["mapped_channels"].([]ChannelMapping)
	workspace, _ := m["channels"].([]SlackChannelInfo)

	var lines []string
	lines = append(lines, fmt.Sprintf("mapped=%d", len(mapped)))
	for _, ch := range mapped {
		name := strings.TrimPrefix(cmp.Or(ch.ChannelName, ch.ChannelID), "#")
		line := fmt.Sprintf("#%s (%s)", name, ch.ChannelID)
		if ch.Account != "" {
			line += " account=" + ch.Account
		}
		if ch.Harness != "" {
			line += " harness=" + ch.Harness
		}
		if len(ch.Devices) > 0 {
			line += " devices=" + strings.Join(ch.Devices, ",")
		} else if ch.Device != "" {
			line += " devices=" + ch.Device
		}
		if !ch.Enabled {
			line += " enabled=false"
		}
		if ch.ChannelURL != "" {
			line += " " + ch.ChannelURL
		}
		lines = append(lines, line)
	}
	if len(workspace) > 0 {
		acct, _ := m["account"].(string)
		lines = append(lines, fmt.Sprintf("workspace=%d account=%s", len(workspace), cmp.Or(acct, "default")))
		for _, ch := range workspace {
			vis := "public"
			if ch.IsPrivate {
				vis = "private"
			}
			line := fmt.Sprintf("#%s (%s) %s", strings.TrimPrefix(ch.Name, "#"), ch.ID, vis)
			if ch.ChannelURL != "" {
				line += " " + ch.ChannelURL
			}
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func formatFileEvidence(files []fileReference) string {
	var line strings.Builder
	for _, file := range files {
		fmt.Fprintf(&line, " [file=%s %s]", file.ID, file.Name)
		if file.Text != "" {
			line.WriteString(" [OCR: " + file.Text + "]")
		}
	}
	return line.String()
}
