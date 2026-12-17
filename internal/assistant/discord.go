package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

const (
	defaultDiscordAPIBase = "https://discord.com/api/v10"
	// Intents: GUILDS (1<<0) | GUILD_MESSAGES (1<<9) | DIRECT_MESSAGES (1<<12) | MESSAGE_CONTENT (1<<15) = 37377
	discordGatewayIntents = 37377

	// Discord message flag SUPPRESS_NOTIFICATIONS (1 << 12): silent history mirror without push ping.
	discordFlagSuppressNotifications = 1 << 12

	defaultDiscordMaxUploadBytes int64 = 10 * 1024 * 1024
	discordUploadSafetyMargin    int64 = 256 * 1024
	discordMaxFilesPerMessage          = 10
)

type discordAPI struct {
	baseURL      string
	httpClient   *http.Client
	uploadClient *http.Client
}

type discordUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

type discordGuild struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type discordChannel struct {
	ID       string `json:"id"`
	GuildID  string `json:"guild_id"`
	Type     int    `json:"type"`
	Name     string `json:"name"`
	ParentID string `json:"parent_id"`
	Topic    string `json:"topic"`
}

// DiscordSyncResult summarizes automatic Fleet <-> Discord channel provisioning.
type DiscordSyncResult struct {
	GuildID          string            `json:"guild_id"`
	CategoryID       string            `json:"category_id,omitempty"`
	CategoryName     string            `json:"category_name,omitempty"`
	CreatedInDiscord []string          `json:"created_in_discord,omitempty"`
	AdoptedInDiscord []string          `json:"adopted_in_discord,omitempty"`
	CreatedInFleet   []string          `json:"created_in_fleet,omitempty"`
	Channels         map[string]string `json:"channels"`
}

type discordAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
	URL         string `json:"url"`
}

type discordUploadFile struct {
	ID       string
	Name     string
	MimeType string
	Size     int64
	Data     []byte
}

type discordFileRef struct {
	ID   string
	Name string
	Size int64
}

type discordMessage struct {
	ID               string              `json:"id"`
	ChannelID        string              `json:"channel_id"`
	Content          string              `json:"content"`
	Author           discordUser         `json:"author"`
	Attachments      []discordAttachment `json:"attachments,omitempty"`
	MessageReference *struct {
		MessageID string `json:"message_id"`
	} `json:"message_reference,omitempty"`
}

type discordInteractionMessage struct {
	ID      string           `json:"id,omitempty"`
	Content string           `json:"content,omitempty"`
	Embeds  []map[string]any `json:"embeds,omitempty"`
}

type discordInteraction struct {
	ID        string                     `json:"id"`
	Type      int                        `json:"type"`
	Token     string                     `json:"token"`
	ChannelID string                     `json:"channel_id,omitempty"`
	Message   *discordInteractionMessage `json:"message,omitempty"`
	User      discordUser                `json:"user"`
	Member    *struct {
		User discordUser `json:"user"`
	} `json:"member"`
	Data struct {
		CustomID string `json:"custom_id"`
	} `json:"data"`
}

type gatewayPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

func newDiscordAPI(baseURL string) *discordAPI {
	return &discordAPI{
		baseURL:      strings.TrimRight(cmp.Or(strings.TrimSpace(baseURL), defaultDiscordAPIBase), "/"),
		httpClient:   &http.Client{Timeout: 15 * time.Second},
		uploadClient: &http.Client{Timeout: 60 * time.Second},
	}
}

