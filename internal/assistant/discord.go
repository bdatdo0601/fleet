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
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/ws"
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
	PingChannelID    string            `json:"ping_channel_id,omitempty"`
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

func (e *Engine) setDiscordState(connected bool, botUserID string) {
	e.discordMu.Lock()
	e.discordConnected = connected
	if botUserID != "" {
		e.discordBotUserID = botUserID
	}
	e.discordMu.Unlock()
}

func (e *Engine) notifyDiscordReload() {
	select {
	case e.discordReloadCh <- struct{}{}:
	default:
	}
}

func (e *Engine) runDiscordGateway(ctx context.Context) {
	defer e.wg.Done()
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		// Drain reload signals emitted before reading the snapshot below so a
		// pre-dial UpdateConfig does not tear down the freshly dialed session.
		select {
		case <-e.discordReloadCh:
		default:
		}
		cfg := e.Config()
		if !cfg.Discord.Enabled || ValidateDiscordConfig(cfg.Discord) != nil {
			e.setDiscordState(false, "")
			select {
			case <-ctx.Done():
				return
			case <-e.discordReloadCh:
			case <-time.After(10 * time.Second):
			}
			backoff = 2 * time.Second
			continue
		}
		err := e.runDiscordSession(ctx, cfg.Discord)
		e.setDiscordState(false, "")
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff = 2 * time.Second
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-e.discordReloadCh:
			backoff = 2 * time.Second
		case <-time.After(backoff):
			backoff = min(backoff*2, 30*time.Second)
		}
	}
}

func (e *Engine) runDiscordSession(ctx context.Context, cfg DiscordConfig) error {
	tok, err := e.resolveDiscordBotToken(ctx, cfg)
	if err != nil {
		return err
	}
	gwURL := strings.TrimSpace(e.discordGatewayURL)
	if gwURL == "" {
		gwURL, err = e.discordClient().GetGatewayBot(ctx, tok)
		if err != nil {
			return err
		}
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	conn, err := ws.DialWS(dialCtx, gwURL, nil)
	cancelDial()
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	sessCtx, cancelSess := context.WithCancel(ctx)
	var sessWg sync.WaitGroup
	sessWg.Go(func() {
		select {
		case <-sessCtx.Done():
			_ = conn.Close()
		case <-e.discordReloadCh:
			_ = conn.Close()
		}
	})
	defer func() {
		cancelSess()
		_ = conn.Close()
		sessWg.Wait()
	}()

	var seqMu sync.Mutex
	var lastSeq *int64
	var hbCancel context.CancelFunc
	defer func() {
		if hbCancel != nil {
			hbCancel()
		}
	}()

	for {
		raw, err := conn.ReadText(sessCtx)
		if err != nil {
			return err
		}
		var pkt gatewayPayload
		if json.Unmarshal(raw, &pkt) != nil {
			continue
		}
		if pkt.S != nil {
			seqMu.Lock()
			s := *pkt.S
			lastSeq = &s
			seqMu.Unlock()
		}
		reconnect, hErr := e.handleGatewayOp(sessCtx, conn, tok, cfg, pkt, &seqMu, &lastSeq, &hbCancel)
		if hErr != nil {
			return hErr
		}
		if reconnect {
			return nil
		}
	}
}

func (e *Engine) handleGatewayOp(
	ctx context.Context,
	conn *ws.WSConn,
	tok string,
	cfg DiscordConfig,
	pkt gatewayPayload,
	seqMu *sync.Mutex,
	lastSeq **int64,
	hbCancel *context.CancelFunc,
) (bool, error) {
	switch pkt.Op {
	case 10: // Hello
		var hello struct {
			HeartbeatInterval int `json:"heartbeat_interval"`
		}
		_ = json.Unmarshal(pkt.D, &hello)
		interval := time.Duration(max(hello.HeartbeatInterval, 1000)) * time.Millisecond
		if *hbCancel != nil {
			(*hbCancel)()
		}
		hbCtx, cancel := context.WithCancel(ctx)
		*hbCancel = cancel
		e.trackWG(func() {
			runDiscordHeartbeat(hbCtx, conn, interval, seqMu, lastSeq)
		})
		return false, sendDiscordIdentify(conn, tok)
	case 1: // Heartbeat request
		seqMu.Lock()
		s := *lastSeq
		seqMu.Unlock()
		e.warnErr("discord gateway heartbeat reply failed", sendGatewayFrame(conn, 1, s))
	case 7, 9: // Reconnect / Invalid Session
		return true, nil
	case 0: // Dispatch
		e.handleDiscordDispatch(ctx, tok, cfg, pkt.T, pkt.D)
	}
	return false, nil
}

func sendGatewayFrame(conn *ws.WSConn, op int, d any) error {
	b, err := json.Marshal(map[string]any{"op": op, "d": d})
	if err != nil {
		return err
	}
	return conn.WriteText(b)
}

func sendDiscordIdentify(conn *ws.WSConn, tok string) error {
	return sendGatewayFrame(conn, 2, map[string]any{
		"token":   tok,
		"intents": discordGatewayIntents,
		"properties": map[string]string{
			"os":      "darwin",
			"browser": "fleet",
			"device":  "fleet-lighthouse",
		},
	})
}

func runDiscordHeartbeat(ctx context.Context, conn *ws.WSConn, interval time.Duration, seqMu *sync.Mutex, lastSeq **int64) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			seqMu.Lock()
			s := *lastSeq
			seqMu.Unlock()
			if err := sendGatewayFrame(conn, 1, s); err != nil {
				_ = conn.Close()
				return
			}
		}
	}
}

func (e *Engine) handleDiscordDispatch(ctx context.Context, tok string, _ DiscordConfig, eventType string, raw json.RawMessage) {
	liveCfg := normalizeDiscordConfig(e.Config().Discord)
	switch eventType {
	case "READY":
		var ready struct {
			User discordUser `json:"user"`
		}
		if json.Unmarshal(raw, &ready) == nil {
			e.setDiscordState(true, ready.User.ID)
			e.trackWG(func() {
				e.handleDiscordReady(ctx, liveCfg, tok)
			})
		}
	case "CHANNEL_CREATE":
		var dc discordChannel
		if json.Unmarshal(raw, &dc) == nil {
			e.handleDiscordChannelCreate(ctx, liveCfg, dc)
		}
	case "MESSAGE_CREATE":
		var msg discordMessage
		if json.Unmarshal(raw, &msg) == nil {
			e.handleDiscordMessageCreate(ctx, tok, liveCfg, msg)
		}
	case "INTERACTION_CREATE":
		var inter discordInteraction
		if json.Unmarshal(raw, &inter) == nil {
			e.handleDiscordInteraction(ctx, tok, liveCfg, inter)
		}
	}
}

func (e *Engine) handleDiscordReady(ctx context.Context, cfg DiscordConfig, tok string) {
	if cfg.AutoSyncChannels == nil || *cfg.AutoSyncChannels {
		syncCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, syncErr := e.SyncDiscordChannels(syncCtx)
		e.warnErr("discord ready channel sync failed", syncErr)
		cancel()
		cfg = normalizeDiscordConfig(e.Config().Discord)
	}
	e.catchupDiscordChannels(ctx, cfg, tok)
}

func (e *Engine) handleDiscordChannelCreate(ctx context.Context, cfg DiscordConfig, dc discordChannel) {
	if dc.Type != 0 || dc.ParentID == "" || (cfg.AutoSyncChannels != nil && !*cfg.AutoSyncChannels) {
		return
	}
	if dc.ID == cfg.PingChannelID || sanitizeFleetChannelID(dc.Name) == cfg.PingChannelName {
		return
	}
	for _, mappedID := range cfg.Channels {
		if mappedID == dc.ID {
			return
		}
	}
	e.discordMu.RLock()
	catID := e.discordCategoryID
	e.discordMu.RUnlock()
	if catID != "" && dc.ParentID != catID {
		return
	}
	e.spawnBG(ctx, 15*time.Second, func(syncCtx context.Context) {
		_, syncErr := e.SyncDiscordChannels(syncCtx)
		e.warnErr("discord channel_create sync failed", syncErr, "discord_channel_id", dc.ID)
	})
}

func findFleetChannelForDiscord(cfg DiscordConfig, discordChannelID string) (string, bool) {
	for fleetCh, discID := range cfg.Channels {
		if discID == discordChannelID {
			return fleetCh, true
		}
	}
	return "", false
}

func (e *Engine) catchupDiscordChannels(ctx context.Context, cfg DiscordConfig, tok string) {
	api := e.discordClient()
	for fleetCh, discID := range cfg.Channels {
		cursor, err := e.store.GetDiscordCursor(fleetCh)
		if err != nil || cursor == "" {
			continue
		}
		msgs, err := api.GetChannelMessagesAfter(ctx, tok, discID, cursor)
		if err != nil {
			continue
		}
		for _, msg := range msgs {
			e.handleDiscordMessageCreate(ctx, tok, cfg, msg)
		}
	}
}

func isAllowedDiscordAttachmentURL(rawURL, apiBase string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "https" && (host == "cdn.discordapp.com" || host == "media.discordapp.net" || host == "attachments.discordapp.net") {
		return true
	}
	if trimmedBase := strings.TrimSpace(apiBase); trimmedBase != "" {
		if base, bErr := url.Parse(trimmedBase); bErr == nil && base.Scheme == u.Scheme && strings.EqualFold(base.Host, u.Host) {
			return true
		}
	}
	return false
}

func (e *Engine) downloadOneDiscordAttachment(ctx context.Context, client *http.Client, fleetCh, apiBase string, att discordAttachment, maxBytes int64) (string, bool) {
	if !isAllowedDiscordAttachmentURL(att.URL, apiBase) || att.Size > maxBytes {
		return "", false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, att.URL, nil)
	if err != nil {
		return "", false
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.ContentLength > maxBytes {
		return "", false
	}
	name := cmp.Or(strings.TrimSpace(att.Filename), "attachment.bin")
	ct := cmp.Or(strings.TrimSpace(att.ContentType), resp.Header.Get("Content-Type"))
	rec, err := e.SaveUploadedFile(fleetCh, name, ct, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", false
	}
	return rec.ID, true
}

func (e *Engine) downloadDiscordAttachments(ctx context.Context, fleetCh string, atts []discordAttachment) []string {
	if len(atts) == 0 {
		return nil
	}
	apiBase := e.discordAPIBase
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !isAllowedDiscordAttachmentURL(req.URL.String(), apiBase) {
				return errors.New("disallowed redirect target")
			}
			return nil
		},
	}
	maxBytes := e.maxSandboxFileBytes()
	var ids []string
	for _, att := range atts {
		if id, ok := e.downloadOneDiscordAttachment(ctx, client, fleetCh, apiBase, att, maxBytes); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func (e *Engine) handleDiscordMessageCreate(ctx context.Context, tok string, cfg DiscordConfig, msg discordMessage) {
	e.discordMu.RLock()
	botID := e.discordBotUserID
	e.discordMu.RUnlock()
	if msg.Author.Bot || (botID != "" && msg.Author.ID == botID) || msg.Author.ID != cfg.AuthorizedUserID {
		return
	}
	fleetCh, ok := findFleetChannelForDiscord(cfg, msg.ChannelID)
	if !ok {
		return
	}
	e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, msg.ChannelID, msg.ID), "channel_id", fleetCh)
	content := strings.TrimSpace(msg.Content)
	if content == "" && len(msg.Attachments) == 0 {
		return
	}
	var replyToID int64
	var replyParent *Message
	if msg.MessageReference != nil && strings.TrimSpace(msg.MessageReference.MessageID) != "" {
		if parent, fErr := e.store.FindMessageByExternalID("discord", strings.TrimSpace(msg.MessageReference.MessageID)); fErr == nil && parent != nil && parent.ChannelID == fleetCh {
			replyToID = parent.ID
			replyParent = parent
		}
	}
	if len(msg.Attachments) == 0 && e.handleDiscordSlashCommand(ctx, tok, fleetCh, msg.ChannelID, content, replyParent) {
		return
	}
	if msg.ID != "" && e.store.HasExternalMessage("discord", msg.ID) {
		return
	}
	var fileIDs []string
	if len(msg.Attachments) > 0 {
		fileIDs = e.downloadDiscordAttachments(ctx, fleetCh, msg.Attachments)
	}
	if content == "" && len(fileIDs) == 0 {
		return
	}
	if _, _, inserted, err := e.enqueueMessageWithContext(ctx, fleetCh, content, UserMessageOptions{
		FileIDs:      fileIDs,
		DeliveryMode: DeliveryModeSteer,
		Source:       "discord",
		ExternalID:   msg.ID,
		ReplyToID:    replyToID,
	}); err == nil && inserted {
		e.spawnBG(ctx, 5*time.Second, func(tCtx context.Context) {
			e.discordClient().TriggerTyping(tCtx, tok, msg.ChannelID)
		})
	}
}

