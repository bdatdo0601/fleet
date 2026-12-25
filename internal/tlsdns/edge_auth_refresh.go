package tlsdns

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
)

const (
	maxPendingOIDCStates   = 5
	refreshSuccessCacheTTL = 60 * time.Second
	refreshFailureCacheTTL = 10 * time.Second
	maxRefreshCacheEntries = 256
)

type oidcStateJar struct {
	Pending []auth.OIDCState `json:"pending"`
}

type edgeRefreshCall struct {
	done         chan struct{}
	sess         auth.SessionData
	ok           bool
	transientErr bool
}

type edgeRefreshResult struct {
	sess      auth.SessionData
	ok        bool
	expiresAt time.Time
}

func writeOIDCStateCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.OIDCStateCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func readOIDCStateJar(r *http.Request, sessionKey []byte, now time.Time) []auth.OIDCState {
	c, err := r.Cookie(auth.OIDCStateCookieName)
	if err != nil {
		return nil
	}
	var candidates []auth.OIDCState
	var jar oidcStateJar
	if auth.UnsealJSON(sessionKey, c.Value, &jar) == nil && len(jar.Pending) > 0 {
		candidates = jar.Pending
	} else {
		var single auth.OIDCState
		if auth.UnsealJSON(sessionKey, c.Value, &single) == nil && single.State != "" {
			candidates = []auth.OIDCState{single}
		}
	}
	nowUnix := now.Unix()
	valid := make([]auth.OIDCState, 0, len(candidates))
	for _, entry := range candidates {
		if entry.State != "" && entry.ExpiresAt >= nowUnix {
			valid = append(valid, entry)
		}
	}
	return valid
}

func appendOIDCStateCookie(w http.ResponseWriter, r *http.Request, sessionKey []byte, next auth.OIDCState, now time.Time) error {
	pending := readOIDCStateJar(r, sessionKey, now)
	if len(pending) >= maxPendingOIDCStates {
		pending = pending[len(pending)-(maxPendingOIDCStates-1):]
	}
	pending = append(pending, next)
	sealed, err := auth.SealJSON(sessionKey, oidcStateJar{Pending: pending})
	if err != nil {
		return err
	}
	writeOIDCStateCookie(w, sealed, 600)
	return nil
}

func findMatchingOIDCState(pending []auth.OIDCState, gotState string) int {
	for i, entry := range pending {
		if len(gotState) == len(entry.State) && subtle.ConstantTimeCompare([]byte(gotState), []byte(entry.State)) == 1 {
			return i
		}
	}
	return -1
}

