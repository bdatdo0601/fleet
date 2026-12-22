package slackerplugin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderSlackAttachmentsBlocksAndDeduplication(t *testing.T) {
	t.Parallel()

	t.Run("datadog attachment with empty text", func(t *testing.T) {
		msg := SlackMessage{
			Text: "",
			Attachments: []SlackAttachment{
				{
					Color:     "#a30200",
					Title:     "[Triggered on {env:prod}] Iron Fillet webapp request latency high",
					TitleLink: "https://app.datadoghq.com/monitors/266474127?from_ts=1797920487000",
					Text:      "p95:iron_fillet.webapp.user_request.duration{*} reached 301.0s (threshold > 20s)",
					Fallback:  "Triggered: Iron Fillet webapp request latency high",
					Fields: []SlackAttachmentField{
						{Title: "Monitor", Value: "266474127", Short: true},
						{Title: "Priority", Value: "P3", Short: true},
					},
					Footer: "Datadog",
				},
			},
		}
		got := msg.RenderedText()
		for _, want := range []string{
			"[Triggered on {env:prod}] Iron Fillet webapp request latency high (https://app.datadoghq.com/monitors/266474127?from_ts=1797920487000)",
			"p95:iron_fillet.webapp.user_request.duration{*} reached 301.0s (threshold > 20s)",
			"Monitor: 266474127",
			"Priority: P3",
			"Datadog",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in rendered text:\n%s", want, got)
			}
		}
		if strings.Contains(got, "Triggered: Iron Fillet") {
			t.Fatalf("expected fallback omitted when structured fields exist, got:\n%s", got)
		}
	})

	t.Run("attachment fallback used when structured fields empty", func(t *testing.T) {
		msg := SlackMessage{
			Attachments: []SlackAttachment{{Fallback: "Legacy webhook summary"}},
		}
		if got := msg.RenderedText(); got != "Legacy webhook summary" {
			t.Fatalf("got %q, want legacy fallback", got)
		}
	})

	t.Run("block kit header section context actions and rich_text", func(t *testing.T) {
		raw := `{
			"type": "message",
			"text": "Alert triggered",
			"blocks": [
				{"type": "header", "text": {"type": "plain_text", "text": "Alert triggered"}},
				{
					"type": "section",
					"text": {"type": "mrkdwn", "text": "Service *webapp* latency exceeded threshold"},
					"fields": [
						{"type": "mrkdwn", "text": "*Env:* prod"},
						{"type": "mrkdwn", "text": "*Region:* us-east1"}
					],
					"accessory": {"type": "button", "text": {"type": "plain_text", "text": "Open Runbook"}, "url": "https://runbooks.example/latency"}
				},
				{
					"type": "rich_text",
					"elements": [
						{
							"type": "rich_text_section",
							"elements": [
								{"type": "text", "text": "Ping "},
								{"type": "user", "user_id": "UOWNER"},
								{"type": "text", "text": " in "},
								{"type": "channel", "channel_id": "C07UMK1HTMJ"},
								{"type": "text", "text": " "},
								{"type": "link", "url": "https://app.datadoghq.com/monitors/266474127", "text": "Monitor 266474127"}
							]
						}
					]
				},
				{
					"type": "actions",
					"elements": [
						{"type": "button", "text": {"type": "plain_text", "text": "Mute"}},
						{"type": "button", "text": {"type": "plain_text", "text": "View Monitor"}, "url": "https://app.datadoghq.com/monitors/266474127"}
					]
				},
				{
					"type": "context",
					"elements": [
						{"type": "mrkdwn", "text": "Triggered at 06:36Z"}
					]
				}
			]
		}`
		var msg SlackMessage
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			t.Fatalf("unmarshal Block Kit message: %v", err)
		}
		got := msg.RenderedText()
		for _, want := range []string{
			"Alert triggered",
			"Service *webapp* latency exceeded threshold",
			"*Env:* prod",
			"Open Runbook (https://runbooks.example/latency)",
			"Ping <@UOWNER> in <#C07UMK1HTMJ> Monitor 266474127 (https://app.datadoghq.com/monitors/266474127)",
			"View Monitor (https://app.datadoghq.com/monitors/266474127)",
			"Triggered at 06:36Z",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in rendered blocks:\n%s", want, got)
			}
		}
		if strings.Count(got, "Alert triggered") != 1 {
			t.Fatalf("expected deduplicated header without duplicating top-level text:\n%s", got)
		}
		if strings.Contains(got, "Mute") {
			t.Fatalf("expected non-URL action button omitted:\n%s", got)
		}
	})

	t.Run("duplicate rich_text block does not repeat plain text", func(t *testing.T) {
		raw := `{
			"type": "message",
			"text": "Deploy finished cleanly",
			"blocks": [
				{
					"type": "rich_text",
					"elements": [
						{"type": "rich_text_section", "elements": [{"type": "text", "text": "Deploy finished cleanly"}]}
					]
				}
			]
		}`
		var msg SlackMessage
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			t.Fatal(err)
		}
		if got := msg.RenderedText(); got != "Deploy finished cleanly" {
			t.Fatalf("expected single copy of text, got %q", got)
		}
	})
}