func (e *Engine) handleDiscordInteraction(ctx context.Context, tok string, cfg DiscordConfig, inter discordInteraction) {
	if inter.Type != 3 {
		return
	}
	actorID := inter.User.ID
	if actorID == "" && inter.Member != nil {
		actorID = inter.Member.User.ID
	}
	api := e.discordClient()
	if actorID == "" || actorID != cfg.AuthorizedUserID {
		e.warnErr("discord unauthorized interaction reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Unauthorized Discord user.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	if e.dispatchDiscordCustomID(ctx, tok, cfg, api, inter) {
		return
	}
	if cfg.AllowApprovals != nil && !*cfg.AllowApprovals {
		e.warnErr("discord disabled approvals reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Discord approvals are disabled; decide in Fleet Console.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	if rest, ok := strings.CutPrefix(inter.Data.CustomID, "fleet_apr:"); ok {
		e.handleDiscordApprovalInteraction(ctx, tok, cfg, api, inter, rest)
	}
}

func (e *Engine) dispatchDiscordCustomID(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction) bool {
	switch {
	case strings.HasPrefix(inter.Data.CustomID, "fleet_choice:"):
		e.handleDiscordChoiceInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_choice:"))
		return true
	case strings.HasPrefix(inter.Data.CustomID, "fleet_dismiss:"):
		e.handleDiscordDismissInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_dismiss:"))
		return true
	case strings.HasPrefix(inter.Data.CustomID, "fleet_snooze:"):
		e.handleDiscordTopicActionInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_snooze:"), "snooze", 4, "Snoozed 4h")
		return true
	case strings.HasPrefix(inter.Data.CustomID, "fleet_mute:"):
		e.handleDiscordTopicActionInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_mute:"), "mute", 0, "Muted")
		return true
	default:
		return false
	}
}

func (e *Engine) handleDiscordApprovalInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, rest string) {
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) < 2 {
		return
	}
	action, aprID := parts[0], parts[1]
	choice := ""
	if len(parts) == 3 {
		choice = parts[2]
	}
	if (action != "approve" && action != "deny") || aprID == "" {
		return
	}
	if action == "approve" {
		if existing, gErr := e.store.GetApproval(aprID); gErr == nil && existing != nil && isWebOnlyApprovalRiskLevel(existing.RiskLevel) {
			_ = api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
				"type": 4,
				"data": map[string]any{
					"content": fmt.Sprintf("%s approvals must be confirmed in Fleet Console or CLI (`fleet assistant approve %s`).", existing.ToolName, existing.ID),
					"flags":   64,
				},
			})
			return
		}
	}
	note := "decided via Discord"
	if choice != "" {
		note = fmt.Sprintf("decided via Discord (%s)", choice)
	}
	apr, err := e.DecideApprovalWithScope(aprID, action == "approve", choice, note)
	if err != nil {
		existing, gErr := e.store.GetApproval(aprID)
		if gErr != nil || existing == nil {
			e.warnErr("discord approval lookup error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
				"type": 4,
				"data": map[string]any{"content": "Approval lookup failed: " + err.Error(), "flags": 64},
			}), "interaction_id", inter.ID)
			return
		}
		apr = *existing
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, apr.ChannelID, apr.TopicID, apr.MessageID)
	e.warnErr("discord approval interaction reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": buildDecidedApprovalDiscordPayload(apr, deepLink),
	}), "interaction_id", inter.ID, "approval_id", apr.ID)
}

func (e *Engine) replyDiscordChoiceExpired(ctx context.Context, tok string, api *discordAPI, inter discordInteraction, msgID int64) {
	e.warnErr("discord choice expired reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": map[string]any{
			"components": buildDiscordActionRow([]map[string]any{{
				"type":      2,
				"style":     2,
				"label":     "⏱ Expired",
				"custom_id": fmt.Sprintf("fleet_noop:%d:expired", msgID),
				"disabled":  true,
			}}),
		},
	}), "interaction_id", inter.ID)
}

func (e *Engine) replyDiscordChoiceEnqueueErr(ctx context.Context, tok string, api *discordAPI, inter discordInteraction, msgID int64, deepLink string, qErr error) {
	var aErr *AssistantError
	if errors.As(qErr, &aErr) && aErr.HTTPStatus() == http.StatusConflict {
		if latest, gErr := e.store.GetMessageByID(msgID); gErr == nil && latest != nil {
			e.warnErr("discord choice conflict update reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
				"type": 7,
				"data": map[string]any{"components": buildResolvedDiscordChoiceRows(*latest, deepLink)},
			}), "interaction_id", inter.ID)
			return
		}
	}
	e.warnErr("discord choice enqueue error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 4,
		"data": map[string]any{"content": "Failed to send choice: " + qErr.Error(), "flags": 64},
	}), "interaction_id", inter.ID)
}

func (e *Engine) handleDiscordChoiceInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, rest string) {
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 {
		return
	}
	msgID, err1 := strconv.ParseInt(parts[0], 10, 64)
	wIdx, err2 := strconv.Atoi(parts[1])
	cIdx, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || msgID <= 0 || wIdx < 0 || cIdx < 0 {
		return
	}
	var interMsgID string
	if inter.Message != nil {
		interMsgID = strings.TrimSpace(inter.Message.ID)
	}
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil || wIdx >= len(msg.Widgets) {
		e.replyDiscordChoiceExpired(ctx, tok, api, inter, msgID)
		return
	}
	label, value, ok := lookupWidgetChoice(msg.Widgets[wIdx], cIdx)
	if !ok {
		e.warnErr("discord choice missing reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Choice option not found.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	if containsAutoApproveSlashDirective(value) {
		e.warnErr("discord blocked choice reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Blocked privileged directive in choice.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, msg.ChannelID, msg.TopicID, msg.ID)
	idxCopy := cIdx
	_, _, inserted, qErr := e.enqueueMessageWithContext(ctx, msg.ChannelID, value, UserMessageOptions{
		Source:                "discord",
		ExternalID:            "choice:" + inter.ID,
		ReplyToID:             msg.ID,
		SkipDiscordExternalID: interMsgID,
		WidgetAction: &WidgetActionSelection{
			MessageID:   msg.ID,
			WidgetIndex: wIdx,
			Label:       label,
			ChoiceIndex: &idxCopy,
		},
	})
	if qErr != nil {
		e.replyDiscordChoiceEnqueueErr(ctx, tok, api, inter, msgID, deepLink, qErr)
		return
	}
	updatedMsg := *msg
	if latest, gErr := e.store.GetMessageByID(msgID); gErr == nil && latest != nil {
		updatedMsg = *latest
	}
	e.warnErr("discord choice update reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": map[string]any{"components": buildResolvedDiscordChoiceRows(updatedMsg, deepLink)},
	}), "interaction_id", inter.ID)
	if inserted {
		if discID := cfg.Channels[msg.ChannelID]; discID != "" {
			e.spawnBG(ctx, 5*time.Second, func(tCtx context.Context) {
				api.TriggerTyping(tCtx, tok, discID)
			})
		}
	}
}

func (e *Engine) handleDiscordDismissInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, topicID string) {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return
	}
	var interMsgID string
	if inter.Message != nil {
		interMsgID = strings.TrimSpace(inter.Message.ID)
	}
	done := TopicStatusDone
	updated, err := e.updateChannelTopicInternal(ctx, topicID, TopicPatch{Status: &done}, interMsgID)
	if err != nil {
		e.warnErr("discord dismiss error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Item already dismissed or not found.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, updated.ChannelID, updated.ID, 0)
	e.warnErr("discord dismiss reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": buildDismissedTopicDiscordPayload(inter.Message, updated, deepLink),
	}), "interaction_id", inter.ID, "topic_id", updated.ID)
}

func (e *Engine) handleDiscordTopicActionInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, topicID, action string, hours int, label string) {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return
	}
	var interMsgID string
	if inter.Message != nil {
		interMsgID = strings.TrimSpace(inter.Message.ID)
	}
	res, err := e.actOnAttentionTopicWithSkip(ctx, topicID, action, hours, interMsgID)
	if err != nil {
		e.warnErr("discord topic action error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Item not found or action failed: " + err.Error(), "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	top, _ := res["topic"].(Topic)
	if top.ID == "" {
		if fetched, gErr := e.store.GetTopic(topicID); gErr == nil && fetched != nil {
			top = *fetched
		}
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, top.ChannelID, cmp.Or(top.ID, topicID), 0)
	e.warnErr("discord topic action reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": buildClosedTopicDiscordPayload(inter.Message, top, deepLink, label),
	}), "interaction_id", inter.ID, "topic_id", topicID)
}

func buildDismissedTopicDiscordPayload(orig *discordInteractionMessage, top Topic, deepLink string) map[string]any {
	return buildClosedTopicDiscordPayload(orig, top, deepLink, "Dismissed")
}

func buildClosedTopicDiscordPayload(orig *discordInteractionMessage, top Topic, deepLink, statusLabel string) map[string]any {
	out := map[string]any{
		"components": []any{},
	}
	if deepLink != "" {
		out["components"] = buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})
	}
	var content string
	var embeds []map[string]any
	if orig != nil {
		content = strings.TrimSpace(orig.Content)
		if len(orig.Embeds) > 0 {
			embeds = make([]map[string]any, 0, len(orig.Embeds))
			for _, emb := range orig.Embeds {
				cp := maps.Clone(emb)
				if cp == nil {
					cp = make(map[string]any)
				}
				cp["color"] = 0x64748b
				cp["footer"] = map[string]string{"text": statusLabel + " · #" + top.ChannelID}
				embeds = append(embeds, cp)
			}
		}
	}
	if len(embeds) > 0 {
		out["embeds"] = embeds
		if content != "" {
			out["content"] = content
		}
		return out
	}
	if content == "" {
		content = cmp.Or(top.Title, top.Slug, "Item")
	}
	suffix := "_(" + statusLabel + ")_"
	if !strings.Contains(content, suffix) {
		content += " " + suffix
	}
	out["content"] = truncateText(content, 1950)
	return out
}

func lookupWidgetChoice(w WidgetPayload, idx int) (label, value string, ok bool) {
	if idx < 0 {
		return "", "", false
	}
	if w.Kind == "a2ui" {
		dataMap, _ := w.Data.(map[string]any)
		btns, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
		if hasInputs || len(btns) > 4 || idx >= len(btns) {
			return "", "", false
		}
		return btns[idx].Label, btns[idx].Prompt, btns[idx].Prompt != ""
	}
	if w.Kind != "choices" {
		return "", "", false
	}
	dataMap, _ := w.Data.(map[string]any)
	raw, _ := dataMap["choices"].([]any)
	if idx >= len(raw) {
		return "", "", false
	}
	switch item := raw[idx].(type) {
	case map[string]any:
		lbl := strings.TrimSpace(strVal(item["label"]))
		val := strings.TrimSpace(strVal(item["value"]))
		lbl = cmp.Or(lbl, val)
		val = cmp.Or(val, lbl)
		return lbl, val, val != ""
	default:
		s := strings.TrimSpace(fmt.Sprint(item))
		return s, s, s != ""
	}
}

func splitDiscordContent(text string, maxLen int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if maxLen <= 0 {
		maxLen = 1900
	}
	var chunks []string
	for len(text) > maxLen {
		cut := strings.LastIndex(text[:maxLen], "\n")
		if cut < maxLen/2 {
			cut = strings.LastIndex(text[:maxLen], " ")
		}
		if cut < maxLen/2 {
			cut = maxLen
		}
		chunks = append(chunks, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
	if text != "" {
		chunks = append(chunks, text)
	}
	return chunks
}

func formatDiscordValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case bool, int, int64, float64:
		return fmt.Sprint(x)
	case []string:
		return strings.Join(x, ", ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			if s := formatDiscordValue(it); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return truncateText(string(b), 200)
	}
}

func formatDiscordKeyValue(dataMap map[string]any) string {
	if len(dataMap) == 0 {
		return ""
	}
	keys := make([]string, 0, len(dataMap))
	for k := range dataMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var lines []string
	for _, k := range keys {
		val := formatDiscordValue(dataMap[k])
		if val == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("**%s:** %s", k, val))
	}
	return strings.Join(lines, "\n")
}

