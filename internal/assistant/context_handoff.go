package assistant

import (
	"fmt"
	"slices"
	"strings"
)

func lastAssistantModel(tail []Message) string {
	for _, t := range slices.Backward(tail) {
		if t.Role == "assistant" && strings.TrimSpace(t.Model) != "" {
			return strings.TrimSpace(t.Model)
		}
	}
	return ""
}

func buildModelHandoffBlock(prevModel, nextModel string, comp *TopicCompaction) string {
	prev := strings.TrimSpace(prevModel)
	next := strings.TrimSpace(nextModel)
	if prev == "" || next == "" || strings.EqualFold(prev, next) {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Model Handoff: %s -> %s]\n", prev, next)
	b.WriteString("You are continuing an existing topic previously handled by another model. Preserve verified facts, IDs, and prior user instructions.\n")
	if comp != nil && strings.TrimSpace(comp.SummaryMarkdown) != "" {
		b.WriteString("Active compaction summary:\n")
		b.WriteString(strings.TrimSpace(comp.SummaryMarkdown))
		b.WriteByte('\n')
		if len(comp.OpenLoops) > 0 {
			b.WriteString("Open loops:\n")
			for _, loop := range comp.OpenLoops {
				b.WriteString("- " + strings.TrimSpace(loop) + "\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func formatAdoptedCompactionBlock(comp *TopicCompaction) string {
	if comp == nil || strings.TrimSpace(comp.SummaryMarkdown) == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Compacted earlier conversation through fleet://topic/%s/msg/%d]\n", comp.TopicID, comp.ThroughMsgID)
	b.WriteString(strings.TrimSpace(comp.SummaryMarkdown))
	if len(comp.OpenLoops) > 0 {
		b.WriteString("\nOpen loops:\n")
		for _, loop := range comp.OpenLoops {
			b.WriteString("- " + strings.TrimSpace(loop) + "\n")
		}
	}
	if len(comp.KeyArtifacts) > 0 {
		b.WriteString("\nKey artifacts:\n")
		for _, art := range comp.KeyArtifacts {
			b.WriteString("- " + strings.TrimSpace(art) + "\n")
		}
	}
	b.WriteString("\nUse `topic_recall(mode=\"context\", topic_id=\"" + comp.TopicID + "\", anchor_msg_id=...)` to inspect verbatim messages before this cut.")
	return b.String()
}

func injectCompactionAndHandoffMsgs(msgs []ChatMessage, adopted *TopicCompaction, prevModel, nextModel string) []ChatMessage {
	if len(msgs) == 0 {
		return msgs
	}
	var injected []ChatMessage
	if block := formatAdoptedCompactionBlock(adopted); block != "" {
		injected = append(injected, ChatMessage{Role: "system", Content: block})
	}
	if handoff := buildModelHandoffBlock(prevModel, nextModel, adopted); handoff != "" {
		injected = append(injected, ChatMessage{Role: "system", Content: handoff})
	}
	if len(injected) == 0 {
		return msgs
	}
	out := make([]ChatMessage, 0, len(msgs)+len(injected))
	out = append(out, msgs[0])
	out = append(out, injected...)
	out = append(out, msgs[1:]...)
	return out
}