func validateOIDCCallbackState(w http.ResponseWriter, r *http.Request, sessionKey []byte) (auth.OIDCState, string, bool) {
	if _, err := r.Cookie(auth.OIDCStateCookieName); err != nil {
		log.Printf("edge auth: callback rejected: missing auth state cookie host=%s", r.Host)
		http.Error(w, "missing auth state", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	now := time.Now().UTC()
	pending := readOIDCStateJar(r, sessionKey, now)
	if len(pending) == 0 {
		writeOIDCStateCookie(w, "", -1)
		log.Printf("edge auth: callback rejected: expired or invalid auth state host=%s", r.Host)
		http.Error(w, "expired or invalid auth state", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	idx := findMatchingOIDCState(pending, gotState)
	if idx < 0 {
		log.Printf("edge auth: callback rejected: invalid auth state host=%s pending=%d", r.Host, len(pending))
		http.Error(w, "invalid auth state", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	matched := pending[idx]
	remaining := slices.Delete(pending, idx, idx+1)
	if len(remaining) > 0 {
		if sealed, sErr := auth.SealJSON(sessionKey, oidcStateJar{Pending: remaining}); sErr == nil {
			writeOIDCStateCookie(w, sealed, 600)
		} else {
			writeOIDCStateCookie(w, "", -1)
		}
	} else {
		writeOIDCStateCookie(w, "", -1)
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		log.Printf("edge auth: callback rejected: missing authorization code host=%s", r.Host)
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	return matched, code, true
}

func refreshTokenCacheKey(refreshToken string) string {
	sum := sha256.Sum256([]byte(refreshToken))
	return hex.EncodeToString(sum[:])
}

func writeRefreshedSessionCookie(w http.ResponseWriter, st edgeAuthState, snap DNSSnapshot, hostScoped bool, sess auth.SessionData) {
	if sealed, err := auth.SealSession(st.sessionKey, sess); err == nil {
		ttl := time.Duration(st.cfg.SessionTTLDays) * 24 * time.Hour
		auth.WriteSessionCookie(w, sealed, effectiveCookieDomain(st.cfg, snap), hostScoped, ttl)
	}
}

func (l *edgeAuthLoader) pruneRefreshCacheLocked(now time.Time) {
	for k, res := range l.refreshRecent {
		if !now.Before(res.expiresAt) {
			delete(l.refreshRecent, k)
		}
	}
	for len(l.refreshRecent) >= maxRefreshCacheEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, res := range l.refreshRecent {
			if first || res.expiresAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = res.expiresAt
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(l.refreshRecent, oldestKey)
	}
}

func (l *edgeAuthLoader) beginOrAwaitRefresh(key string, now time.Time) (cached *edgeRefreshResult, call *edgeRefreshCall, isLeader bool) {
	l.refreshMu.Lock()
	defer l.refreshMu.Unlock()
	if l.refreshInFlight == nil {
		l.refreshInFlight = make(map[string]*edgeRefreshCall)
	}
	if l.refreshRecent == nil {
		l.refreshRecent = make(map[string]edgeRefreshResult)
	}
	l.pruneRefreshCacheLocked(now)
	if res, ok := l.refreshRecent[key]; ok {
		copyRes := res
		return &copyRes, nil, false
	}
	if inFlight, ok := l.refreshInFlight[key]; ok {
		return nil, inFlight, false
	}
	c := &edgeRefreshCall{done: make(chan struct{})}
	l.refreshInFlight[key] = c
	return nil, c, true
}

func (l *edgeAuthLoader) finishRefreshCall(key string, call *edgeRefreshCall, sess auth.SessionData, ok, transientErr bool, now time.Time) {
	l.refreshMu.Lock()
	delete(l.refreshInFlight, key)
	if !transientErr {
		l.pruneRefreshCacheLocked(now)
		ttl := refreshFailureCacheTTL
		if ok {
			ttl = refreshSuccessCacheTTL
		}
		l.refreshRecent[key] = edgeRefreshResult{
			sess:      sess,
			ok:        ok,
			expiresAt: now.Add(ttl),
		}
	}
	call.sess = sess
	call.ok = ok
	call.transientErr = transientErr
	close(call.done)
	l.refreshMu.Unlock()
}

func (l *edgeAuthLoader) executeRefresh(ctx context.Context, st edgeAuthState, sess auth.SessionData, now time.Time) (updated auth.SessionData, ok, transientErr bool) {
	if sess.AuthTime > 0 {
		maxDays := max(st.cfg.SessionTTLDays*2, 30)
		if now.Unix()-sess.AuthTime > int64(maxDays)*86400 {
			log.Printf("edge auth: session exceeded max absolute lifetime (%dd) for sub=%s device=%s", maxDays, sess.Sub, sess.DeviceName)
			return sess, false, false
		}
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	doc, err := l.oidc.Discover(refreshCtx, st.cfg.Issuer)
	if err != nil {
		log.Printf("edge auth: OIDC discovery failed during refresh for sub=%s device=%s: %v", sess.Sub, sess.DeviceName, err)
		if sess.AccessExpiresAt > 0 && now.Unix()-sess.AccessExpiresAt > 300 {
			return sess, false, false
		}
		return sess, true, true
	}
	ref, err := l.oidc.RefreshTokens(refreshCtx, doc, st.cfg.ClientID, st.cfg.ClientSecret, sess.RefreshToken)
	if err != nil {
		log.Printf("edge auth: token refresh failed for sub=%s device=%s: %v", sess.Sub, sess.DeviceName, err)
		return sess, false, false
	}
	if ref.IDToken != "" {
		idClaims, vErr := l.oidc.VerifyIDToken(refreshCtx, doc, st.cfg.ClientID, "", ref.IDToken)
		if vErr != nil {
			log.Printf("edge auth: refreshed ID token verification failed for sub=%s device=%s: %v", sess.Sub, sess.DeviceName, vErr)
			return sess, false, false
		}
		if idClaims.Subject != sess.Sub {
			log.Printf("edge auth: refreshed ID token subject mismatch got=%s want=%s device=%s", idClaims.Subject, sess.Sub, sess.DeviceName)
			return sess, false, false
		}
		sess.Email = cmp.Or(idClaims.Email, sess.Email)
		if len(idClaims.Groups) > 0 {
			sess.Groups = idClaims.Groups
		}
		if len(idClaims.AMR) > 0 {
			sess.AMR = append([]string(nil), idClaims.AMR...)
		}
		if idClaims.ACR != "" {
			sess.ACR = idClaims.ACR
		}
	}
	ttl := time.Duration(st.cfg.SessionTTLDays) * 24 * time.Hour
	sess.RefreshToken = cmp.Or(ref.RefreshToken, sess.RefreshToken)
	sess.AccessExpiresAt = now.Add(time.Duration(max(ref.ExpiresIn, 300)) * time.Second).Unix()
	sess.SessionExpiresAt = now.Add(ttl).Unix()
	return sess, true, false
}

func (l *edgeAuthLoader) maybeRefreshSession(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, hostScoped bool, sess auth.SessionData, now time.Time) (auth.SessionData, bool) {
	if sess.AccessExpiresAt > now.Unix() || sess.RefreshToken == "" {
		return sess, true
	}
	key := refreshTokenCacheKey(sess.RefreshToken)
	cached, call, isLeader := l.beginOrAwaitRefresh(key, now)
	if cached != nil {
		if cached.ok {
			writeRefreshedSessionCookie(w, st, snap, hostScoped, cached.sess)
			return cached.sess, true
		}
		return sess, false
	}
	if !isLeader {
		select {
		case <-call.done:
		case <-r.Context().Done():
			return sess, false
		}
		if call.transientErr {
			return call.sess, true
		}
		if call.ok {
			writeRefreshedSessionCookie(w, st, snap, hostScoped, call.sess)
			return call.sess, true
		}
		return sess, false
	}
	updated, ok, transientErr := l.executeRefresh(r.Context(), st, sess, now)
	l.finishRefreshCall(key, call, updated, ok, transientErr, now)
	if ok && !transientErr {
		writeRefreshedSessionCookie(w, st, snap, hostScoped, updated)
	}
	return updated, ok
}

func hasAnySessionCookie(r *http.Request) bool {
	if r == nil {
		return false
	}
	if _, err := r.Cookie(auth.CookieNameHost); err == nil {
		return true
	}
	_, err := r.Cookie(auth.CookieNameParent)
	return err == nil
}