func formatWidgetListLines(raw any, format func(map[string]any) string) string {
	items, ok := raw.([]any)
	if !ok {
		return ""
	}
	var rows []string
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			if row := strings.TrimSpace(format(m)); row != "" {
				rows = append(rows, row)
			}
		}
	}
	return strings.Join(rows, "\n")
}

func formatWidgetEmbedDescription(w WidgetPayload, dataMap map[string]any) string {
	switch w.Kind {
	case "markdown":
		if s, ok := w.Data.(string); ok {
			return s
		}
		if dataMap != nil {
			return cmp.Or(formatDiscordValue(dataMap["markdown"]), formatDiscordValue(dataMap["content"]), formatDiscordValue(dataMap["text"]))
		}
	case "key_value":
		return formatDiscordKeyValue(dataMap)
	case "choices":
		if raw, ok := dataMap["choices"].([]any); ok {
			var opts []string
			for _, it := range raw {
				if m, ok := it.(map[string]any); ok {
					if lbl := cmp.Or(formatDiscordValue(m["label"]), formatDiscordValue(m["value"])); lbl != "" {
						opts = append(opts, lbl)
					}
				} else if s := formatDiscordValue(it); s != "" {
					opts = append(opts, s)
				}
			}
			if len(opts) > 0 {
				return "Choices: " + strings.Join(opts, " · ")
			}
		}
	case "agents":
		return formatWidgetListLines(dataMap["agents"], func(m map[string]any) string {
			name := cmp.Or(formatDiscordValue(m["name"]), formatDiscordValue(m["session_id"]), "agent")
			dev := cmp.Or(formatDiscordValue(m["device"]), "?")
			st := cmp.Or(formatDiscordValue(m["state"]), "unknown")
			return fmt.Sprintf("`%s` (%s) — %s", name, dev, st)
		})
	case "agenda":
		return formatWidgetListLines(dataMap["items"], func(m map[string]any) string {
			tm := formatDiscordValue(m["time"])
			title := formatDiscordValue(m["title"])
			if tm == "" {
				return title
			}
			return fmt.Sprintf("`%s` %s", tm, title)
		})
	case "location_opt_in":
		reason := cmp.Or(strArg(dataMap, "reason"), "Enable approximate location sharing for maps, local search, and flights.")
		return reason + "\n\nReply with `/loc <city or neighborhood>` to set an approximate location from Discord, or tap 📍 in Fleet Console."
	}
	return ""
}

func widgetToDiscordEmbed(w WidgetPayload, hasChoiceButtons bool) (map[string]any, bool) {
	switch w.Kind {
	case "tool_steps", "reasoning", "frontier_retry", "files", "sandbox_run":
		return nil, false
	case "html":
		title := truncateText(cmp.Or(strings.TrimSpace(w.Title), "Interactive Widget"), 120)
		desc := truncateText(cmp.Or(strings.TrimSpace(w.Summary), "Interactive widget — open in Fleet Console to view and interact."), 1500)
		return map[string]any{
			"title":       title,
			"description": desc,
			"color":       0x0284c7,
		}, true
	case "a2ui":
		title := truncateText(cmp.Or(strings.TrimSpace(w.Title), "Interactive View"), 120)
		dataMap, _ := w.Data.(map[string]any)
		_, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
		desc := strings.TrimSpace(w.Summary)
		if desc == "" {
			desc = uidsl.SummarizeA2UISurface(dataMap)
		}
		if hasInputs {
			note := "Interactive view — open in Fleet Console to view and interact."
			if desc != "" {
				desc += "\n\n" + note
			} else {
				desc = note
			}
		} else if desc == "" {
			desc = "Interactive view — open in Fleet Console to view and interact."
		}
		return map[string]any{
			"title":       title,
			"description": truncateText(desc, 1500),
			"color":       0x0284c7,
		}, true
	case "choices":
		if hasChoiceButtons {
			return nil, true
		}
	}
	title := truncateText(cmp.Or(strings.TrimSpace(w.Title), strings.ToUpper(w.Kind)), 120)
	dataMap, _ := w.Data.(map[string]any)
	if w.Kind == "mcp_oauth" {
		return map[string]any{
			"title":       title,
			"description": truncateText(mcpOAuthEmbedDesc(dataMap), 1500),
			"color":       0x0284c7,
		}, true
	}
	desc := formatWidgetEmbedDescription(w, dataMap)
	if strings.TrimSpace(desc) == "" {
		return nil, false
	}
	return map[string]any{
		"title":       title,
		"description": truncateText(strings.TrimSpace(desc), 1500),
		"color":       0x0284c7,
	}, true
}

func mcpOAuthEmbedDesc(dataMap map[string]any) string {
	srvName := fmt.Sprint(cmp.Or(dataMap["server"], "mcp"))
	provider := fmt.Sprint(cmp.Or(dataMap["provider"], "oauth2"))
	status := "Not connected"
	if auth, _ := dataMap["authorized"].(bool); auth {
		status = "Authorized"
	}
	lines := []string{
		fmt.Sprintf("**Server:** `%s` (%s)", srvName, provider),
		fmt.Sprintf("**Status:** %s", status),
	}
	if scopes := stringListFromAny(dataMap["scopes"]); len(scopes) > 0 {
		lines = append(lines, fmt.Sprintf("**Scopes:** %s", strings.Join(scopes, ", ")))
	}
	if cliCmd := fmt.Sprint(cmp.Or(dataMap["cli_command"], "")); cliCmd != "" {
		lines = append(lines, fmt.Sprintf("**CLI:** `%s`", cliCmd))
	}
	return strings.Join(lines, "\n")
}

func stringListFromAny(v any) []string {
	switch raw := v.(type) {
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, it := range raw {
			out = append(out, fmt.Sprint(it))
		}
		return out
	default:
		return nil
	}
}

func widgetsToDiscordEmbeds(widgets []WidgetPayload, hasChoiceButtons bool) ([]map[string]any, bool) {
	var embeds []map[string]any
	hasRichUI := false
	for _, w := range widgets {
		emb, rich := widgetToDiscordEmbed(w, hasChoiceButtons)
		if rich {
			hasRichUI = true
		}
		if emb != nil && len(embeds) < 5 {
			embeds = append(embeds, emb)
		}
	}
	return embeds, hasRichUI
}

type discordWidgetChoiceEntry struct {
	WIdx     int
	CIdx     int
	Label    string
	CustomID string
}

func extractDiscordWidgetChoiceEntries(msgID int64, widgets []WidgetPayload) []discordWidgetChoiceEntry {
	if msgID <= 0 {
		return nil
	}
	var entries []discordWidgetChoiceEntry
	for wIdx, w := range widgets {
		switch w.Kind {
		case "choices":
			dataMap, _ := w.Data.(map[string]any)
			raw, _ := dataMap["choices"].([]any)
			for cIdx := range raw {
				if len(entries) >= 4 {
					return entries
				}
				label, _, ok := lookupWidgetChoice(w, cIdx)
				if !ok {
					continue
				}
				entries = append(entries, discordWidgetChoiceEntry{
					WIdx:     wIdx,
					CIdx:     cIdx,
					Label:    label,
					CustomID: fmt.Sprintf("fleet_choice:%d:%d:%d", msgID, wIdx, cIdx),
				})
			}
		case "a2ui":
			dataMap, _ := w.Data.(map[string]any)
			btns, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
			if hasInputs || len(btns) == 0 || len(btns) > 4 {
				continue
			}
			for cIdx, b := range btns {
				if len(entries) >= 4 {
					return entries
				}
				entries = append(entries, discordWidgetChoiceEntry{
					WIdx:     wIdx,
					CIdx:     cIdx,
					Label:    b.Label,
					CustomID: fmt.Sprintf("fleet_choice:%d:%d:%d", msgID, wIdx, cIdx),
				})
			}
		}
	}
	return entries
}

func extractDiscordChoiceButtons(msgID int64, widgets []WidgetPayload) []map[string]any {
	entries := extractDiscordWidgetChoiceEntries(msgID, widgets)
	if len(entries) == 0 {
		return nil
	}
	buttons := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		buttons = append(buttons, map[string]any{
			"type":      2,
			"style":     1,
			"label":     truncateText(entry.Label, 80),
			"custom_id": entry.CustomID,
		})
	}
	return buttons
}

func discordChoiceIsSelected(st *uidsl.WidgetActionState, cIdx int, label string) bool {
	if st == nil || st.Status != uidsl.WidgetActionStatusSelected {
		return false
	}
	if st.SelectedIndex != nil {
		return *st.SelectedIndex == cIdx
	}
	return strings.TrimSpace(st.SelectedLabel) != "" &&
		strings.EqualFold(strings.TrimSpace(st.SelectedLabel), strings.TrimSpace(label))
}

func summarizeDiscordWidgetActionStatus(widgets []WidgetPayload) (status, label string) {
	var fallback *uidsl.WidgetActionState
	for i := range widgets {
		st := widgets[i].ActionState
		if st == nil || st.Status == "" || st.Status == uidsl.WidgetActionStatusOpen {
			continue
		}
		if st.Status == uidsl.WidgetActionStatusSelected {
			if lbl := strings.TrimSpace(st.SelectedLabel); lbl != "" {
				return uidsl.WidgetActionStatusSelected, truncateText("✓ Selected: "+lbl, 80)
			}
			return uidsl.WidgetActionStatusSelected, "✓ Selected"
		}
		if fallback == nil {
			fallback = st
		}
	}
	if fallback == nil {
		return uidsl.WidgetActionStatusExpired, "⏱ Expired"
	}
	switch fallback.Status {
	case uidsl.WidgetActionStatusResolved:
		reason := strings.TrimSpace(fallback.Reason)
		if reason == "" {
			reason = "Topic resolved"
		}
		return uidsl.WidgetActionStatusResolved, truncateText("✓ "+reason, 80)
	case uidsl.WidgetActionStatusSuperseded:
		return uidsl.WidgetActionStatusSuperseded, "Superseded"
	default:
		return uidsl.WidgetActionStatusExpired, "⏱ Expired"
	}
}

func buildResolvedDiscordChoiceRows(msg Message, deepLink string) []map[string]any {
	entries := extractDiscordWidgetChoiceEntries(msg.ID, msg.Widgets)
	var rows []map[string]any
	if len(entries) > 0 {
		btns := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			style := 2
			btnLabel := entry.Label
			if entry.WIdx >= 0 && entry.WIdx < len(msg.Widgets) && discordChoiceIsSelected(msg.Widgets[entry.WIdx].ActionState, entry.CIdx, entry.Label) {
				style = 3
				btnLabel = "✓ " + entry.Label
			}
			btns = append(btns, map[string]any{
				"type":      2,
				"style":     style,
				"label":     truncateText(btnLabel, 80),
				"custom_id": entry.CustomID,
				"disabled":  true,
			})
		}
		rows = append(rows, buildDiscordActionRow(btns)...)
	}
	summaryStatus, statusLabel := summarizeDiscordWidgetActionStatus(msg.Widgets)
	controls := []map[string]any{{
		"type":      2,
		"style":     2,
		"label":     statusLabel,
		"custom_id": fmt.Sprintf("fleet_noop:%d:%s", msg.ID, summaryStatus),
		"disabled":  true,
	}}
	if deepLink != "" {
		controls = append(controls, buildDiscordLinkButton(deepLink))
	}
	rows = append(rows, buildDiscordActionRow(controls)...)
	return rows
}

func buildDiscordLinkButton(deepLink string) map[string]any {
	return map[string]any{
		"type":  2,
		"style": 5,
		"label": "Open in Fleet",
		"url":   deepLink,
	}
}

func buildDiscordDismissButton(topicID string) map[string]any {
	return map[string]any{
		"type":      2,
		"style":     2,
		"label":     "Dismiss",
		"custom_id": "fleet_dismiss:" + topicID,
	}
}

