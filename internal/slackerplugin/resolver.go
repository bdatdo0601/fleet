package slackerplugin

import (
	"cmp"
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultIdentityCacheTTL = 7 * 24 * time.Hour
	defaultIdentityNegTTL   = 5 * time.Minute
	identityLookupTimeout   = 3 * time.Second
)

var (
	inlineUserMentionRE    = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|([^>]+))?>`)
	inlineChannelMentionRE = regexp.MustCompile(`<#([CGD][A-Z0-9]+)(?:\|([^>]+))?>`)
)

type resolveFlight struct {
	done chan struct{}
	val  any
}

// IdentityResolver provides write-through SQLite caching for Slack user and channel identities,
// deduplicating concurrent misses and rate-limiting failed lookups.
type IdentityResolver struct {
	store  *Store
	slack  *SlackClient
	ttl    time.Duration
	negTTL time.Duration
	nowFn  func() time.Time

	mu       sync.Mutex
	inFlight map[string]*resolveFlight
	negCache map[string]time.Time
}

// NewIdentityResolver constructs an IdentityResolver backed by store and slack.
func NewIdentityResolver(store *Store, slack *SlackClient) *IdentityResolver {
	return &IdentityResolver{
		store:    store,
		slack:    slack,
		ttl:      defaultIdentityCacheTTL,
		negTTL:   defaultIdentityNegTTL,
		nowFn:    time.Now,
		inFlight: make(map[string]*resolveFlight),
		negCache: make(map[string]time.Time),
	}
}

func (r *IdentityResolver) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *IdentityResolver) isFresh(updatedAt string) bool {
	if strings.TrimSpace(updatedAt) == "" {
		return false
	}
	ttl := defaultIdentityCacheTTL
	if r != nil && r.ttl > 0 {
		ttl = r.ttl
	}
	t, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		t, err = time.Parse(time.RFC3339, updatedAt)
		if err != nil {
			return false
		}
	}
	return r.now().Sub(t) < ttl
}

func (r *IdentityResolver) isNegCached(key string) bool {
	if r == nil {
		return false
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	exp, ok := r.negCache[key]
	if !ok {
		return false
	}
	if !now.Before(exp) {
		delete(r.negCache, key)
		return false
	}
	return true
}

func (r *IdentityResolver) setNegCached(key string) {
	if r == nil {
		return
	}
	negTTL := defaultIdentityNegTTL
	if r.negTTL > 0 {
		negTTL = r.negTTL
	}
	r.mu.Lock()
	if r.negCache == nil {
		r.negCache = make(map[string]time.Time)
	}
	r.negCache[key] = r.now().Add(negTTL)
	r.mu.Unlock()
}

func (r *IdentityResolver) clearNegCached(key string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.negCache, key)
	r.mu.Unlock()
}

func (r *IdentityResolver) doSingleflight(ctx context.Context, key string, fn func() any) any {
	if r == nil {
		return fn()
	}
	r.mu.Lock()
	if r.inFlight == nil {
		r.inFlight = make(map[string]*resolveFlight)
	}
	if fl, ok := r.inFlight[key]; ok {
		r.mu.Unlock()
		select {
		case <-fl.done:
			return fl.val
		case <-ctx.Done():
			return nil
		}
	}
	fl := &resolveFlight{done: make(chan struct{})}
	r.inFlight[key] = fl
	r.mu.Unlock()

	val := fn()

	r.mu.Lock()
	fl.val = val
	delete(r.inFlight, key)
	close(fl.done)
	r.mu.Unlock()
	return val
}

func boundedLookupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, identityLookupTimeout)
}

func accountFallbackUser(rt AccountRuntime, userID string) CachedSlackUser {
	acct := cmp.Or(strings.TrimSpace(rt.ID), DefaultAccountID)
	switch {
	case rt.AuthorizedUserID != "" && userID == rt.AuthorizedUserID && rt.AuthorizedUser != "":
		return CachedSlackUser{
			Account:     acct,
			UserID:      userID,
			Username:    rt.AuthorizedUser,
			DisplayName: rt.AuthorizedUser,
		}
	case rt.BotUserID != "" && userID == rt.BotUserID && rt.BotUser != "":
		return CachedSlackUser{
			Account:     acct,
			UserID:      userID,
			Username:    rt.BotUser,
			DisplayName: rt.BotUser,
			IsBot:       true,
		}
	default:
		return CachedSlackUser{Account: acct, UserID: userID}
	}
}

