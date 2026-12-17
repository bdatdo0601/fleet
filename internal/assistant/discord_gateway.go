package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/ws"
)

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
			"os":      discordIdentifyOS(),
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
	for _, mappedID := range cfg.Channels {
		if mappedID == dc.ID {
			return
		}
	}
	if sanitizeFleetChannelID(dc.Name) == "pings" && cfg.Channels["pings"] == "" {
		return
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