func buildDiscordSnoozeButton(topicID string) map[string]any {
	return map[string]any{
		"type":      2,
		"style":     2,
		"label":     "Snooze 4h",
		"custom_id": "fleet_snooze:" + topicID,
	}
}

func buildDiscordMuteButton(topicID string) map[string]any {
	return map[string]any{
		"type":      2,
		"style":     2,
		"label":     "Mute",
		"custom_id": "fleet_mute:" + topicID,
	}
}

func buildDiscordActionRow(buttons []map[string]any) []map[string]any {
	if len(buttons) == 0 {
		return nil
	}
	if len(buttons) > 5 {
		buttons = buttons[:5]
	}
	return []map[string]any{{
		"type":       1,
		"components": buttons,
	}}
}

func buildDiscordMessageRows(choiceBtns []map[string]any, topicID string, includeDismiss, includeMuteControls, includeLink bool, deepLink string) []map[string]any {
	var rows []map[string]any
	if len(choiceBtns) > 0 {
		row1 := slices.Clone(choiceBtns)
		if len(row1) > 4 {
			row1 = row1[:4]
		}
		if !includeDismiss && includeLink && deepLink != "" && len(row1) < 5 {
			row1 = append(row1, buildDiscordLinkButton(deepLink))
			includeLink = false
		}
		rows = append(rows, buildDiscordActionRow(row1)...)
	}
	var controls []map[string]any
	cleanTopicID := strings.TrimSpace(topicID)
	if includeDismiss && cleanTopicID != "" {
		controls = append(controls, buildDiscordDismissButton(cleanTopicID))
		if includeMuteControls {
			controls = append(controls, buildDiscordSnoozeButton(cleanTopicID), buildDiscordMuteButton(cleanTopicID))
		}
	}
	if includeLink && deepLink != "" {
		controls = append(controls, buildDiscordLinkButton(deepLink))
	}
	if len(controls) > 0 {
		rows = append(rows, buildDiscordActionRow(controls)...)
	}
	return rows
}

const discordNotificationHeadlineMaxLen = 95

func extractNotificationHeadline(text string) string {
	maxLen := discordNotificationHeadlineMaxLen
	var fallback string
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		clean := strings.TrimSpace(line)
		if clean == "" {
			continue
		}
		if fallback == "" {
			fallback = clean
		}
		if strings.HasPrefix(clean, ">") {
			continue
		}
		clean = stripLeadingHeadlineMarkdown(clean)
		if clean != "" {
			return truncateText(strings.Join(strings.Fields(clean), " "), maxLen)
		}
	}
	if fallback != "" {
		return truncateText(strings.Join(strings.Fields(stripLeadingHeadlineMarkdown(fallback)), " "), maxLen)
	}
	return ""
}

func stripLeadingHeadlineMarkdown(s string) string {
	cur := strings.TrimSpace(s)
	for cur != "" {
		switch {
		case strings.HasPrefix(cur, "#"):
			cur = strings.TrimSpace(strings.TrimLeft(cur, "#"))
		case strings.HasPrefix(cur, ">"):
			cur = strings.TrimSpace(strings.TrimPrefix(cur, ">"))
		case strings.HasPrefix(cur, "- ") || strings.HasPrefix(cur, "* "):
			cur = strings.TrimSpace(cur[2:])
		default:
			cur = strings.Trim(cur, "*_`")
			return strings.TrimSpace(cur)
		}
	}
	return ""
}