func (r *IdentityResolver) fetchAndCacheUser(ctx context.Context, rt AccountRuntime, acct, uid string) (CachedSlackUser, bool) {
	key := "user:" + acct + ":" + uid
	if r.isNegCached(key) {
		return CachedSlackUser{}, false
	}
	res := r.doSingleflight(ctx, key, func() any {
		lCtx, cancel := boundedLookupContext(ctx)
		defer cancel()
		prof, err := r.slack.FetchUserProfile(lCtx, rt.Tokens.UserToken, uid)
		if err != nil {
			r.setNegCached(key)
			return nil
		}
		u := CachedSlackUser{
			Account:     acct,
			UserID:      uid,
			Username:    prof.Username,
			DisplayName: prof.DisplayName,
			RealName:    prof.RealName,
			IsBot:       prof.IsBot,
		}
		if !hasNonEmptyUserName(u) {
			r.setNegCached(key)
			return nil
		}
		r.clearNegCached(key)
		if r.store != nil {
			_ = r.store.UpsertSlackUser(u)
		}
		return u
	})
	u, ok := res.(CachedSlackUser)
	return u, ok && u.UserID != ""
}

// ResolveUser returns cached or live Slack user metadata for userID, caching successes in slacker.db.
func (r *IdentityResolver) ResolveUser(ctx context.Context, rt AccountRuntime, userID string) CachedSlackUser {
	uid := strings.TrimSpace(userID)
	acct := cmp.Or(strings.TrimSpace(rt.ID), DefaultAccountID)
	if uid == "" {
		return CachedSlackUser{Account: acct}
	}

	var stale CachedSlackUser
	hasStale := false
	if r != nil && r.store != nil {
		if u, ok, err := r.store.GetSlackUser(acct, uid); err == nil && ok {
			hasStale = true
			stale = u
			if hasNonEmptyUserName(u) && r.isFresh(u.UpdatedAt) {
				return u
			}
		}
	}

	if r != nil && r.slack != nil && rt.Tokens.UserToken != "" {
		if u, ok := r.fetchAndCacheUser(ctx, rt, acct, uid); ok {
			return u
		}
	}
	if hasStale && hasNonEmptyUserName(stale) {
		return stale
	}
	return accountFallbackUser(rt, uid)
}

func hasNonEmptyUserName(u CachedSlackUser) bool {
	return strings.TrimSpace(u.DisplayName) != "" || strings.TrimSpace(u.RealName) != "" || strings.TrimSpace(u.Username) != ""
}

// ResolveUserName returns the best display name for userID, falling back to fallback or userID.
func (r *IdentityResolver) ResolveUserName(ctx context.Context, rt AccountRuntime, userID, fallback string) string {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return strings.TrimSpace(fallback)
	}
	u := r.ResolveUser(ctx, rt, uid)
	if name := cmp.Or(strings.TrimSpace(u.DisplayName), strings.TrimSpace(u.RealName), strings.TrimSpace(u.Username)); name != "" {
		return name
	}
	return cmp.Or(strings.TrimSpace(fallback), uid)
}

func slackChannelTypeFromDetails(details SlackChannelDetails, hintType string) string {
	switch {
	case details.IsIM:
		return "im"
	case details.IsMPIM:
		return "mpim"
	case details.IsGroup:
		return "group"
	case details.IsChannel:
		return "channel"
	default:
		return hintType
	}
}

func (r *IdentityResolver) fetchAndCacheChannel(ctx context.Context, rt AccountRuntime, acct, cid, hintType string) (CachedSlackChannel, bool) {
	key := "chan:" + acct + ":" + cid
	if r.isNegCached(key) {
		return CachedSlackChannel{}, false
	}
	res := r.doSingleflight(ctx, key, func() any {
		lCtx, cancel := boundedLookupContext(ctx)
		defer cancel()
		details, err := r.slack.FetchChannelDetails(lCtx, rt.Tokens.UserToken, cid)
		if err != nil {
			r.setNegCached(key)
			return nil
		}
		chType := slackChannelTypeFromDetails(details, hintType)
		name := strings.TrimPrefix(strings.TrimSpace(details.Name), "#")
		dmUserID := strings.TrimSpace(details.User)
		if chType == "im" && dmUserID != "" {
			if pn := r.ResolveUser(ctx, rt, dmUserID).PreferredName(); pn != "" && pn != dmUserID {
				name = pn
			}
		}
		ch := CachedSlackChannel{
			Account:     acct,
			ChannelID:   cid,
			Name:        name,
			ChannelType: chType,
			IsPrivate:   details.IsPrivate || details.IsIM || details.IsMPIM || details.IsGroup,
			DMUserID:    dmUserID,
		}
		if ch.Name == "" && ch.DMUserID == "" {
			r.setNegCached(key)
			return nil
		}
		r.clearNegCached(key)
		if r.store != nil {
			_ = r.store.UpsertSlackChannel(ch)
		}
		return ch
	})
	ch, ok := res.(CachedSlackChannel)
	return ch, ok && ch.ChannelID != ""
}

