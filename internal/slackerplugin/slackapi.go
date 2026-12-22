package slackerplugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultSlackBaseURL is the Slack Web API base URL.
const DefaultSlackBaseURL = "https://slack.com/api"

// SlackClient calls Slack Web API endpoints using user, bot, or app-level tokens.
type SlackClient struct {
	BaseURL    string
	HTTPClient *http.Client
}

// AuthTestResult holds the identity returned by Slack's `auth.test`.
type AuthTestResult struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	UserID string `json:"user_id"`
	User   string `json:"user"`
	TeamID string `json:"team_id"`
	Team   string `json:"team"`
	URL    string `json:"url"`
}

// SlackReaction represents an emoji reaction summary attached to a Slack message.
type SlackReaction struct {
	Name      string   `json:"name"`
	Count     int      `json:"count"`
	Users     []string `json:"users,omitempty"`
	UserNames []string `json:"user_names,omitempty"`
}

// SlackMessage represents one message from conversations.history or conversations.replies.
type SlackMessage struct {
	Files       []slackFile       `json:"files,omitempty"`
	Attachments []SlackAttachment `json:"attachments,omitempty"`
	Blocks      []SlackBlock      `json:"blocks,omitempty"`
	Type        string            `json:"type"`
	Subtype     string            `json:"subtype,omitempty"`
	User        string            `json:"user"`
	Username    string            `json:"username,omitempty"`
	BotID       string            `json:"bot_id,omitempty"`
	BotProfile  *SlackBotProfile  `json:"bot_profile,omitempty"`
	Text        string            `json:"text"`
	TS          string            `json:"ts"`
	ThreadTS    string            `json:"thread_ts,omitempty"`
	Reactions   []SlackReaction   `json:"reactions,omitempty"`
	ReplyCount  int               `json:"reply_count,omitempty"`
	LatestReply string            `json:"latest_reply,omitempty"`
}

// FetchedMessage holds the exact reacted Slack message along with optional thread parent context.
type FetchedMessage struct {
	ChannelID   string
	ChannelName string
	Message     SlackMessage
	Parent      *SlackMessage
	AuthorName  string
	Permalink   string
}

// ReactionEvent represents a normalized Slack `reaction_added` event.
type ReactionEvent struct {
	EventID   string
	User      string
	Reaction  string
	ChannelID string
	MessageTS string
}

// SlackChannelInfo summarizes one Slack channel returned by users.conversations.
type SlackChannelInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsPrivate  bool   `json:"is_private"`
	ChannelURL string `json:"channel_url,omitempty"`
}

// EnrichedMessage represents a Slack message returned to agents for context gathering.
type EnrichedMessage struct {
	Files            []fileReference   `json:"attachments,omitempty"`
	SlackAttachments []SlackAttachment `json:"slack_attachments,omitempty"`
	ChannelID        string            `json:"channel_id,omitempty"`
	ChannelName      string            `json:"channel_name,omitempty"`
	User             string            `json:"user,omitempty"`
	AuthorName       string            `json:"author_name,omitempty"`
	TS               string            `json:"ts"`
	ThreadTS         string            `json:"thread_ts,omitempty"`
	Text             string            `json:"text"`
	Permalink        string            `json:"permalink,omitempty"`
	Reactions        []SlackReaction   `json:"reactions,omitempty"`
	ReplyCount       int               `json:"reply_count,omitempty"`
	LatestReply      string            `json:"latest_reply,omitempty"`
}

// ReadMessagesOpts configures SlackClient.ReadMessages.
type ReadMessagesOpts struct {
	ExtractTS string
	Account   AccountRuntime
	Resolver  *IdentityResolver
	ChannelID string
	ThreadTS  string
	Query     string
	Oldest    string
	Latest    string
	Limit     int
}