func buildElicitationApprovalDiscordPayload(apr Approval, deepLink string) map[string]any {
	var ch MCPElicitationChallenge
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &ch)
	var descParts []string
	if t := strings.TrimSpace(cmp.Or(ch.Title, apr.Summary)); t != "" {
		descParts = append(descParts, "**"+t+"**")
	}
	if m := strings.TrimSpace(ch.Message); m != "" {
		descParts = append(descParts, m)
	}
	desc := truncateText(strings.Join(descParts, "\n\n"), 1800)
	buttons := make([]map[string]any, 0, min(len(ch.Options), 5))
	for _, opt := range ch.Options {
		if len(buttons) >= 5 {
			break
		}
		isDeny := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(opt.Value)), "DENY_")
		action, style := "approve", 1
		if isDeny {
			action, style = "deny", 4
		} else if len(buttons) == 0 || strings.EqualFold(opt.Value, "ALLOW_ONCE") {
			style = 3
		}
		customID := "fleet_apr:" + action + ":" + apr.ID
		if opt.Value != "" && len(customID)+1+len(opt.Value) <= 100 {
			customID += ":" + opt.Value
		}
		buttons = append(buttons, map[string]any{
			"type":      2,
			"style":     style,
			"label":     truncateText(cmp.Or(strings.TrimSpace(opt.Label), opt.Value), 80),
			"custom_id": customID,
		})
	}
	if len(buttons) == 0 {
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Allow once", "custom_id": "fleet_apr:approve:" + apr.ID + ":ALLOW_ONCE"},
			{"type": 2, "style": 4, "label": "Don't allow", "custom_id": "fleet_apr:deny:" + apr.ID + ":DENY_ONCE"},
		}
	}
	rows := buildDiscordActionRow(buttons)
	if deepLink != "" {
		rows = append(rows, map[string]any{
			"type":       1,
			"components": []map[string]any{buildDiscordLinkButton(deepLink)},
		})
	}
	toolLabel := cmp.Or(ch.FullToolName, apr.ToolName)
	headline := extractNotificationHeadline(fmt.Sprintf("Confirm %s — %s", toolLabel, cmp.Or(ch.Title, apr.Summary)))
	return map[string]any{
		"content": headline,
		"embeds": []map[string]any{{
			"title":       truncateText("MCP confirmation: "+toolLabel, 120),
			"description": desc,
			"color":       0x0ea5e9,
			"fields": []map[string]any{
				{"name": "Channel", "value": "#" + apr.ChannelID, "inline": true},
				{"name": "Server", "value": cmp.Or(ch.ServerName, apr.ServerName, "mcp"), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · ID " + apr.ID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
		"components": rows,
	}
}

func buildApprovalDiscordPayload(apr Approval, deepLink string) map[string]any {
	if apr.ToolName == MCPElicitationApprovalTool {
		return buildElicitationApprovalDiscordPayload(apr, deepLink)
	}
	desc := truncateText(strings.TrimSpace(apr.Summary), 350)
	fields := []map[string]any{
		{"name": "Channel", "value": "#" + apr.ChannelID, "inline": true},
		{"name": "Risk", "value": cmp.Or(apr.RiskLevel, "write"), "inline": true},
	}
	var buttons []map[string]any
	switch {
	case isWebOnlyApprovalRiskLevel(apr.RiskLevel):
		buttons = []map[string]any{
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	case apr.RiskLevel == "hitl_policy":
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Confirm", "custom_id": "fleet_apr:approve:" + apr.ID + ":" + HostExecScopeOnce},
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	case apr.UntrustedTurn || isOnceOnlyRiskLevel(apr.RiskLevel):
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Approve (once)", "custom_id": "fleet_apr:approve:" + apr.ID + ":" + HostExecScopeOnce},
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	default:
		domLabel := cmp.Or(apr.Domain, hitlDomainForRisk(apr.RiskLevel), "domain")
		scopeBtn := map[string]any{"type": 2, "style": 1, "label": fmt.Sprintf("Allow %s (session)", domLabel), "custom_id": "fleet_apr:approve:" + apr.ID + ":" + AuthGrantModeSession}
		if apr.TopicID != "" {
			scopeBtn = map[string]any{"type": 2, "style": 1, "label": fmt.Sprintf("Allow %s (topic)", domLabel), "custom_id": "fleet_apr:approve:" + apr.ID + ":" + AuthGrantModeTopic}
		}
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Approve", "custom_id": "fleet_apr:approve:" + apr.ID + ":" + HostExecScopeOnce},
			{"type": 2, "style": 1, "label": fmt.Sprintf("Allow %s (30m)", domLabel), "custom_id": "fleet_apr:approve:" + apr.ID + ":" + AuthGrantModeTTL30m},
			scopeBtn,
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	}
	if apr.ToolName == "host_exec" {
		if meta, ok := extractHostExecApprovalMeta(apr.ArgsJSON); ok {
			perm := "read-only"
			if meta.Writable {
				perm = "writable"
			}
			fields = append(fields,
				map[string]any{"name": "Scope", "value": fmt.Sprintf("%s · %s · %s", cmp.Or(meta.Tier, "tier1"), perm, cmp.Or(meta.Mount, meta.WorkDir, "default")), "inline": true},
			)
			if meta.Purpose != "" {
				fields = append(fields, map[string]any{"name": "Purpose", "value": truncateText(meta.Purpose, 200), "inline": false})
			}
			if meta.CommandPreview != "" {
				fields = append(fields, map[string]any{"name": "Command", "value": "`" + truncateText(meta.CommandPreview, 180) + "`", "inline": false})
			}
		}
	}
	if deepLink != "" {
		buttons = append(buttons, buildDiscordLinkButton(deepLink))
	}
	headline := extractNotificationHeadline(fmt.Sprintf("Approve %s — %s", apr.ToolName, apr.Summary))
	return map[string]any{
		"content": headline,
		"embeds": []map[string]any{{
			"title":       truncateText("Approval needed: "+apr.ToolName, 120),
			"description": desc,
			"color":       0xef4444,
			"fields":      fields,
			"footer":      map[string]string{"text": "Fleet Assistant · ID " + apr.ID},
			"timestamp":   time.Now().UTC().Format(time.RFC3339),
		}},
		"components": buildDiscordActionRow(buttons),
	}
}

func buildDecidedApprovalDiscordPayload(apr Approval, deepLink string) map[string]any {
	approved := apr.Status == "approved" || apr.Status == "executed"
	prefix := "❌ Denied: "
	color := 0x64748b
	if approved {
		prefix = "✅ Approved: "
		color = 0x22c55e
	}
	desc := truncateText(strings.TrimSpace(apr.Summary), 350)
	if apr.DecisionNote != "" {
		desc += "\n\n*" + truncateText(apr.DecisionNote, 120) + "*"
	}
	var rows []map[string]any
	if deepLink != "" {
		rows = buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})
	}
	out := map[string]any{
		"content": extractNotificationHeadline(prefix + apr.ToolName),
		"embeds": []map[string]any{{
			"title":       truncateText(prefix+apr.ToolName, 120),
			"description": desc,
			"color":       color,
			"fields": []map[string]any{
				{"name": "Channel", "value": "#" + apr.ChannelID, "inline": true},
				{"name": "Status", "value": apr.Status, "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · ID " + apr.ID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
		"components": []any{},
	}
	if len(rows) > 0 {
		out["components"] = rows
	}
	return out
}

func (e *Engine) discordUploadLimit() int64 {
	if e.discordMaxUploadBytes > 0 {
		return e.discordMaxUploadBytes
	}
	return defaultDiscordMaxUploadBytes
}

func extractWidgetFileRefs(widgets []WidgetPayload) []discordFileRef {
	seen := make(map[string]struct{})
	var refs []discordFileRef
	for _, w := range widgets {
		if w.Kind != "files" {
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			continue
		}
		rawFiles, ok := dataMap["files"].([]any)
		if !ok {
			continue
		}
		for _, item := range rawFiles {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := fm["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			name, _ := fm["name"].(string)
			var size int64
			switch v := fm["size_bytes"].(type) {
			case float64:
				size = int64(v)
			case int64:
				size = v
			case int:
				size = int64(v)
			}
			refs = append(refs, discordFileRef{ID: id, Name: name, Size: size})
		}
	}
	return refs
}

func (e *Engine) readDiscordUploadFile(ref discordFileRef, remainingBudget int64) (discordUploadFile, string, bool) {
	f, fh, err := e.OpenStoredFile(ref.ID)
	if err != nil {
		return discordUploadFile{}, cmp.Or(ref.Name, ref.ID), false
	}
	defer func() { _ = fh.Close() }()
	size := f.SizeBytes
	if size <= 0 {
		if st, sErr := fh.Stat(); sErr == nil {
			size = st.Size()
		}
	}
	label := fmt.Sprintf("%s (%s)", f.Name, formatByteSize(size))
	if remainingBudget <= 0 || size > remainingBudget {
		return discordUploadFile{}, label, false
	}
	data, err := io.ReadAll(io.LimitReader(fh, remainingBudget+1))
	if err != nil || int64(len(data)) > remainingBudget {
		return discordUploadFile{}, label, false
	}
	return discordUploadFile{
		ID:       f.ID,
		Name:     f.Name,
		MimeType: f.MimeType,
		Size:     int64(len(data)),
		Data:     data,
	}, "", true
}

func (e *Engine) collectDiscordFiles(widgets []WidgetPayload) ([]discordUploadFile, []string) {
	refs := extractWidgetFileRefs(widgets)
	if len(refs) == 0 {
		return nil, nil
	}
	limit := e.discordUploadLimit()
	budget := limit
	if limit > discordUploadSafetyMargin {
		budget = limit - discordUploadSafetyMargin
	}
	var totalBytes int64
	var uploads []discordUploadFile
	var skipped []string
	for _, ref := range refs {
		if len(uploads) >= discordMaxFilesPerMessage {
			label := cmp.Or(ref.Name, ref.ID)
			if ref.Size > 0 {
				label = fmt.Sprintf("%s (%s)", label, formatByteSize(ref.Size))
			}
			skipped = append(skipped, label)
			continue
		}
		uf, skipLabel, ok := e.readDiscordUploadFile(ref, budget-totalBytes)
		if !ok {
			skipped = append(skipped, skipLabel)
			continue
		}
		uploads = append(uploads, uf)
		totalBytes += uf.Size
	}
	return uploads, skipped
}

func buildDiscordAttachmentFallbackPayload(payload map[string]any, files []discordUploadFile, deepLink string) map[string]any {
	fb := maps.Clone(payload)
	if fb == nil {
		fb = make(map[string]any)
	}
	delete(fb, "attachments")
	labels := make([]string, 0, len(files))
	for _, f := range files {
		labels = append(labels, fmt.Sprintf("%s (%s)", f.Name, formatByteSize(f.Size)))
	}
	note := fmt.Sprintf("\n\n*Could not attach file(s) to Discord (%s) — [Open in Fleet Console](%s)*", strings.Join(labels, ", "), deepLink)
	base, _ := fb["content"].(string)
	if maxBase := 2000 - len(note) - 3; maxBase <= 0 {
		fb["content"] = truncateText(strings.TrimSpace(note), 1995)
	} else {
		if len(base) > maxBase {
			base = truncateText(base, maxBase)
		}
		fb["content"] = strings.TrimSpace(base + note)
	}
	return fb
}

func buildMirrorDiscordBody(content string, widgets []WidgetPayload, hasChoiceButtons bool) (string, []map[string]any, bool) {
	embeds, hasRichUI := widgetsToDiscordEmbeds(widgets, hasChoiceButtons)
	return strings.TrimSpace(content), embeds, hasRichUI
}

func resolvePingDiscordChannelID(cfg DiscordConfig, fallbackFleetCh string) string {
	if id := strings.TrimSpace(cfg.PingChannelID); id != "" {
		return id
	}
	return strings.TrimSpace(cfg.Channels[fallbackFleetCh])
}

func shouldSilentMirror(cfg DiscordConfig, proactive EventProactiveConfig, opts turnOptions) bool {
	if opts.TriggerSource == "discord" {
		return false
	}
	if opts.ProactiveDecision == "quiet_prep" || opts.ProactiveDecision == "fyi" {
		return true
	}
	if opts.TriggerSource == "heartbeat" || opts.TriggerSource == "event_digest" {
		return proactive.DigestPing == nil || !*proactive.DigestPing
	}
	if opts.TriggerSource == "web" || opts.TriggerSource == "chat" || opts.TriggerSource == "approval" || opts.TriggerSource == "" {
		return cfg.SilentWebMirrors == nil || *cfg.SilentWebMirrors
	}
	return cfg.PingChannelID != ""
}

func shouldSendPingByTriggerSourceCore(cfg DiscordConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time, ignoreQuiet bool) bool {
	quietNow := !ignoreQuiet && inQuietHours(eventsCfg, now)
	switch opts.TriggerSource {
	case "web", "chat", "":
		if opts.TurnStartedAt.IsZero() || webViewing {
			return false
		}
		minDur := time.Duration(max(cfg.AsyncPingMinSeconds, 1)) * time.Second
		return now.Sub(opts.TurnStartedAt) >= minDur
	case "agent_watch", "agent_handoff", "slack_delegation", "timer":
		return true
	case "event":
		return opts.EventType == "agent.transition" && !quietNow
	case "event_batch":
		if opts.ProactiveDecision == "escalate" {
			return true
		}
		return opts.ProactiveDecision == "suggest" && !quietNow
	case "heartbeat":
		if eventsCfg.Proactive.DigestPing != nil && *eventsCfg.Proactive.DigestPing {
			return true
		}
		return isBriefingTurnActionable(content, widgets) && !quietNow
	default:
		return false
	}
}

func shouldSendDiscordPingForTurn(cfg DiscordConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time) bool {
	return shouldSendDiscordPingForTurnCore(cfg, eventsCfg, opts, content, widgets, webViewing, now, false)
}

func shouldSendDiscordPingForTurnIgnoreQuiet(cfg DiscordConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time) bool {
	return shouldSendDiscordPingForTurnCore(cfg, eventsCfg, opts, content, widgets, webViewing, now, true)
}

func shouldSendDiscordPingForTurnCore(cfg DiscordConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time, ignoreQuiet bool) bool {
	if opts.TopicResolvedInTurn || cfg.PingChannelID == "" || opts.TriggerSource == "discord" || opts.ProactiveDecision == "quiet_prep" {
		return false
	}
	if opts.NotifyOnDone || len(opts.MatchedNotifyJobs) > 0 || opts.CriticalSystemAlert {
		return true
	}
	return shouldSendPingByTriggerSourceCore(cfg, eventsCfg, opts, content, widgets, webViewing, now, ignoreQuiet)
}

func (e *Engine) sendDiscordMirrorChunk(ctx context.Context, api *discordAPI, tok, discChannelID, deepLink string, payload map[string]any, attachments []discordUploadFile) (string, error) {
	if len(attachments) == 0 {
		return api.CreateMessage(ctx, tok, discChannelID, payload)
	}
	msgID, err := api.CreateMessageWithFiles(ctx, tok, discChannelID, payload, attachments)
	if err != nil {
		return api.CreateMessage(ctx, tok, discChannelID, buildDiscordAttachmentFallbackPayload(payload, attachments, deepLink))
	}
	return msgID, nil
}

func (e *Engine) activeTopicSlug(channelID, topicID string) string {
	if topicID == "" {
		return ""
	}
	chObj, err := e.store.GetChannel(channelID)
	if err != nil {
		return ""
	}
	ongoing, err := e.store.ListTopics(channelID, chObj.ContextEpoch, false)
	if err != nil || len(ongoing) <= 1 {
		return ""
	}
	for _, t := range ongoing {
		if t.ID == topicID && t.Slug != "" {
			return t.Slug
		}
	}
	return ""
}

func (e *Engine) mirrorWebUserPrompt(ctx context.Context, tok, fleetChID, discChannelID string, opts turnOptions, silent bool) {
	if opts.TriggerSource != "web" && opts.TriggerSource != "chat" {
		return
	}
	userText := strings.TrimSpace(opts.TriggerUserText)
	if userText == "" {
		return
	}
	singleLine := strings.Join(strings.Fields(userText), " ")
	payload := map[string]any{
		"content": "> **You:** " + truncateText(singleLine, 400),
	}
	if silent {
		payload["flags"] = discordFlagSuppressNotifications
	}
	msgID, err := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	if err != nil {
		e.log().Warn("discord mirror web user prompt failed", "channel_id", fleetChID, "err", err)
		return
	}
	if msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetChID, discChannelID, msgID), "channel_id", fleetChID)
		if opts.UserMessageID > 0 {
			e.warnErr("record external message ref failed", e.store.RecordExternalMessageRef("discord", msgID, opts.UserMessageID, fleetChID, opts.TopicID), "channel_id", fleetChID)
		}
	}
}

func (e *Engine) deferQuietHoursTurnPing(channelID string, assistantMsgID int64, content string, opts turnOptions, dec discordDeliveryDecision) {
	if e == nil || e.store == nil || !dec.DeferredByQuietHours || hasPingNotifyJob(opts.MatchedNotifyJobs) {
		return
	}
	if assistantMsgID > 0 && e.IsMessageRead(channelID, assistantMsgID) {
		return
	}
	priority := "normal"
	if dec.Urgent {
		priority = "urgent"
	}
	title := cmp.Or(extractNotificationHeadline(content), "#"+channelID+" update")
	body := truncateText(strings.TrimSpace(content), 300)
	if item, err := e.store.AddOutbox(channelID, priority, title, body); err == nil {
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: channelID, Data: item})
		e.logOutboxDeferredOnce(item)
	}
}

func (e *Engine) mirrorTurnToDiscord(ctx context.Context, cfg Config, ch Channel, opts turnOptions, assistantMsgID int64, content string, widgets []WidgetPayload) bool {
	if !cfg.Discord.Enabled || ch.ID == "events" {
		return false
	}
	now := time.Now()
	discChannelID := cfg.Discord.Channels[ch.ID]
	dec := e.resolveTurnDiscordDelivery(ctx, cfg, ch, opts, content, widgets, e.IsWebUserViewing(now), now)
	mirrorAllowed := dec.Mirror && discChannelID != ""
	sendPing := dec.SendPing
	if sendPing && opts.TriggerSource == "event_batch" && opts.ProactiveDecision == "suggest" && !opts.NotifyOnDone && !dec.Urgent && len(opts.MatchedNotifyJobs) == 0 {
		pCfg := normalizeEventProactiveConfig(cfg.Events.Proactive)
		if !e.allowGeneralPing(pCfg.MaxGeneralPingsHour, now) {
			sendPing = false
		}
	}
	e.deferQuietHoursTurnPing(ch.ID, assistantMsgID, content, opts, dec)
	if !mirrorAllowed && !sendPing {
		return false
	}
	e.suppressTurnPingIfRead(ctx, cfg, ch.ID, opts, assistantMsgID, mirrorAllowed, &sendPing, &dec)
	if !mirrorAllowed && !sendPing {
		return false
	}
	tok, err := e.resolveDiscordBotToken(ctx, cfg.Discord)
	if err != nil {
		return false
	}
	topicSlug := e.activeTopicSlug(ch.ID, opts.TopicID)
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, ch.ID, opts.TopicID, assistantMsgID)
	if mirrorAllowed {
		e.mirrorWebUserPrompt(ctx, tok, ch.ID, discChannelID, opts, dec.SilentMirror)
		mirrorMention := dec.MentionUser && !sendPing && !dec.SilentMirror
		e.deliverAssistantMirror(ctx, tok, ch.ID, opts, assistantMsgID, discChannelID, deepLink, topicSlug, content, widgets, dec.SilentMirror, mirrorMention)
	}
	pingSent := false
	if sendPing {
		pingSent = e.sendPingToDiscord(ctx, tok, ch.ID, opts, assistantMsgID, deepLink, topicSlug, content, widgets, dec.Urgent, dec.MentionUser)
	}
	return pingSent || (mirrorAllowed && !dec.SilentMirror)
}

func shouldIncludeDiscordDismiss(opts turnOptions) bool {
	if opts.TopicResolvedInTurn || strings.TrimSpace(opts.TopicID) == "" {
		return false
	}
	switch opts.TriggerSource {
	case "event_batch":
		return opts.ProactiveDecision == "suggest" || opts.ProactiveDecision == "escalate"
	case "heartbeat", "event_digest", "agent_watch", "agent_handoff", "slack_delegation", "timer", "notify_job":
		return true
	case "event":
		return opts.EventType == "agent.transition"
	default:
		return false
	}
}

func (e *Engine) deliverAssistantMirror(ctx context.Context, tok, fleetChID string, opts turnOptions, assistantMsgID int64, discChannelID, deepLink, topicSlug, content string, widgets []WidgetPayload, silent, mentionUser bool) {
	choiceBtns := extractDiscordChoiceButtons(assistantMsgID, widgets)
	bodyText, embeds, hasRichUI := buildMirrorDiscordBody(content, widgets, len(choiceBtns) > 0)
	attachments, skippedFiles := e.collectDiscordFiles(widgets)
	var out strings.Builder
	if mentionUser {
		if uid := strings.TrimSpace(e.Config().Discord.AuthorizedUserID); uid != "" {
			out.WriteString("<@" + uid + "> ")
		}
	}
	out.WriteString(bodyText)
	if len(skippedFiles) > 0 {
		fmt.Fprintf(&out, "\n\n*File(s) available in Fleet Console (%s)*", strings.Join(skippedFiles, ", "))
	}
	if topicSlug != "" {
		out.WriteString("\n-# $" + topicSlug)
	}
	includeDismiss := shouldIncludeDiscordDismiss(opts)
	includeLink := (hasRichUI || len(skippedFiles) > 0 || includeDismiss) && deepLink != ""
	components := buildDiscordMessageRows(choiceBtns, opts.TopicID, includeDismiss, false, includeLink, deepLink)
	chunks := splitDiscordContent(out.String(), 1900)
	if len(chunks) == 0 && (len(embeds) > 0 || len(attachments) > 0 || len(components) > 0) {
		chunks = []string{""}
	}
	e.deliverDiscordMirrorChunks(ctx, tok, fleetChID, opts.TopicID, assistantMsgID, discChannelID, deepLink, opts.ReplyToExternalID, chunks, embeds, components, attachments, silent)
}

func (e *Engine) sendPingToDiscord(ctx context.Context, tok, fleetChID string, opts turnOptions, assistantMsgID int64, deepLink, topicSlug, content string, widgets []WidgetPayload, urgent, mentionUser bool) bool {
	cfg := e.Config()
	pingChannelID := strings.TrimSpace(cfg.Discord.PingChannelID)
	if pingChannelID == "" {
		return false
	}
	headline := cmp.Or(extractNotificationHeadline(content), "Task update in #"+fleetChID)
	if mentionUser {
		if uid := strings.TrimSpace(cfg.Discord.AuthorizedUserID); uid != "" {
			headline = truncateText("<@"+uid+"> "+headline, 1950)
		}
	}
	full := strings.TrimSpace(content)
	footer := "#" + fleetChID
	if topicSlug != "" {
		footer += " · $" + topicSlug
	}
	if titles := matchedNotifyJobTitles(opts.MatchedNotifyJobs); titles != "" {
		footer += " · Notify: " + truncateText(titles, 64)
	}
	embedColor := 0x0284c7
	if urgent {
		embedColor = 0xef4444
	}
	payload := map[string]any{"content": headline}
	if (full != "" && full != headline) || len(opts.MatchedNotifyJobs) > 0 {
		payload["embeds"] = []map[string]any{{
			"description": truncateText(full, 280),
			"color":       embedColor,
			"footer":      map[string]string{"text": footer},
			"timestamp":   time.Now().UTC().Format(time.RFC3339),
		}}
	}
	choiceBtns := extractDiscordChoiceButtons(assistantMsgID, widgets)
	includeDismiss := strings.TrimSpace(opts.TopicID) != "" && (len(choiceBtns) > 0 || shouldIncludeDiscordDismiss(opts))
	includeMute := includeDismiss && e.hasTopicMuteSpec(opts.TopicID)
	components := buildDiscordMessageRows(choiceBtns, opts.TopicID, includeDismiss, includeMute, deepLink != "", deepLink)
	if len(components) > 0 {
		payload["components"] = components
	}
	pingMsgID, err := e.discordClient().CreateMessage(ctx, tok, pingChannelID, payload)
	e.warnErr("discord ping delivery failed", err, "channel_id", fleetChID, "ping_channel_id", pingChannelID)
	if err == nil && pingMsgID != "" && assistantMsgID > 0 {
		e.warnErr("record external ping ref failed", e.store.RecordExternalMessageRefWithMeta(ExternalMessageRef{
			Source:            "discord",
			ExternalID:        pingMsgID,
			ExternalChannelID: pingChannelID,
			MessageID:         assistantMsgID,
			ChannelID:         fleetChID,
			TopicID:           opts.TopicID,
			HasComponents:     len(components) > 0,
		}), "channel_id", fleetChID)
	}
	return err == nil
}

func (e *Engine) deliverDiscordMirrorChunks(ctx context.Context, tok, fleetChID, topicID string, assistantMsgID int64, discChannelID, deepLink, replyTo string, chunks []string, embeds, components []map[string]any, attachments []discordUploadFile, silent bool) {
	api := e.discordClient()
	for i, chunk := range chunks {
		payload := map[string]any{"content": chunk}
		if silent {
			payload["flags"] = discordFlagSuppressNotifications
		}
		if i == 0 && replyTo != "" {
			payload["message_reference"] = map[string]string{"message_id": replyTo}
		}
		var chunkAtts []discordUploadFile
		hasComponents := false
		if i == len(chunks)-1 {
			if len(embeds) > 0 {
				payload["embeds"] = embeds
			}
			if len(components) > 0 {
				payload["components"] = components
				hasComponents = true
			}
			chunkAtts = attachments
		}
		msgID, pErr := e.sendDiscordMirrorChunk(ctx, api, tok, discChannelID, deepLink, payload, chunkAtts)
		if pErr != nil {
			e.log().Warn("discord mirror chunk delivery failed", "channel_id", fleetChID, "chunk", i, "err", pErr)
			continue
		}
		if msgID != "" {
			e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetChID, discChannelID, msgID), "channel_id", fleetChID)
			if assistantMsgID > 0 {
				e.warnErr("record external message ref failed", e.store.RecordExternalMessageRefWithMeta(ExternalMessageRef{
					Source:            "discord",
					ExternalID:        msgID,
					ExternalChannelID: discChannelID,
					MessageID:         assistantMsgID,
					ChannelID:         fleetChID,
					TopicID:           topicID,
					HasComponents:     hasComponents,
				}), "channel_id", fleetChID)
			}
		}
	}
}