func (d *discordAPI) doJSON(ctx context.Context, token, method, path string, body, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.baseURL+path, bodyReader)
	if err != nil {
		return errors.New(scrubSecret(err.Error(), token))
	}
	req.Header.Set("User-Agent", "DiscordBot (https://github.com/bdatdo0601/fleet, 1.0)")
	if token != "" {
		req.Header.Set("Authorization", "Bot "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return errors.New(scrubSecret(err.Error(), token))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return errors.New(scrubSecret(err.Error(), token))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New(scrubSecret(fmt.Sprintf("discord API %s %s HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw))), token))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

func (d *discordAPI) GetMe(ctx context.Context, token string) (discordUser, error) {
	var u discordUser
	err := d.doJSON(ctx, token, http.MethodGet, "/users/@me", nil, &u)
	return u, err
}

func (d *discordAPI) GetGatewayBot(ctx context.Context, token string) (string, error) {
	var res struct {
		URL string `json:"url"`
	}
	if err := d.doJSON(ctx, token, http.MethodGet, "/gateway/bot", nil, &res); err != nil {
		return "", err
	}
	if strings.TrimSpace(res.URL) == "" {
		return "", errors.New("discord /gateway/bot returned empty url")
	}
	sep := "?"
	if strings.Contains(res.URL, "?") {
		sep = "&"
	}
	return res.URL + sep + "v=10&encoding=json", nil
}

func (d *discordAPI) GetChannelMessagesAfter(ctx context.Context, token, channelID, afterID string) ([]discordMessage, error) {
	path := fmt.Sprintf("/channels/%s/messages?limit=50", url.PathEscape(channelID))
	if afterID != "" {
		path += "&after=" + url.QueryEscape(afterID)
	}
	var msgs []discordMessage
	if err := d.doJSON(ctx, token, http.MethodGet, path, nil, &msgs); err != nil {
		return nil, err
	}
	// Discord returns newest first; reverse to chronological order.
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, nil
}

func (d *discordAPI) CreateMessage(ctx context.Context, token, channelID string, payload map[string]any) (string, error) {
	var res struct {
		ID string `json:"id"`
	}
	err := d.doJSON(ctx, token, http.MethodPost, "/channels/"+url.PathEscape(channelID)+"/messages", payload, &res)
	return res.ID, err
}

func (d *discordAPI) CreateMessageWithFiles(ctx context.Context, token, channelID string, payload map[string]any, files []discordUploadFile) (string, error) {
	if len(files) == 0 {
		return d.CreateMessage(ctx, token, channelID, payload)
	}
	payloadCopy := maps.Clone(payload)
	if payloadCopy == nil {
		payloadCopy = make(map[string]any)
	}
	attMeta := make([]map[string]any, 0, len(files))
	for i, f := range files {
		attMeta = append(attMeta, map[string]any{
			"id":       i,
			"filename": f.Name,
		})
	}
	payloadCopy["attachments"] = attMeta
	payloadBytes, err := json.Marshal(payloadCopy)
	if err != nil {
		return "", err
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	jsonHdr := textproto.MIMEHeader{}
	jsonHdr.Set("Content-Disposition", `form-data; name="payload_json"`)
	jsonHdr.Set("Content-Type", "application/json")
	jsonPart, err := mw.CreatePart(jsonHdr)
	if err != nil {
		return "", err
	}
	if _, err := jsonPart.Write(payloadBytes); err != nil {
		return "", err
	}

	for i, f := range files {
		fileHdr := textproto.MIMEHeader{}
		fileHdr.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{
			"name":     fmt.Sprintf("files[%d]", i),
			"filename": f.Name,
		}))
		fileHdr.Set("Content-Type", cmp.Or(strings.TrimSpace(f.MimeType), "application/octet-stream"))
		part, pErr := mw.CreatePart(fileHdr)
		if pErr != nil {
			return "", pErr
		}
		if _, wErr := part.Write(f.Data); wErr != nil {
			return "", wErr
		}
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	path := "/channels/" + url.PathEscape(channelID) + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.baseURL+path, &body)
	if err != nil {
		return "", errors.New(scrubSecret(err.Error(), token))
	}
	req.Header.Set("User-Agent", "DiscordBot (https://github.com/bdatdo0601/fleet, 1.0)")
	if token != "" {
		req.Header.Set("Authorization", "Bot "+token)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	client := d.uploadClient
	if client == nil {
		client = d.httpClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New(scrubSecret(err.Error(), token))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", errors.New(scrubSecret(err.Error(), token))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", errors.New(scrubSecret(fmt.Sprintf("discord API POST %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw))), token))
	}
	var res struct {
		ID string `json:"id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return "", err
		}
	}
	return res.ID, nil
}

func (d *discordAPI) TriggerTyping(ctx context.Context, token, channelID string) {
	_ = d.doJSON(ctx, token, http.MethodPost, "/channels/"+url.PathEscape(channelID)+"/typing", nil, nil)
}

func (d *discordAPI) RespondInteraction(ctx context.Context, token, interactionID, interactionToken string, payload map[string]any) error {
	path := fmt.Sprintf("/interactions/%s/%s/callback", url.PathEscape(interactionID), url.PathEscape(interactionToken))
	return d.doJSON(ctx, token, http.MethodPost, path, payload, nil)
}

func (d *discordAPI) EditMessage(ctx context.Context, token, channelID, messageID string, payload map[string]any) error {
	path := fmt.Sprintf("/channels/%s/messages/%s", url.PathEscape(channelID), url.PathEscape(messageID))
	return d.doJSON(ctx, token, http.MethodPatch, path, payload, nil)
}

func isDiscordNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 404") || strings.Contains(msg, "Unknown Message")
}

func (d *discordAPI) GetCurrentUserGuilds(ctx context.Context, token string) ([]discordGuild, error) {
	var guilds []discordGuild
	err := d.doJSON(ctx, token, http.MethodGet, "/users/@me/guilds", nil, &guilds)
	return guilds, err
}

func (d *discordAPI) GetGuildChannels(ctx context.Context, token, guildID string) ([]discordChannel, error) {
	var channels []discordChannel
	err := d.doJSON(ctx, token, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/channels", nil, &channels)
	return channels, err
}

func (d *discordAPI) CreateGuildChannel(ctx context.Context, token, guildID string, payload map[string]any) (discordChannel, error) {
	var ch discordChannel
	err := d.doJSON(ctx, token, http.MethodPost, "/guilds/"+url.PathEscape(guildID)+"/channels", payload, &ch)
	return ch, err
}

func (e *Engine) discordClient() *discordAPI {
	return newDiscordAPI(e.discordAPIBase)
}

func (e *Engine) resolveDiscordBotToken(ctx context.Context, cfg DiscordConfig) (string, error) {
	if !strings.HasPrefix(strings.TrimSpace(cfg.BotTokenOPRef), "op://") {
		return "", newErr("discord.bot_token_op_ref must be an op:// reference", http.StatusBadRequest)
	}
	reader := e.getOPReader()
	if reader == nil {
		reader = defaultOPReader
	}
	tok, err := reader(ctx, strings.TrimSpace(cfg.BotTokenOPRef))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(tok), nil
}