// ReadMessagesResult holds messages read from channel history, thread replies, or search.
type ReadMessagesResult struct {
	Account     string            `json:"account"`
	ChannelID   string            `json:"channel_id,omitempty"`
	ChannelName string            `json:"channel_name,omitempty"`
	ChannelType string            `json:"channel_type,omitempty"`
	ChannelURL  string            `json:"channel_url,omitempty"`
	ThreadTS    string            `json:"thread_ts,omitempty"`
	LastRead    string            `json:"last_read,omitempty"`
	Mode        string            `json:"mode"`
	Messages    []EnrichedMessage `json:"messages"`
}

// PostedMessage describes the Slack message created by PostMessage.
type PostedMessage struct {
	OK          bool   `json:"ok"`
	Account     string `json:"account,omitempty"`
	Channel     string `json:"channel"`
	ChannelName string `json:"channel_name,omitempty"`
	ChannelURL  string `json:"channel_url,omitempty"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts,omitempty"`
	Permalink   string `json:"permalink,omitempty"`
}

func (c *SlackClient) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (c *SlackClient) apiBase() string {
	base := ""
	if c != nil {
		base = c.BaseURL
	}
	return strings.TrimRight(cmp.Or(base, DefaultSlackBaseURL), "/")
}

func (c *SlackClient) doAPI(ctx context.Context, method, path, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.apiBase()+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return c.execSlackReq(req, path, out)
}

func (c *SlackClient) doJSONPost(ctx context.Context, path, token string, payload any, out any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase()+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	return c.execSlackReq(req, path, out)
}