func (e *Engine) syncDiscordWidgetActionsAsync(ctx context.Context, msgs []Message, skipExternalID string) {
	if e == nil || e.store == nil || len(msgs) == 0 {
		return
	}
	copied := slices.Clone(msgs)
	e.spawnBG(ctx, 15*time.Second, func(bgCtx context.Context) {
		e.syncDiscordWidgetActions(bgCtx, copied, skipExternalID)
	})
}

func (e *Engine) syncDiscordWidgetActions(ctx context.Context, msgs []Message, skipExternalID string) {
	if e == nil || e.store == nil || len(msgs) == 0 {
		return
	}
	cfg := e.Config()
	if !cfg.Discord.Enabled {
		return
	}
	msgByID := make(map[int64]Message, len(msgs))
	msgIDs := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		if m.ID <= 0 {
			continue
		}
		if _, seen := msgByID[m.ID]; !seen {
			msgByID[m.ID] = m
			msgIDs = append(msgIDs, m.ID)
		}
	}
	if len(msgIDs) == 0 {
		return
	}
	refs, err := e.store.ListExternalMessageRefsByMessageIDs("discord", msgIDs)
	if err != nil || len(refs) == 0 {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(reqCtx, cfg.Discord)
	if err != nil || tok == "" {
		return
	}
	api := e.discordClient()
	cleanSkip := strings.TrimSpace(skipExternalID)
	for _, ref := range refs {
		if cleanSkip != "" && ref.ExternalID == cleanSkip {
			continue
		}
		msg, ok := msgByID[ref.MessageID]
		if !ok {
			continue
		}
		if !ref.HasComponents && !hasActionableChoiceWidgets(msg.Widgets) {
			continue
		}
		discChID := cmp.Or(strings.TrimSpace(ref.ExternalChannelID), strings.TrimSpace(cfg.Discord.Channels[ref.ChannelID]))
		if discChID == "" {
			continue
		}
		deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, msg.ChannelID, msg.TopicID, msg.ID)
		rows := buildResolvedDiscordChoiceRows(msg, deepLink)
		if editErr := api.EditMessage(reqCtx, tok, discChID, ref.ExternalID, map[string]any{"components": rows}); editErr != nil && !isDiscordNotFoundErr(editErr) {
			e.warnErr("discord widget action sync edit failed", editErr, "message_id", msg.ID, "discord_message_id", ref.ExternalID)
		}
	}
}

func (e *Engine) sendApprovalToDiscord(ctx context.Context, cfg Config, ch Channel, apr Approval) bool {
	if !cfg.Discord.Enabled {
		return false
	}
	discChannelID := resolvePingDiscordChannelID(cfg.Discord, ch.ID)
	if discChannelID == "" || (cfg.Discord.AllowApprovals != nil && !*cfg.Discord.AllowApprovals) {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(reqCtx, cfg.Discord)
	if err != nil {
		return false
	}
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, ch.ID, apr.TopicID, apr.MessageID)
	payload := buildApprovalDiscordPayload(apr, deepLink)
	msgID, err := e.discordClient().CreateMessage(reqCtx, tok, discChannelID, payload)
	if err != nil {
		e.log().Warn("discord approval delivery failed", "channel_id", ch.ID, "approval_id", apr.ID, "err", err)
		return false
	}
	if msgID != "" && discChannelID == cfg.Discord.Channels[ch.ID] {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(ch.ID, discChannelID, msgID), "channel_id", ch.ID)
	}
	return true
}

func buildOutboxDiscordPayload(item OutboxItem, deepLink string) map[string]any {
	title := cmp.Or(strings.TrimSpace(item.Title), "Assistant Notification")
	body := truncateText(strings.TrimSpace(item.Body), 1500)
	headline := extractNotificationHeadline(title + " — " + body)
	payload := map[string]any{
		"content": headline,
		"embeds": []map[string]any{{
			"title":       truncateText(title, 120),
			"description": body,
			"url":         deepLink,
			"color":       discordEmbedColor(Notification{Category: "outbox", Priority: item.Priority}),
			"fields": []map[string]any{
				{"name": "Channel", "value": "#" + item.ChannelID, "inline": true},
				{"name": "Priority", "value": cmp.Or(item.Priority, "normal"), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · Proactive alert"},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
	}
	if deepLink != "" {
		payload["components"] = buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})
	}
	return payload
}

func (e *Engine) sendOutboxToDiscord(ctx context.Context, cfg Config, item OutboxItem) bool {
	if !cfg.Discord.Enabled || item.ChannelID == "events" {
		return false
	}
	discChannelID := resolvePingDiscordChannelID(cfg.Discord, item.ChannelID)
	if discChannelID == "" {
		return false
	}
	tok, err := e.resolveDiscordBotToken(ctx, cfg.Discord)
	if err != nil {
		return false
	}
	deepLink := buildFleetDeepLink(cfg.Discord.FleetBaseURL, item.ChannelID)
	payload := buildOutboxDiscordPayload(item, deepLink)
	msgID, err := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	if err != nil {
		e.log().Warn("discord outbox delivery failed", "channel_id", item.ChannelID, "outbox_id", item.ID, "err", err)
		return false
	}
	if msgID != "" && discChannelID == cfg.Discord.Channels[item.ChannelID] {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(item.ChannelID, discChannelID, msgID), "channel_id", item.ChannelID)
	}
	return true
}

func (e *Engine) handleDiscordSlashCommand(ctx context.Context, tok, fleetCh, discChannelID, content string, replyParent *Message) bool {
	trimmed := strings.TrimSpace(content)
	if strings.EqualFold(trimmed, "/new") || strings.EqualFold(trimmed, "/reset") {
		if ch, err := e.resetChannelInternal(ctx, fleetCh, false, "discord"); err == nil {
			msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, buildContextClearedDiscordPayload(ch, "discord", false))
			e.warnErr("discord context cleared reply failed", pErr, "channel_id", fleetCh)
			if pErr == nil && msgID != "" {
				e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(ch.ID, discChannelID, msgID), "channel_id", ch.ID)
			}
		}
		return true
	}
	if strings.EqualFold(trimmed, "/topics") {
		e.handleDiscordTopicsCmd(ctx, tok, fleetCh, discChannelID)
		return true
	}
	if strings.EqualFold(trimmed, "/done") || strings.HasPrefix(strings.ToLower(trimmed), "/done ") {
		arg := strings.TrimSpace(trimmed[5:])
		e.handleDiscordDoneCmd(ctx, tok, fleetCh, discChannelID, arg)
		return true
	}
	if srcToks, dstTok, isMerge := parseMergeCommand(trimmed); isMerge {
		e.handleDiscordMergeCmd(ctx, tok, fleetCh, discChannelID, srcToks, dstTok, replyParent)
		return true
	}
	if action, scope, matched := parseDiscordAutoApproveCmd(content); matched {
		e.handleDiscordAutoApproveCmd(ctx, tok, fleetCh, discChannelID, action, scope)
		return true
	}
	if slot, value, matched := parseDiscordModelCmd(content); matched {
		e.handleDiscordModelCmd(ctx, tok, fleetCh, discChannelID, slot, value)
		return true
	}
	if arg, isLoc := parseDiscordLocationCmd(trimmed); isLoc {
		e.handleDiscordLocationCmd(ctx, tok, fleetCh, discChannelID, arg)
		return true
	}
	return false
}