// ResolveChannel returns cached or live Slack channel/DM metadata for channelID.
func (r *IdentityResolver) ResolveChannel(ctx context.Context, rt AccountRuntime, channelID, channelTypeHint string) CachedSlackChannel {
	cid := strings.TrimSpace(channelID)
	acct := cmp.Or(strings.TrimSpace(rt.ID), DefaultAccountID)
	hintType := strings.ToLower(strings.TrimSpace(channelTypeHint))
	if cid == "" {
		return CachedSlackChannel{Account: acct, ChannelType: hintType}
	}

	var stale CachedSlackChannel
	hasStale := false
	if r != nil && r.store != nil {
		if ch, ok, err := r.store.GetSlackChannel(acct, cid); err == nil && ok {
			hasStale = true
			stale = ch
			if strings.TrimSpace(ch.Name) != "" && r.isFresh(ch.UpdatedAt) {
				return ch
			}
		}
		if mapped, ok, err := r.store.FindChannel(acct, cid); err == nil && ok && strings.TrimSpace(mapped.ChannelName) != "" {
			ch := CachedSlackChannel{Account: acct, ChannelID: cid, Name: mapped.ChannelName, ChannelType: hintType}
			_ = r.store.UpsertSlackChannel(ch)
			return ch
		}
	}

	if r != nil && r.slack != nil && rt.Tokens.UserToken != "" {
		if ch, ok := r.fetchAndCacheChannel(ctx, rt, acct, cid, hintType); ok {
			return ch
		}
	}
	if hasStale {
		return stale
	}
	return CachedSlackChannel{Account: acct, ChannelID: cid, ChannelType: hintType}
}

// RememberDMChannel passively stores a DM channel <-> user name mapping in slacker.db.
func (r *IdentityResolver) RememberDMChannel(account, channelID, dmUserID, dmUserName string) {
	if r == nil || r.store == nil || strings.TrimSpace(channelID) == "" {
		return
	}
	cleanName := strings.TrimSpace(dmUserName)
	if cleanName == "" || cleanName == strings.TrimSpace(dmUserID) {
		return
	}
	_ = r.store.UpsertSlackChannel(CachedSlackChannel{
		Account:     account,
		ChannelID:   channelID,
		Name:        cleanName,
		ChannelType: "im",
		IsPrivate:   true,
		DMUserID:    strings.TrimSpace(dmUserID),
	})
}

// CacheChannelList bulk-caches workspace channel metadata in slacker.db.
func (r *IdentityResolver) CacheChannelList(account string, channels []SlackChannelInfo) {
	if r == nil || r.store == nil || len(channels) == 0 {
		return
	}
	acct := cmp.Or(strings.TrimSpace(account), DefaultAccountID)
	batch := make([]CachedSlackChannel, 0, len(channels))
	for _, ch := range channels {
		if strings.TrimSpace(ch.ID) == "" {
			continue
		}
		chType := "channel"
		if ch.IsPrivate {
			chType = "group"
		}
		batch = append(batch, CachedSlackChannel{
			Account:     acct,
			ChannelID:   ch.ID,
			Name:        ch.Name,
			ChannelType: chType,
			IsPrivate:   ch.IsPrivate,
		})
	}
	_ = r.store.UpsertSlackChannels(batch)
}

// CacheAccountIdentities persists known authorized/bot user identities from AccountMeta into slack_users.
func (r *IdentityResolver) CacheAccountIdentities(meta AccountMeta) {
	if r == nil || r.store == nil {
		return
	}
	acct := cmp.Or(strings.TrimSpace(meta.ID), DefaultAccountID)
	var users []CachedSlackUser
	if meta.AuthorizedUserID != "" && meta.AuthorizedUser != "" {
		users = append(users, CachedSlackUser{
			Account:     acct,
			UserID:      meta.AuthorizedUserID,
			Username:    meta.AuthorizedUser,
			DisplayName: meta.AuthorizedUser,
		})
	}
	if meta.BotUserID != "" && meta.BotUser != "" {
		users = append(users, CachedSlackUser{
			Account:     acct,
			UserID:      meta.BotUserID,
			Username:    meta.BotUser,
			DisplayName: meta.BotUser,
			IsBot:       true,
		})
	}
	if len(users) > 0 {
		_ = r.store.UpsertSlackUsers(users)
	}
}