func (c *SlackClient) execSlackReq(req *http.Request, path string, out any) error {
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("slack API %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("slack API %s invalid JSON: %w", path, err)
	}
	if !env.OK {
		return fmt.Errorf("slack API %s error: %s", path, cmp.Or(env.Error, "unknown"))
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

// AuthTest validates a user/bot OAuth token via `auth.test`.
func (c *SlackClient) AuthTest(ctx context.Context, token string) (AuthTestResult, error) {
	var res AuthTestResult
	err := c.doAPI(ctx, http.MethodPost, "/auth.test", token, &res)
	return res, err
}

// OpenSocketURL exchanges a Slack app-level token (`xapp-...`) for a Socket Mode WebSocket URL.
func (c *SlackClient) OpenSocketURL(ctx context.Context, appToken string) (string, error) {
	var res struct {
		URL string `json:"url"`
	}
	if err := c.doAPI(ctx, http.MethodPost, "/apps.connections.open", appToken, &res); err != nil {
		return "", err
	}
	if res.URL == "" {
		return "", fmt.Errorf("slack apps.connections.open returned empty url")
	}
	return res.URL, nil
}

// PostMessage posts a message (or thread reply when threadTS != "") via `chat.postMessage`.
func (c *SlackClient) PostMessage(ctx context.Context, token, channelID, text, threadTS string) (PostedMessage, error) {
	if strings.TrimSpace(channelID) == "" {
		return PostedMessage{}, newSlackerErr("channel is required", 400)
	}
	if strings.TrimSpace(text) == "" {
		return PostedMessage{}, newSlackerErr("text is required", 400)
	}
	payload := map[string]any{
		"channel": channelID,
		"text":    text,
	}
	if strings.TrimSpace(threadTS) != "" {
		payload["thread_ts"] = strings.TrimSpace(threadTS)
	}
	var res struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
		Message struct {
			ThreadTS string `json:"thread_ts"`
		} `json:"message"`
	}
	if err := c.doJSONPost(ctx, "/chat.postMessage", token, payload, &res); err != nil {
		return PostedMessage{}, err
	}
	ch := cmp.Or(res.Channel, channelID)
	out := PostedMessage{
		OK:       true,
		Channel:  ch,
		TS:       res.TS,
		ThreadTS: cmp.Or(res.Message.ThreadTS, strings.TrimSpace(threadTS)),
	}
	if out.TS != "" {
		out.Permalink = c.fetchPermalink(ctx, token, ch, out.TS)
	}
	return out, nil
}

// AddReaction adds an emoji reaction to a Slack message via `reactions.add`.
func (c *SlackClient) AddReaction(ctx context.Context, token, channelID, messageTS, emoji string) error {
	cleanCh := strings.TrimSpace(channelID)
	cleanTS := strings.TrimSpace(messageTS)
	cleanEmoji := NormalizeEmoji(emoji)
	if cleanCh == "" || cleanTS == "" || cleanEmoji == "" {
		return newSlackerErr("channel, timestamp, and emoji are required", 400)
	}
	payload := map[string]any{
		"channel":   cleanCh,
		"timestamp": cleanTS,
		"name":      cleanEmoji,
	}
	return c.doJSONPost(ctx, "/reactions.add", token, payload, nil)
}

func (c *SlackClient) fetchReadMessagesRaw(ctx context.Context, userToken, chID, threadTS string, opts ReadMessagesOpts, limit int) (mode string, msgs []SlackMessage, err error) {
	q := url.Values{"channel": {chID}, "limit": {strconv.Itoa(limit)}}
	if opts.Oldest != "" {
		q.Set("oldest", opts.Oldest)
	}
	if opts.ExtractTS != "" {
		q.Set("inclusive", "true")
		q.Set("oldest", opts.ExtractTS)
		q.Set("latest", opts.ExtractTS)
	} else if opts.Latest != "" {
		q.Set("latest", opts.Latest)
	}
	var resp struct {
		Messages []SlackMessage `json:"messages"`
	}
	if threadTS != "" {
		q.Set("ts", threadTS)
		err = c.doAPI(ctx, http.MethodGet, "/conversations.replies?"+q.Encode(), userToken, &resp)
		return "thread", resp.Messages, err
	}
	err = c.doAPI(ctx, http.MethodGet, "/conversations.history?"+q.Encode(), userToken, &resp)
	return "history", resp.Messages, err
}

func slackMessageFallbackAuthor(username string, bp *SlackBotProfile) string {
	botName := ""
	if bp != nil {
		botName = bp.Name
	}
	return cmp.Or(strings.TrimSpace(username), strings.TrimSpace(botName))
}

func (c *SlackClient) enrichReadMessage(ctx context.Context, userToken, chID, chName string, m SlackMessage, opts ReadMessagesOpts, userCache map[string]string) EnrichedMessage {
	fallbackAuthor := slackMessageFallbackAuthor(m.Username, m.BotProfile)
	author := ""
	if opts.Resolver != nil {
		author = opts.Resolver.ResolveUserName(ctx, opts.Account, m.User, fallbackAuthor)
	} else {
		author = c.cachedUserName(ctx, userToken, m.User, fallbackAuthor, userCache)
	}
	text := m.RenderedText()
	if opts.Resolver != nil {
		text = opts.Resolver.ResolveTextMentions(ctx, opts.Account, text)
	}
	var reactions []SlackReaction
	if len(m.Reactions) > 0 {
		reactions = make([]SlackReaction, len(m.Reactions))
		for i, rx := range m.Reactions {
			reactions[i] = rx
			if opts.Resolver != nil && len(rx.Users) > 0 {
				names := make([]string, 0, len(rx.Users))
				for _, uid := range rx.Users {
					names = append(names, opts.Resolver.ResolveUserName(ctx, opts.Account, uid, ""))
				}
				reactions[i].UserNames = names
			}
		}
	}
	files := fileReferences(m.Files)
	if opts.ExtractTS != "" && opts.ExtractTS == m.TS && len(files) > 0 {
		c.extractScreenshot(ctx, userToken, m.Files, files)
	}
	return EnrichedMessage{
		Files:            files,
		SlackAttachments: m.Attachments,
		ChannelID:        chID,
		ChannelName:      chName,
		User:             m.User,
		AuthorName:       author,
		TS:               m.TS,
		ThreadTS:         m.ThreadTS,
		Text:             text,
		Permalink:        MessagePermalink(opts.Account.AccountMeta, chID, m.TS, m.ThreadTS),
		Reactions:        reactions,
		ReplyCount:       m.ReplyCount,
		LatestReply:      m.LatestReply,
	}
}

// ReadMessages reads channel history, thread replies, or search results for agent context gathering.
func (c *SlackClient) ReadMessages(ctx context.Context, userToken string, opts ReadMessagesOpts) (ReadMessagesResult, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	chID := strings.TrimSpace(opts.ChannelID)
	threadTS := strings.TrimSpace(opts.ThreadTS)
	query := strings.TrimSpace(opts.Query)

	if chID == "" && query == "" {
		return ReadMessagesResult{}, newSlackerErr("channel or query is required", 400)
	}
	if threadTS != "" && chID == "" {
		return ReadMessagesResult{}, newSlackerErr("channel is required when thread_ts is set", 400)
	}

	if chID == "" {
		return c.searchMessages(ctx, userToken, opts, limit)
	}

	var chName, chType, lastRead string
	if opts.Resolver != nil {
		chInfo := opts.Resolver.ResolveChannel(ctx, opts.Account, chID, "")
		chName = chInfo.Name
		chType = chInfo.ChannelType
	} else {
		chName, lastRead = c.fetchChannelInfo(ctx, userToken, chID)
	}
	res := ReadMessagesResult{
		ChannelID:   chID,
		ChannelName: chName,
		ChannelType: chType,
		ChannelURL:  ChannelURL(opts.Account.AccountMeta, chID),
		ThreadTS:    threadTS,
		LastRead:    lastRead,
	}
	mode, rawMsgs, err := c.fetchReadMessagesRaw(ctx, userToken, chID, threadTS, opts, limit)
	res.Mode = mode
	if err != nil {
		return res, err
	}

	userCache := map[string]string{}
	queryLower := strings.ToLower(query)
	for _, m := range rawMsgs {
		if queryLower != "" && !strings.Contains(strings.ToLower(m.RenderedText()), queryLower) {
			continue
		}
		res.Messages = append(res.Messages, c.enrichReadMessage(ctx, userToken, chID, res.ChannelName, m, opts, userCache))
	}
	if res.Messages == nil {
		res.Messages = []EnrichedMessage{}
	}
	return res, nil
}

func (c *SlackClient) searchMessages(ctx context.Context, userToken string, opts ReadMessagesOpts, limit int) (ReadMessagesResult, error) {
	q := url.Values{
		"query":    {strings.TrimSpace(opts.Query)},
		"count":    {strconv.Itoa(limit)},
		"sort":     {"timestamp"},
		"sort_dir": {"desc"},
	}
	var resp struct {
		Messages struct {
			Matches []struct {
				Channel struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"channel"`
				User        string            `json:"user"`
				Username    string            `json:"username"`
				BotProfile  *SlackBotProfile  `json:"bot_profile,omitempty"`
				TS          string            `json:"ts"`
				ThreadTS    string            `json:"thread_ts"`
				Text        string            `json:"text"`
				Attachments []SlackAttachment `json:"attachments,omitempty"`
				Blocks      []SlackBlock      `json:"blocks,omitempty"`
				Permalink   string            `json:"permalink"`
			} `json:"matches"`
		} `json:"messages"`
	}
	if err := c.doAPI(ctx, http.MethodGet, "/search.messages?"+q.Encode(), userToken, &resp); err != nil {
		return ReadMessagesResult{}, err
	}
	out := ReadMessagesResult{
		Mode:     "search",
		Messages: make([]EnrichedMessage, 0, len(resp.Messages.Matches)),
	}
	for _, m := range resp.Messages.Matches {
		if opts.Resolver != nil && opts.Resolver.store != nil && m.Channel.ID != "" && m.Channel.Name != "" {
			_ = opts.Resolver.store.UpsertSlackChannel(CachedSlackChannel{
				Account:   opts.Account.ID,
				ChannelID: m.Channel.ID,
				Name:      m.Channel.Name,
			})
		}
		fallbackAuthor := slackMessageFallbackAuthor(m.Username, m.BotProfile)
		author := fallbackAuthor
		if opts.Resolver != nil {
			author = opts.Resolver.ResolveUserName(ctx, opts.Account, m.User, fallbackAuthor)
		}
		text := renderSlackParts(m.Text, m.Blocks, m.Attachments)
		if opts.Resolver != nil {
			text = opts.Resolver.ResolveTextMentions(ctx, opts.Account, text)
		}
		out.Messages = append(out.Messages, EnrichedMessage{
			SlackAttachments: m.Attachments,
			ChannelID:        m.Channel.ID,
			ChannelName:      m.Channel.Name,
			User:             m.User,
			AuthorName:       author,
			TS:               m.TS,
			ThreadTS:         m.ThreadTS,
			Text:             text,
			Permalink:        cmp.Or(m.Permalink, MessagePermalink(opts.Account.AccountMeta, m.Channel.ID, m.TS, m.ThreadTS)),
		})
	}
	return out, nil
}

func (c *SlackClient) cachedUserName(ctx context.Context, userToken, userID, fallback string, cache map[string]string) string {
	if userID == "" {
		return fallback
	}
	if v, ok := cache[userID]; ok {
		return v
	}
	name := cmp.Or(c.fetchUserName(ctx, userToken, userID), fallback, userID)
	cache[userID] = name
	return name
}

// FetchMessage fetches the exact message for (channelID, messageTS), checking conversations.history and
// falling back to conversations.replies so thread replies are resolved accurately.
func (c *SlackClient) FetchMessage(ctx context.Context, userToken, channelID, messageTS string) (FetchedMessage, error) {
	out := FetchedMessage{ChannelID: channelID}

	var histResp struct {
		Messages []SlackMessage `json:"messages"`
	}
	hq := url.Values{
		"channel":   {channelID},
		"latest":    {messageTS},
		"oldest":    {messageTS},
		"inclusive": {"true"},
		"limit":     {"5"},
	}
	if err := c.doAPI(ctx, http.MethodGet, "/conversations.history?"+hq.Encode(), userToken, &histResp); err != nil {
		return out, err
	}
	var found *SlackMessage
	for i := range histResp.Messages {
		if histResp.Messages[i].TS == messageTS {
			m := histResp.Messages[i]
			found = &m
			break
		}
	}

	if found == nil {
		var repResp struct {
			Messages []SlackMessage `json:"messages"`
		}
		rq := url.Values{
			"channel": {channelID},
			"ts":      {messageTS},
			"limit":   {"200"},
		}
		if err := c.doAPI(ctx, http.MethodGet, "/conversations.replies?"+rq.Encode(), userToken, &repResp); err != nil {
			return out, err
		}
		for i := range repResp.Messages {
			if repResp.Messages[i].TS == messageTS {
				m := repResp.Messages[i]
				found = &m
				break
			}
		}
		if found == nil {
			return out, fmt.Errorf("slack message %s in %s not found", messageTS, channelID)
		}
		if found.ThreadTS != "" && found.ThreadTS != found.TS {
			for i := range repResp.Messages {
				if repResp.Messages[i].TS == found.ThreadTS {
					p := repResp.Messages[i]
					out.Parent = &p
					break
				}
			}
			if out.Parent == nil {
				out.Parent = c.fetchThreadParent(ctx, userToken, channelID, found.ThreadTS)
			}
		}
	}

	out.Message = *found
	out.Permalink = c.fetchPermalink(ctx, userToken, channelID, messageTS)
	out.ChannelName, _ = c.fetchChannelInfo(ctx, userToken, channelID)
	out.AuthorName = cmp.Or(c.fetchUserName(ctx, userToken, found.User), slackMessageFallbackAuthor(found.Username, found.BotProfile))
	return out, nil
}

func (c *SlackClient) fetchThreadParent(ctx context.Context, userToken, channelID, threadTS string) *SlackMessage {
	var rep struct {
		Messages []SlackMessage `json:"messages"`
	}
	rq := url.Values{"channel": {channelID}, "ts": {threadTS}, "limit": {"5"}}
	if err := c.doAPI(ctx, http.MethodGet, "/conversations.replies?"+rq.Encode(), userToken, &rep); err != nil {
		return nil
	}
	for i := range rep.Messages {
		if rep.Messages[i].TS == threadTS {
			p := rep.Messages[i]
			return &p
		}
	}
	return nil
}

func (c *SlackClient) fetchPermalink(ctx context.Context, userToken, channelID, messageTS string) string {
	var res struct {
		Permalink string `json:"permalink"`
	}
	q := url.Values{"channel": {channelID}, "message_ts": {messageTS}}
	if err := c.doAPI(ctx, http.MethodGet, "/chat.getPermalink?"+q.Encode(), userToken, &res); err != nil {
		return ""
	}
	return res.Permalink
}

// FormatTaskPrompt builds the task prompt delivered to `plugin.action.spawn`.
func FormatTaskPrompt(account string, ev ReactionEvent, msg FetchedMessage, ch ChannelMapping, em EmojiMapping) string {
	var b strings.Builder

	if strings.TrimSpace(ch.PromptTemplate) != "" {
		b.WriteString(strings.TrimSpace(ch.PromptTemplate))
		b.WriteString("\n\n")
	}
	if strings.TrimSpace(em.PromptPrefix) != "" {
		b.WriteString(strings.TrimSpace(em.PromptPrefix))
		b.WriteString("\n\n")
	}

	body := strings.TrimSpace(msg.Message.RenderedText())
	if body == "" {
		body = "Inspect this Slack message and handle the request."
	}
	b.WriteString(body)
	b.WriteString("\n")

	if msg.Parent != nil {
		if parentBody := strings.TrimSpace(msg.Parent.RenderedText()); parentBody != "" {
			b.WriteString("\nThread parent:\n")
			b.WriteString(parentBody)
			b.WriteString("\n")
		}
	}

	b.WriteString("\n---\n")
	b.WriteString("Slack request")
	if author := cmp.Or(msg.AuthorName, msg.Message.User, slackMessageFallbackAuthor(msg.Message.Username, msg.Message.BotProfile)); author != "" {
		fmt.Fprintf(&b, " from %s", author)
	}
	chanName := cmp.Or(msg.ChannelName, ch.ChannelName)
	var meta []string
	if chanName != "" && chanName != ev.ChannelID {
		if strings.HasPrefix(chanName, "@") {
			fmt.Fprintf(&b, " in %s", chanName)
		} else {
			fmt.Fprintf(&b, " in #%s", strings.TrimPrefix(chanName, "#"))
		}
		meta = append(meta, "`"+ev.ChannelID+"`")
	} else {
		fmt.Fprintf(&b, " in channel `%s`", ev.ChannelID)
	}
	if ev.MessageTS != "" {
		meta = append(meta, "ts `"+ev.MessageTS+"`")
	}
	if msg.Message.ThreadTS != "" && msg.Message.ThreadTS != ev.MessageTS {
		meta = append(meta, "thread `"+msg.Message.ThreadTS+"`")
	}
	acct := cmp.Or(account, DefaultAccountID)
	if acct != "" && acct != DefaultAccountID {
		meta = append(meta, "account `"+acct+"`")
	}
	if len(meta) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(meta, ", "))
	}
	b.WriteString(".\n")

	if msg.Permalink != "" {
		fmt.Fprintf(&b, "Link: %s\n", msg.Permalink)
	}
	fmt.Fprintf(&b, "Use `%s` for more channel/thread context or `%s` to reply.\n", ReadToolName, SendToolName)
	return b.String()
}
