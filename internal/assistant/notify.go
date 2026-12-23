package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
)

// NotificationField represents one compact metadata field on an outbound alert.
type NotificationField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

// Notification describes an outbound alert emitted by the assistant.
type Notification struct {
	Category   string              `json:"category,omitempty"` // approval, delegation, briefing, alert, turn, outbox
	ChannelID  string              `json:"channel_id,omitempty"`
	TopicID    string              `json:"topic_id,omitempty"`
	MessageID  int64               `json:"message_id,omitempty"`
	ApprovalID string              `json:"approval_id,omitempty"`
	OutboxID   int64               `json:"outbox_id,omitempty"`
	Tag        string              `json:"tag,omitempty"`
	Priority   string              `json:"priority,omitempty"` // low, normal, urgent
	Title      string              `json:"title"`
	Summary    string              `json:"summary"`
	DeepLink   string              `json:"deep_link,omitempty"`
	Silent     bool                `json:"silent,omitempty"`
	Fields     []NotificationField `json:"fields,omitempty"`
}

// Notifier dispatches outbound alerts to a delivery sink (e.g. Web Push).
type Notifier interface {
	Send(ctx context.Context, n Notification) error
}

func priorityRank(p string) int {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "low":
		return 0
	case "urgent":
		return 2
	default:
		return 1
	}
}

func priorityMeetsMin(priority, minPriority string) bool {
	return priorityRank(priority) >= priorityRank(minPriority)
}

func buildFleetDeepLink(baseURL, channelID string) string {
	base := strings.TrimRight(cmp.Or(strings.TrimSpace(baseURL), "http://10.213.0.1:7443"), "/")
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	return base + "/#chat/" + url.PathEscape(ch)
}

func buildFleetMessageDeepLink(baseURL, channelID, topicID string, msgID int64) string {
	link := buildFleetDeepLink(baseURL, channelID)
	q := url.Values{}
	if msgID > 0 {
		q.Set("msg", fmt.Sprint(msgID))
	} else if tid := strings.TrimSpace(topicID); tid != "" {
		q.Set("topic", tid)
	}
	if len(q) == 0 {
		return link
	}
	return link + "?" + q.Encode()
}

func buildFleetRelativeDeepLink(channelID, topicID string, msgID int64) string {
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	link := "/#chat/" + url.PathEscape(ch)
	q := url.Values{}
	if msgID > 0 {
		q.Set("msg", fmt.Sprint(msgID))
	} else if tid := strings.TrimSpace(topicID); tid != "" {
		q.Set("topic", tid)
	}
	if len(q) == 0 {
		return link
	}
	return link + "?" + q.Encode()
}