// ResolveTextMentions rewrites Slack <@U...> and <#C...> tokens into @name and #channel-name
// while leaving broadcast tokens (<!here>, <!channel>, <!everyone>) and URLs untouched.
func (r *IdentityResolver) ResolveTextMentions(ctx context.Context, rt AccountRuntime, text string) string {
	if text == "" {
		return ""
	}
	acct := cmp.Or(strings.TrimSpace(rt.ID), DefaultAccountID)
	out := inlineUserMentionRE.ReplaceAllStringFunc(text, func(match string) string {
		parts := inlineUserMentionRE.FindStringSubmatch(match)
		if len(parts) < 2 {
			return match
		}
		uid := parts[1]
		label := ""
		if len(parts) > 2 {
			label = strings.TrimSpace(parts[2])
		}
		if label != "" {
			if r != nil && r.store != nil {
				_ = r.store.UpsertSlackUser(CachedSlackUser{
					Account:     acct,
					UserID:      uid,
					Username:    label,
					DisplayName: label,
				})
			}
			return "@" + strings.TrimPrefix(label, "@")
		}
		name := r.ResolveUserName(ctx, rt, uid, "")
		if name == "" || name == uid {
			return match
		}
		return "@" + strings.TrimPrefix(name, "@")
	})

	out = inlineChannelMentionRE.ReplaceAllStringFunc(out, func(match string) string {
		parts := inlineChannelMentionRE.FindStringSubmatch(match)
		if len(parts) < 2 {
			return match
		}
		cid := parts[1]
		label := ""
		if len(parts) > 2 {
			label = strings.TrimPrefix(strings.TrimSpace(parts[2]), "#")
		}
		if label != "" {
			if r != nil && r.store != nil {
				_ = r.store.UpsertSlackChannel(CachedSlackChannel{
					Account:   acct,
					ChannelID: cid,
					Name:      label,
				})
			}
			return "#" + label
		}
		ch := r.ResolveChannel(ctx, rt, cid, "")
		name := strings.TrimPrefix(strings.TrimSpace(ch.Name), "#")
		if name == "" {
			return match
		}
		return "#" + name
	})
	return out
}

// ResolveDMChannelByUserName resolves a cached DM channel matching @username or display name.
func (r *IdentityResolver) ResolveDMChannelByUserName(ctx context.Context, rt AccountRuntime, rawName string) (CachedSlackChannel, bool) {
	if r == nil || r.store == nil {
		return CachedSlackChannel{}, false
	}
	acct := cmp.Or(strings.TrimSpace(rt.ID), DefaultAccountID)
	clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rawName), "@"), "#")
	if clean == "" {
		return CachedSlackChannel{}, false
	}

	if ch, ok, err := r.store.FindSlackChannelByName(acct, clean); err == nil && ok && ch.ChannelType == "im" {
		return ch, true
	}
	if u, ok, err := r.store.FindSlackUserByName(acct, clean); err == nil && ok {
		if ch, cOk, cErr := r.store.FindDMChannelByUserID(acct, u.UserID); cErr == nil && cOk {
			return ch, true
		}
	}

	if r.slack != nil && rt.Tokens.UserToken != "" {
		key := "userslist:" + acct
		if !r.isNegCached(key) {
			r.doSingleflight(ctx, key, func() any {
				lCtx, cancel := boundedLookupContext(ctx)
				defer cancel()
				profs, err := r.slack.ListUsers(lCtx, rt.Tokens.UserToken, 200)
				if err != nil {
					r.setNegCached(key)
					return nil
				}
				r.clearNegCached(key)
				batch := make([]CachedSlackUser, 0, len(profs))
				for _, p := range profs {
					if p.ID == "" {
						continue
					}
					batch = append(batch, CachedSlackUser{
						Account:     acct,
						UserID:      p.ID,
						Username:    p.Username,
						DisplayName: p.DisplayName,
						RealName:    p.RealName,
						IsBot:       p.IsBot,
					})
				}
				_ = r.store.UpsertSlackUsers(batch)
				return true
			})
			if u, ok, err := r.store.FindSlackUserByName(acct, clean); err == nil && ok {
				if ch, cOk, cErr := r.store.FindDMChannelByUserID(acct, u.UserID); cErr == nil && cOk {
					return ch, true
				}
			}
		}
	}
	return CachedSlackChannel{}, false
}