func TestDatadogAlertsInReadMessagesReactionSpawnAndSocketEvents(t *testing.T) {
	t.Parallel()
	datadogMsg := map[string]any{
		"type":   "message",
		"user":   "U0927A0RZQB",
		"bot_id": "B092DD",
		"text":   "",
		"ts":     "1797921516.290489",
		"attachments": []map[string]any{
			{
				"color":      "#a30200",
				"title":      "[Triggered] Iron Fillet webapp request latency high",
				"title_link": "https://app.datadoghq.com/monitors/266474127",
				"text":       "p95 reached 301.0s; notify <@UOWNER> in <#C07UMK1HTMJ>",
				"fields": []map[string]any{
					{"title": "Priority", "value": "P3", "short": true},
				},
			},
		},
		"reactions": []map[string]any{
			{"name": "sus", "count": 1, "users": []string{"UOWNER"}},
		},
	}

	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/conversations.history"), strings.HasPrefix(r.URL.Path, "/conversations.replies"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": []any{datadogMsg}})
		case strings.HasPrefix(r.URL.Path, "/search.messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": map[string]any{
					"matches": []map[string]any{
						{
							"channel":     map[string]any{"id": "C07UMK1HTMJ", "name": "agent-alerts"},
							"user":        "U0927A0RZQB",
							"ts":          "1797921516.290489",
							"text":        "",
							"attachments": datadogMsg["attachments"],
						},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.info"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"channel": map[string]any{"id": "C07UMK1HTMJ", "name": "agent-alerts"},
			})
		case strings.HasPrefix(r.URL.Path, "/users.info"):
			uid := r.URL.Query().Get("user")
			disp := "Datadog"
			uname := "datadog"
			isBot := true
			if uid == "UOWNER" {
				disp = "dat"
				uname = "dat"
				isBot = false
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"id": uid, "name": uname, "is_bot": isBot, "profile": map[string]any{"display_name": disp}},
			})
		case strings.HasPrefix(r.URL.Path, "/chat.getPermalink"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"permalink": "https://purplefish-ai.slack.com/archives/C07UMK1HTMJ/p1797921516290489",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer slackSrv.Close()

	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.UpsertAccount(AccountMeta{
		ID:               "purplefish",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		AuthorizedUser:   "dat",
		BotUserID:        "UFLEETBOT",
		BotUser:          "Fleet Assistant",
		TeamID:           "T07L5TY4R7B",
		TeamName:         "Purplefish",
		TeamURL:          "https://purplefish-ai.slack.com",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChannel(ChannelMapping{
		Account:        "purplefish",
		ChannelID:      "C07UMK1HTMJ",
		ChannelName:    "agent-alerts",
		Enabled:        true,
		Devices:        []string{"mbpppf2"},
		Harness:        "agy",
		Policy:         "auto",
		RepoPath:       "~/workspace/iron-fillet",
		AllowAgentRead: true,
		AllowAgentSend: true,
	}); err != nil {
		t.Fatal(err)
	}

	tokens := map[string]AccountTokens{
		"purplefish": {AccountID: "purplefish", AppToken: "xapp-pf", UserToken: "xoxp-pf"},
	}
	client := &SlackClient{BaseURL: slackSrv.URL}
	hub := NewListenerHub(st, client, tokens, nil, nil, 0)
	srv := NewPluginServer(st, client, hub, "1.0.0")

	// 1. mcp__slacker__read_messages (concise + query filter + full) returns Datadog attachment body and link.
	readResp := callMCPJSON(t, srv.Handler(), "mbpppf2", "managed", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"account": "purplefish", "channel": "C07UMK1HTMJ", "query": "266474127"},
	})
	if readResp["result"].(map[string]any)["isError"] == true {
		t.Fatalf("read_messages failed: %+v", readResp)
	}
	readRes := readResp["result"].(map[string]any)
	readTxt := readRes["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{
		"Datadog",
		"[Triggered] Iron Fillet webapp request latency high (https://app.datadoghq.com/monitors/266474127)",
		"p95 reached 301.0s; notify @dat in #agent-alerts",
		"Priority: P3",
	} {
		if !strings.Contains(readTxt, want) {
			t.Fatalf("expected %q in concise read_messages output, got:\n%s", want, readTxt)
		}
	}
	sc := readRes["structuredContent"].(map[string]any)
	msg0 := sc["messages"].([]any)[0].(map[string]any)
	if atts, ok := msg0["slack_attachments"].([]any); !ok || len(atts) != 1 {
		t.Fatalf("expected structured slack_attachments in read_messages, got %+v", msg0)
	}

	// 2. search mode also renders attachment text.
	searchResp := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"account": "purplefish", "query": "latency"},
	})
	searchTxt := searchResp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(searchTxt, "https://app.datadoghq.com/monitors/266474127") {
		t.Fatalf("expected Datadog link in search output, got:\n%s", searchTxt)
	}

	rt := AccountRuntime{
		ID:               "purplefish",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		AuthorizedUser:   "dat",
		BotUserID:        "UFLEETBOT",
		BotUser:          "Fleet Assistant",
		TeamID:           "T07L5TY4R7B",
		TeamName:         "Purplefish",
		TeamURL:          "https://purplefish-ai.slack.com",
		Tokens:           tokens["purplefish"],
	}

	// 3. Reaction spawn embeds the full Datadog alert body and resolved mentions once in the task prompt.
	rawReact, _ := json.Marshal(map[string]any{
		"event_id": "EvReactDD",
		"team_id":  "T07L5TY4R7B",
		"event": map[string]any{
			"type":     "reaction_added",
			"user":     "UOWNER",
			"reaction": "sus",
			"item":     map[string]any{"type": "message", "channel": "C07UMK1HTMJ", "ts": "1797921516.290489"},
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawReact}); !ack || err != nil {
		t.Fatalf("reaction spawn failed: ack=%v err=%v", ack, err)
	}

	// 4. Socket Mode bot alert in mapped #agent-alerts emits slack.message event with full text and is_bot=true.
	rawBotAlert, _ := json.Marshal(map[string]any{
		"event_id": "EvBotAlert1",
		"team_id":  "T07L5TY4R7B",
		"event": map[string]any{
			"type":         "message",
			"channel":      "C07UMK1HTMJ",
			"channel_type": "channel",
			"user":         "U0927A0RZQB",
			"bot_id":       "B092DD",
			"ts":           "1797921516.290489",
			"text":         "",
			"attachments":  datadogMsg["attachments"],
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawBotAlert}); !ack || err != nil {
		t.Fatalf("mapped bot alert failed: ack=%v err=%v", ack, err)
	}

	// 5. Legacy subtype=bot_message (empty user, username set) in mapped channel is also ingested.
	rawLegacyBot, _ := json.Marshal(map[string]any{
		"event_id": "EvBotAlert2",
		"team_id":  "T07L5TY4R7B",
		"event": map[string]any{
			"type":         "message",
			"subtype":      "bot_message",
			"channel":      "C07UMK1HTMJ",
			"channel_type": "channel",
			"username":     "Datadog Webhook",
			"bot_id":       "B092HOOK",
			"ts":           "1797921520.000100",
			"text":         "",
			"attachments":  []map[string]any{{"title": "Recovered monitor 266474127"}},
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawLegacyBot}); !ack || err != nil {
		t.Fatalf("legacy bot_message failed: ack=%v err=%v", ack, err)
	}

	// 6. Bot message in unmapped DM and our own Fleet Assistant bot in mapped channel must remain ignored.
	rawBotDM, _ := json.Marshal(map[string]any{
		"event_id": "EvBotDM",
		"team_id":  "T07L5TY4R7B",
		"event": map[string]any{
			"type":         "message",
			"channel":      "D999BOT",
			"channel_type": "im",
			"user":         "U0927A0RZQB",
			"bot_id":       "B092DD",
			"ts":           "1797921530.000100",
			"text":         "Unmapped bot DM noise",
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawBotDM}); !ack || err != nil {
		t.Fatalf("unmapped bot DM failed: ack=%v err=%v", ack, err)
	}
	rawSelfBot, _ := json.Marshal(map[string]any{
		"event_id": "EvSelfBot",
		"team_id":  "T07L5TY4R7B",
		"event": map[string]any{
			"type":         "message",
			"channel":      "C07UMK1HTMJ",
			"channel_type": "channel",
			"user":         "UFLEETBOT",
			"bot_id":       "BFLEET",
			"ts":           "1797921540.000100",
			"text":         "Fleet Assistant echo",
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawSelfBot}); !ack || err != nil {
		t.Fatalf("self bot message failed: ack=%v err=%v", ack, err)
	}

	evs, err := st.ListEventsAfter(0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("expected 3 events (1 spawn + 2 mapped bot alerts), got %d: %+v", len(evs), evs)
	}

	spawnPrompt, _ := evs[0].Event.Payload["prompt"].(string)
	if strings.Contains(spawnPrompt, "Inspect this Slack message and handle the request.") {
		t.Fatalf("expected spawn prompt to contain alert body instead of empty fallback:\n%s", spawnPrompt)
	}
	if !strings.Contains(spawnPrompt, "https://app.datadoghq.com/monitors/266474127") ||
		!strings.Contains(spawnPrompt, "notify @dat in #agent-alerts") ||
		strings.Count(spawnPrompt, "Iron Fillet webapp request latency high") != 1 {
		t.Fatalf("unexpected reaction spawn prompt:\n%s", spawnPrompt)
	}

	alertEv := evs[1].Event
	conv1, _ := alertEv.Payload["conversation"].(map[string]any)
	if alertEv.Type != "slack.mention" || alertEv.Actor != "Datadog" || conv1["is_bot"] != true ||
		!strings.Contains(alertEv.Summary, "Iron Fillet webapp request latency high") ||
		!strings.Contains(strArg(alertEv.Payload, "text"), "https://app.datadoghq.com/monitors/266474127") {
		t.Fatalf("unexpected mapped bot alert event: %+v", alertEv)
	}

	legacyEv := evs[2].Event
	conv2, _ := legacyEv.Payload["conversation"].(map[string]any)
	if legacyEv.Type != "slack.message" || legacyEv.Actor != "Datadog Webhook" || conv2["is_bot"] != true ||
		!strings.Contains(legacyEv.Summary, "Recovered monitor 266474127") {
		t.Fatalf("unexpected legacy bot_message event: %+v", legacyEv)
	}
}