func parseDiscordLocationCmd(trimmed string) (string, bool) {
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "/loc" || lower == "/location":
		return "", true
	case strings.HasPrefix(lower, "/loc "):
		return strings.TrimSpace(trimmed[5:]), true
	case strings.HasPrefix(lower, "/location "):
		return strings.TrimSpace(trimmed[10:]), true
	default:
		return "", false
	}
}

func (e *Engine) handleDiscordLocationCmd(ctx context.Context, tok, fleetCh, discChannelID, arg string) {
	var msg string
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "", "status":
		res := e.ResolveUserLocation(nil)
		if res.Available && res.Location != nil {
			msg = fmt.Sprintf("📍 **Location (%s):** %s\nTimezone: `%s` (%s)", res.Status, formatLocationSummary(res), res.Timezone, res.LocalTime)
		} else {
			msg = fmt.Sprintf("📍 **Location:** %s (not enabled)\nTip: `/loc <city or lat,lng>` to set, or `/loc clear` to remove.", res.Status)
		}
		if len(res.HomeAirports) > 0 {
			msg += "\nHome airports: `" + strings.Join(res.HomeAirports, ", ") + "`"
		}
	case "clear", "off":
		res, err := e.ClearUserLocation()
		switch {
		case err != nil:
			msg = "Failed to clear location: " + err.Error()
		case res.Status == "home_default":
			msg = fmt.Sprintf("📍 Cleared live/cached location (falling back to home default: %s).", formatLocationSummary(res))
		default:
			msg = "📍 Location sharing cleared."
		}
	default:
		loc, err := ParseLocationString(arg)
		if err != nil {
			msg = "Invalid location: " + err.Error()
		} else {
			loc.Source = "discord_manual"
			loc.Device = "discord"
			res, sErr := e.SetUserLocation(ctx, loc)
			if sErr != nil {
				msg = "Failed to save location: " + sErr.Error()
			} else {
				msg = fmt.Sprintf("📍 Location set: **%s**", formatLocationSummary(res))
			}
		}
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": msg})
	e.warnErr("discord /loc reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func (e *Engine) handleDiscordTopicsCmd(ctx context.Context, tok, fleetCh, discChannelID string) {
	topics, err := e.ListChannelTopics(fleetCh, false)
	if err != nil {
		return
	}
	var msg string
	if len(topics) == 0 {
		msg = fmt.Sprintf("No ongoing topics in `#%s`.", fleetCh)
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "**Ongoing topics in `#%s` (%d):**\n", fleetCh, len(topics))
		for _, t := range topics {
			fmt.Fprintf(&b, "- `$%s` — %s *(state: %s)*\n", t.Slug, t.Title, t.AttentionState)
		}
		b.WriteString("Tip: start with `$slug` to continue a topic, `/new <prompt>` for a fresh one, `/done $slug` to close, or `/merge $src $dst` to combine.")
		msg = b.String()
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": msg})
	e.warnErr("discord /topics reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func (e *Engine) handleDiscordDoneCmd(ctx context.Context, tok, fleetCh, discChannelID, arg string) {
	ch, err := e.store.GetChannel(fleetCh)
	if err != nil {
		return
	}
	topics, err := e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
	if err != nil || len(topics) == 0 {
		_, cErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": fmt.Sprintf("No ongoing topics in `#%s`.", fleetCh)})
		e.warnErr("discord /done empty reply failed", cErr, "channel_id", fleetCh)
		return
	}
	aliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	var target *Topic
	if clean := strings.TrimSpace(arg); clean != "" {
		target = resolveTopicByTokenWithAliases(topics, aliases, clean)
	} else {
		target = &topics[0]
	}
	if target == nil {
		_, cErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": fmt.Sprintf("Topic %q not found in `#%s`.", arg, fleetCh)})
		e.warnErr("discord /done not-found reply failed", cErr, "channel_id", fleetCh)
		return
	}
	done := TopicStatusDone
	if updated, uErr := e.UpdateChannelTopic(ctx, target.ID, TopicPatch{Status: &done}); uErr == nil {
		msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{
			"content": fmt.Sprintf("Marked `$%s` (%s) as done.", updated.Slug, updated.Title),
		})
		e.warnErr("discord /done reply failed", pErr, "channel_id", fleetCh)
		if pErr == nil && msgID != "" {
			e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
		}
	}
}

func (e *Engine) resolveDiscordTopicToken(fleetCh string, topics []Topic, aliases map[string]string, tok string) *Topic {
	if top := resolveTopicByTokenWithAliases(topics, aliases, tok); top != nil {
		return top
	}
	if top, err := e.store.FindTopicByRefAnyChannel(tok); err == nil && top != nil {
		return top
	}
	_ = fleetCh
	return nil
}

func (e *Engine) handleDiscordMergeCmd(ctx context.Context, tok, fleetCh, discChannelID string, srcToks []string, dstTok string, replyParent *Message) {
	ch, err := e.store.GetChannel(fleetCh)
	if err != nil {
		return
	}
	topics, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, true)
	aliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	var srcIDs []string
	for _, sTok := range srcToks {
		if s := e.resolveDiscordTopicToken(fleetCh, topics, aliases, sTok); s != nil {
			srcIDs = append(srcIDs, s.ID)
		}
	}
	if len(srcIDs) == 0 && len(srcToks) == 0 && replyParent != nil && replyParent.TopicID != "" {
		srcIDs = append(srcIDs, replyParent.TopicID)
	}
	dst := e.resolveDiscordTopicToken(fleetCh, topics, aliases, dstTok)
	var outMsg string
	if len(srcIDs) == 0 || dst == nil {
		outMsg = "Usage: `/merge $source [$source2 ...] $target` (or reply to a topic message with `/merge $target`)."
	} else if merged, mergedSources, mErr := e.MergeTopicsBatch(ctx, srcIDs, dst.ID, ""); mErr != nil {
		outMsg = fmt.Sprintf("Merge failed: %v", mErr)
	} else {
		slugs := make([]string, 0, len(mergedSources))
		for _, ms := range mergedSources {
			slugs = append(slugs, "`$"+ms.Slug+"`")
		}
		outMsg = fmt.Sprintf("Merged %s into `**$%s**` (%s).", strings.Join(slugs, ", "), merged.Slug, merged.Title)
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": outMsg})
	e.warnErr("discord /merge reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func parseDiscordAutoApproveCmd(content string) (action, scope string, matched bool) {
	fields := strings.Fields(strings.TrimSpace(content))
	if len(fields) == 0 || !isAutoApproveDirective(strings.ToLower(strings.TrimPrefix(fields[0], "/"))) || !strings.HasPrefix(fields[0], "/") {
		return "", "", false
	}
	rest := fields[1:]
	switch len(rest) {
	case 0:
		return "status", "all", true
	case 1:
		switch strings.ToLower(rest[0]) {
		case "status":
			return "status", "all", true
		case "on", "true", "enable":
			return "on", "global", true
		case "off", "false", "disable":
			return "off", "all", true
		case "discord":
			return "status", "discord", true
		}
	case 2:
		if strings.ToLower(rest[0]) == "discord" {
			switch strings.ToLower(rest[1]) {
			case "status":
				return "status", "discord", true
			case "on", "true", "enable":
				return "on", "discord", true
			case "off", "false", "disable":
				return "off", "discord", true
			}
		}
	}
	return "", "", false
}

func boolOnOff(v bool) string {
	if v {
		return "ON (HITL bypassed)"
	}
	return "OFF (HITL required)"
}

func buildAutoApproveDiscordPayload(chID, action, scope string, view ConfigView) map[string]any {
	title := "🛡️ Auto-Approve Status"
	color := 0x0284c7
	desc := "Current Human-in-the-Loop (HITL) bypass settings."
	switch action {
	case "on":
		title = "⚡ Auto-Approve Enabled"
		color = 0xf59e0b
		if scope == "discord" {
			desc = "Discord turns now **bypass HITL approvals** automatically (Web Console turns keep existing policy)."
		} else {
			desc = "All assistant turns (Web & Discord) now **bypass HITL tool and frontier escalation approvals** automatically."
		}
	case "off":
		title = "🛡️ Auto-Approve Disabled"
		color = 0x22c55e
		if scope == "discord" {
			desc = "Discord auto-approve disabled; Discord turns follow global policy."
		} else {
			desc = "Global and Discord auto-approve disabled; sensitive tools and frontier escalations require HITL approval."
		}
	}
	desc += "\n\nCommands: `/auto-approve on|off|status`, `/auto-approve discord on|off`, or prefix a message with `/auto-approve <prompt>` (alias `/yolo`) for a single turn."
	return map[string]any{
		"embeds": []map[string]any{{
			"title":       title,
			"description": desc,
			"color":       color,
			"fields": []map[string]any{
				{"name": "Global Auto-Approve", "value": boolOnOff(view.AutoApprove), "inline": true},
				{"name": "Discord Auto-Approve", "value": boolOnOff(view.Discord.AutoApprove), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · #" + chID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

func (e *Engine) handleDiscordAutoApproveCmd(ctx context.Context, tok, fleetCh, discChannelID, action, scope string) {
	var view ConfigView
	var err error
	switch action {
	case "on":
		val := true
		if scope == "discord" {
			view, err = e.SetAutoApprove(nil, &val)
		} else {
			view, err = e.SetAutoApprove(&val, nil)
		}
	case "off":
		val := false
		if scope == "discord" {
			view, err = e.SetAutoApprove(nil, &val)
		} else {
			view, err = e.SetAutoApprove(&val, &val)
		}
	default:
		view = e.ConfigView()
	}
	if err != nil {
		return
	}
	payload := buildAutoApproveDiscordPayload(fleetCh, action, scope, view)
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	e.warnErr("discord auto-approve reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func parseDiscordModelCmd(content string) (slot, value string, matched bool) {
	fields := strings.Fields(strings.TrimSpace(content))
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/model") {
		return "", "", false
	}
	rest := fields[1:]
	switch len(rest) {
	case 0:
		return "status", "", true
	case 1:
		if strings.EqualFold(rest[0], "status") || strings.EqualFold(rest[0], "list") {
			return "status", "", true
		}
		return "default_chat", rest[0], true
	case 2:
		slotName := strings.ToLower(strings.TrimSpace(rest[0]))
		switch slotName {
		case "default", "chat", "default_chat":
			return "default_chat", rest[1], true
		case "fast", "heartbeat", "frontier", "observer", "reflector", "decision":
			return slotName, rest[1], true
		case "routing", "routing_mode":
			return "routing_mode", rest[1], true
		}
	}
	return "", "", false
}

func buildModelUpdateForSlot(slot, value string) ModelUpdate {
	switch slot {
	case "default_chat":
		return ModelUpdate{DefaultChat: &value}
	case "fast":
		return ModelUpdate{Fast: &value}
	case "heartbeat":
		return ModelUpdate{Heartbeat: &value}
	case "frontier":
		return ModelUpdate{Frontier: &value}
	case "observer":
		return ModelUpdate{Observer: &value}
	case "reflector":
		return ModelUpdate{Reflector: &value}
	case "decision":
		return ModelUpdate{Decision: &value}
	case "routing_mode":
		return ModelUpdate{RoutingMode: &value}
	default:
		return ModelUpdate{}
	}
}

func buildModelDiscordPayload(chID, title, desc string, color int, view ConfigView) map[string]any {
	return map[string]any{
		"embeds": []map[string]any{{
			"title":       title,
			"description": desc + "\n\nCommands: `/model` (status), `/model <alias|slug>` (switch default chat model), or `/model <fast|heartbeat|frontier|observer|reflector|decision|routing> <value>`.",
			"color":       color,
			"fields": []map[string]any{
				{"name": "Default Chat", "value": "`" + view.Models.DefaultChat + "`", "inline": true},
				{"name": "Fast / Heartbeat", "value": fmt.Sprintf("`%s` / `%s`", view.Models.Fast, view.Models.Heartbeat), "inline": true},
				{"name": "Frontier (Routing)", "value": fmt.Sprintf("`%s` (`%s`)", view.Models.Frontier, view.Routing.Mode), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · #" + chID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

func (e *Engine) handleDiscordModelCmd(ctx context.Context, tok, fleetCh, discChannelID, slot, value string) {
	var payload map[string]any
	if slot == "status" {
		view := e.ConfigView()
		payload = buildModelDiscordPayload(fleetCh, "Assistant Models", "Current persistent model slots in `assistant.json`.", 0x3B82F6, view)
	} else {
		view, err := e.UpdateModels(ctx, buildModelUpdateForSlot(slot, value), true)
		if err != nil {
			payload = buildModelDiscordPayload(fleetCh, "Model Switch Failed", fmt.Sprintf("Could not update `%s` to `%s`: %v", slot, value, err), 0xEF4444, e.ConfigView())
		} else {
			payload = buildModelDiscordPayload(fleetCh, "Assistant Model Updated", fmt.Sprintf("Updated `%s` in `assistant.json`.", slot), 0x22C55E, view)
		}
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	e.warnErr("discord /model reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func buildContextClearedDiscordPayload(ch Channel, origin string, clearHistory bool) map[string]any {
	var desc string
	switch {
	case origin == "discord":
		desc = "Conversation context was cleared in **Discord**. Messages above this note are no longer part of active context.\n\n*Discord history and long-term memory are preserved.*"
	case clearHistory:
		desc = "Conversation context and Fleet Console thread were cleared in **Fleet Console**. Messages above this note are no longer part of active context.\n\n*Discord history and long-term memory are preserved.*"
	default:
		desc = "Conversation context was cleared in **Fleet Console**. Messages above this note are no longer part of active context.\n\n*Discord history and long-term memory are preserved.*"
	}
	return map[string]any{
		"flags": discordFlagSuppressNotifications,
		"embeds": []map[string]any{{
			"title":       "🧹 Context Cleared — New Conversation",
			"description": desc,
			"color":       0x8b5cf6,
			"footer":      map[string]string{"text": fmt.Sprintf("Fleet Assistant · #%s · Context #%d", ch.ID, ch.ContextEpoch)},
			"timestamp":   time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

func (e *Engine) postDiscordContextCleared(ctx context.Context, cfg Config, ch Channel, origin string, clearHistory bool) {
	if !cfg.Discord.Enabled {
		return
	}
	discChannelID := cfg.Discord.Channels[ch.ID]
	if discChannelID == "" {
		return
	}
	postCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(postCtx, cfg.Discord)
	if err != nil {
		return
	}
	payload := buildContextClearedDiscordPayload(ch, origin, clearHistory)
	msgID, pErr := e.discordClient().CreateMessage(postCtx, tok, discChannelID, payload)
	e.warnErr("discord context cleared delivery failed", pErr, "channel_id", ch.ID)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(ch.ID, discChannelID, msgID), "channel_id", ch.ID)
	}
}

func sanitizeFleetChannelID(name string) string {
	raw := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "#")))
	var b strings.Builder
	prevDash := false
	for _, r := range raw {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if valid {
			b.WriteRune(r)
			prevDash = false
			continue
		}
		if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

func resolveDiscordGuildID(ctx context.Context, api *discordAPI, tok string, cfg DiscordConfig) (string, error) {
	if cfg.GuildID != "" {
		return cfg.GuildID, nil
	}
	guilds, err := api.GetCurrentUserGuilds(ctx, tok)
	if err != nil {
		return "", err
	}
	switch len(guilds) {
	case 0:
		return "", newErr("Discord bot is not in any server yet; invite the bot to your server first", http.StatusBadRequest)
	case 1:
		return guilds[0].ID, nil
	default:
		choices := make([]string, 0, len(guilds))
		for _, g := range guilds {
			choices = append(choices, fmt.Sprintf("%s (%s)", cmp.Or(g.Name, "server"), g.ID))
		}
		return "", newErr("Discord bot is in multiple servers ("+strings.Join(choices, ", ")+"); set discord.guild_id", http.StatusBadRequest)
	}
}

func ensureDiscordCategory(ctx context.Context, api *discordAPI, tok, guildID, categoryName string, guildChannels []discordChannel) (discordChannel, error) {
	for _, ch := range guildChannels {
		if ch.Type == 4 && strings.EqualFold(strings.TrimSpace(ch.Name), categoryName) {
			return ch, nil
		}
	}
	return api.CreateGuildChannel(ctx, tok, guildID, map[string]any{
		"name": categoryName,
		"type": 4,
	})
}

func indexGuildChannels(guildChannels []discordChannel, categoryID string) (map[string]discordChannel, map[string]discordChannel) {
	byID := make(map[string]discordChannel, len(guildChannels))
	catTextBySlug := make(map[string]discordChannel)
	for _, dc := range guildChannels {
		byID[dc.ID] = dc
		if dc.Type == 0 && dc.ParentID == categoryID {
			if slug := sanitizeFleetChannelID(dc.Name); slug != "" {
				if _, exists := catTextBySlug[slug]; !exists {
					catTextBySlug[slug] = dc
				}
			}
		}
	}
	return byID, catTextBySlug
}

func ensureDiscordPingChannel(
	ctx context.Context,
	api *discordAPI,
	tok, guildID, categoryID string,
	cfg DiscordConfig,
	byID, catTextBySlug map[string]discordChannel,
	guildChannels []discordChannel,
) (string, []discordChannel, bool, error) {
	if cfg.PingChannelID != "" {
		if _, ok := byID[cfg.PingChannelID]; ok {
			return cfg.PingChannelID, guildChannels, false, nil
		}
	}
	pingSlug := cmp.Or(cfg.PingChannelName, DefaultDiscordPingChannelName)
	if existing, ok := catTextBySlug[pingSlug]; ok {
		return existing.ID, guildChannels, false, nil
	}
	created, err := api.CreateGuildChannel(ctx, tok, guildID, map[string]any{
		"name":      pingSlug,
		"type":      0,
		"parent_id": categoryID,
		"topic":     "Fleet Assistant — High-signal alerts, approvals & done pings (keep unmuted)",
	})
	if err != nil {
		return "", guildChannels, false, err
	}
	byID[created.ID] = created
	catTextBySlug[pingSlug] = created
	guildChannels = append(guildChannels, created)
	return created.ID, guildChannels, true, nil
}

// SyncDiscordChannels reconciles Fleet channels and Discord server channels under the configured category.
func (e *Engine) SyncDiscordChannels(ctx context.Context) (DiscordSyncResult, error) {
	e.discordSyncMu.Lock()
	defer e.discordSyncMu.Unlock()

	cfg := normalizeDiscordConfig(e.Config().Discord)
	if !cfg.Enabled {
		return DiscordSyncResult{}, newErr("discord bot is disabled", http.StatusBadRequest)
	}
	if err := ValidateDiscordConfig(cfg); err != nil {
		return DiscordSyncResult{}, err
	}
	tok, err := e.resolveDiscordBotToken(ctx, cfg)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	api := e.discordClient()
	guildID, err := resolveDiscordGuildID(ctx, api, tok, cfg)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	guildChannels, err := api.GetGuildChannels(ctx, tok, guildID)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	cat, err := ensureDiscordCategory(ctx, api, tok, guildID, cfg.CategoryName, guildChannels)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	e.discordMu.Lock()
	e.discordCategoryID = cat.ID
	e.discordMu.Unlock()

	byID, catTextBySlug := indexGuildChannels(guildChannels, cat.ID)
	pingChannelID, guildChannels, pingCreated, pErr := ensureDiscordPingChannel(ctx, api, tok, guildID, cat.ID, cfg, byID, catTextBySlug, guildChannels)
	if pErr != nil {
		return DiscordSyncResult{}, pErr
	}

	nextMap := maps.Clone(cfg.Channels)
	if nextMap == nil {
		nextMap = make(map[string]string)
	}
	res := DiscordSyncResult{
		GuildID:       guildID,
		CategoryID:    cat.ID,
		CategoryName:  cmp.Or(cat.Name, cfg.CategoryName),
		PingChannelID: pingChannelID,
	}
	if pingCreated {
		res.CreatedInDiscord = append(res.CreatedInDiscord, cfg.PingChannelName)
	}

	var sErr error
	guildChannels, sErr = e.syncFleetToDiscord(ctx, api, tok, guildID, cat.ID, byID, catTextBySlug, guildChannels, nextMap, &res)
	if sErr != nil {
		return DiscordSyncResult{}, sErr
	}
	e.syncDiscordToFleet(cat.ID, pingChannelID, cfg.PingChannelName, guildChannels, nextMap, &res)

	res.Channels = maps.Clone(nextMap)
	if guildID != cfg.GuildID || pingChannelID != cfg.PingChannelID || !maps.Equal(nextMap, cfg.Channels) {
		if pErr := e.persistDiscordMapping(guildID, pingChannelID, nextMap); pErr != nil {
			return DiscordSyncResult{}, pErr
		}
	}
	if len(res.CreatedInFleet) > 0 {
		e.publishEvent(StreamEvent{Type: "channels_updated"})
	}
	return res, nil
}

func (e *Engine) syncFleetToDiscord(
	ctx context.Context,
	api *discordAPI,
	tok, guildID, categoryID string,
	byID, catTextBySlug map[string]discordChannel,
	guildChannels []discordChannel,
	nextMap map[string]string,
	res *DiscordSyncResult,
) ([]discordChannel, error) {
	fleetChannels, err := e.store.ListChannels()
	if err != nil {
		return nil, err
	}
	for _, fch := range fleetChannels {
		if fch.ID == "events" {
			continue
		}
		if existingID := nextMap[fch.ID]; existingID != "" {
			if _, ok := byID[existingID]; ok {
				continue
			}
		}
		if adopted, ok := catTextBySlug[fch.ID]; ok {
			nextMap[fch.ID] = adopted.ID
			res.AdoptedInDiscord = append(res.AdoptedInDiscord, fch.ID)
			continue
		}
		payload := map[string]any{
			"name":      fch.ID,
			"type":      0,
			"parent_id": categoryID,
		}
		if desc := strings.TrimSpace(fch.Description); desc != "" {
			payload["topic"] = truncateText(desc, 1024)
		}
		created, cErr := api.CreateGuildChannel(ctx, tok, guildID, payload)
		if cErr != nil {
			return nil, cErr
		}
		nextMap[fch.ID] = created.ID
		byID[created.ID] = created
		catTextBySlug[fch.ID] = created
		guildChannels = append(guildChannels, created)
		res.CreatedInDiscord = append(res.CreatedInDiscord, fch.ID)
	}
	return guildChannels, nil
}

func (e *Engine) syncDiscordToFleet(
	categoryID, pingChannelID, pingChannelName string,
	guildChannels []discordChannel,
	nextMap map[string]string,
	res *DiscordSyncResult,
) {
	mappedDiscordIDs := make(map[string]bool, len(nextMap)+1)
	if pingChannelID != "" {
		mappedDiscordIDs[pingChannelID] = true
	}
	for _, id := range nextMap {
		mappedDiscordIDs[id] = true
	}
	for _, dc := range guildChannels {
		if dc.Type != 0 || dc.ParentID != categoryID || mappedDiscordIDs[dc.ID] {
			continue
		}
		slug := sanitizeFleetChannelID(dc.Name)
		if slug == "" || slug == "events" || slug == pingChannelName || nextMap[slug] != "" || e.store.IsChannelDeleted(slug) {
			continue
		}
		if _, uErr := e.store.UpsertChannel(slug, "#"+slug, dc.Topic, ""); uErr != nil {
			continue
		}
		nextMap[slug] = dc.ID
		mappedDiscordIDs[dc.ID] = true
		res.CreatedInFleet = append(res.CreatedInFleet, slug)
	}
}
