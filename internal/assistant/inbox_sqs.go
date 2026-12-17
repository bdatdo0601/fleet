package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/release"
)

const (
	opSecretCacheTTL       = 5 * time.Minute
	maxSQSReceiveBatchSize = 10
)

type sqsMessageAttr struct {
	DataType    string `json:"DataType"`
	StringValue string `json:"StringValue,omitempty"`
}

type sqsMessage struct {
	MessageID         string                    `json:"MessageId"`
	ReceiptHandle     string                    `json:"ReceiptHandle"`
	Body              string                    `json:"Body"`
	MessageAttributes map[string]sqsMessageAttr `json:"MessageAttributes"`
}

type sqsReceiveResponse struct {
	Messages []sqsMessage `json:"Messages"`
}

// PullSourceStatus reports cursor state and last poll outcome for a configured pull source.
type PullSourceStatus struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	PluginName      string `json:"plugin_name,omitempty"`
	IntervalMinutes int    `json:"interval_minutes"`
	LastSyncAt      string `json:"last_sync_at,omitempty"`
	LastItemCount   int    `json:"last_item_count,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

// InboxStatus reports non-secret health and counters for the SQS webhook consumer and pull pollers.
type InboxStatus struct {
	Enabled       bool               `json:"enabled"`
	Running       bool               `json:"running"`
	Connected     bool               `json:"connected"`
	QueueURL      string             `json:"queue_url,omitempty"`
	AWSRegion     string             `json:"aws_region,omitempty"`
	Sources       []string           `json:"sources,omitempty"`
	PullSources   []string           `json:"pull_sources,omitempty"`
	PullStatuses  []PullSourceStatus `json:"pull_statuses,omitempty"`
	LastPollAt    string             `json:"last_poll_at,omitempty"`
	ReceivedCount int64              `json:"received_count"`
	DroppedCount  int64              `json:"dropped_count"`
	LastError     string             `json:"last_error,omitempty"`
}

type opSecretCacheEntry struct {
	value     string
	fetchedAt time.Time
}

func (e *Engine) readOPSecretCached(ctx context.Context, ref string) (string, error) {
	clean := strings.TrimSpace(ref)
	if clean == "" {
		return "", nil
	}
	now := time.Now()
	e.inboxMu.RLock()
	if cached, ok := e.opSecretCache[clean]; ok && now.Sub(cached.fetchedAt) < opSecretCacheTTL {
		e.inboxMu.RUnlock()
		return cached.value, nil
	}
	e.inboxMu.RUnlock()

	reader := e.getOPReader()
	if reader == nil {
		return "", fmt.Errorf("1Password reader unavailable for %s", clean)
	}
	val, err := reader(ctx, clean)
	if err != nil {
		return "", err
	}
	val = strings.TrimSpace(val)
	e.inboxMu.Lock()
	if e.opSecretCache == nil {
		e.opSecretCache = make(map[string]opSecretCacheEntry)
	}
	e.opSecretCache[clean] = opSecretCacheEntry{value: val, fetchedAt: now}
	e.inboxMu.Unlock()
	return val, nil
}

func (e *Engine) notifyInboxReload() {
	if e == nil || e.inboxReloadCh == nil {
		return
	}
	select {
	case e.inboxReloadCh <- struct{}{}:
	default:
	}
}

// InboxStatus returns the current non-secret state of the SQS inbox poller.
func (e *Engine) InboxStatus() InboxStatus {
	cfg := e.EffectiveInboxConfig()
	e.inboxMu.RLock()
	st := e.inboxStatus
	e.inboxMu.RUnlock()
	st.Enabled = cfg.Enabled
	st.QueueURL = cfg.SQSQueueURL
	st.AWSRegion = cfg.AWSRegion
	if len(cfg.Sources) > 0 {
		sources := make([]string, 0, len(cfg.Sources))
		for k, s := range cfg.Sources {
			if s.Enabled == nil || *s.Enabled {
				sources = append(sources, k)
			}
		}
		sort.Strings(sources)
		st.Sources = sources
	}
	if len(cfg.PullSources) > 0 {
		pulls := make([]string, 0, len(cfg.PullSources))
		for _, ps := range cfg.PullSources {
			if ps.Enabled == nil || *ps.Enabled {
				pulls = append(pulls, ps.Name)
			}
		}
		st.PullSources = pulls
		st.PullStatuses = e.PullSourceStatuses(cfg)
	}
	return st
}

func (e *Engine) setInboxState(fn func(*InboxStatus)) {
	e.inboxMu.Lock()
	fn(&e.inboxStatus)
	e.inboxMu.Unlock()
}

func (e *Engine) runInboxPoller(ctx context.Context) {
	defer e.wg.Done()
	backoff := 2 * time.Second
	for {
		cfg := e.EffectiveInboxConfig()
		if !cfg.Enabled || strings.TrimSpace(cfg.SQSQueueURL) == "" {
			e.setInboxState(func(st *InboxStatus) {
				st.Running = false
				st.Connected = false
			})
			select {
			case <-ctx.Done():
				return
			case <-e.inboxReloadCh:
				backoff = 2 * time.Second
				continue
			}
		}

		e.setInboxState(func(st *InboxStatus) {
			st.Running = true
		})

		err := e.pollSQSOnce(ctx, cfg)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if _, isBatch := errors.AsType[sqsBatchProcessError](err); isBatch {
				e.setInboxState(func(st *InboxStatus) {
					st.Connected = true
					if st.LastError == "" {
						st.LastError = truncateText(err.Error(), 240)
					}
					st.LastPollAt = time.Now().UTC().Format(time.RFC3339)
				})
			} else {
				e.setInboxState(func(st *InboxStatus) {
					st.Connected = false
					st.LastError = truncateText(err.Error(), 240)
					st.LastPollAt = time.Now().UTC().Format(time.RFC3339)
				})
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-e.inboxReloadCh:
				timer.Stop()
				backoff = 2 * time.Second
			case <-timer.C:
				backoff = min(backoff*2, 60*time.Second)
			}
			continue
		}

		backoff = 2 * time.Second
		e.setInboxState(func(st *InboxStatus) {
			st.Connected = true
			st.LastError = ""
			st.LastPollAt = time.Now().UTC().Format(time.RFC3339)
		})

		select {
		case <-ctx.Done():
			return
		case <-e.inboxReloadCh:
		default:
		}
	}
}

func (e *Engine) pollSQSOnce(ctx context.Context, cfg EventInboxConfig) error {
	ak, err := e.readOPSecretCached(ctx, cfg.AWSAccessKeyOPRef)
	if err != nil {
		return fmt.Errorf("read aws access key: %w", err)
	}
	sk, err := e.readOPSecretCached(ctx, cfg.AWSSecretKeyOPRef)
	if err != nil {
		return fmt.Errorf("read aws secret key: %w", err)
	}
	if ak == "" || sk == "" {
		return fmt.Errorf("empty AWS credentials resolved from 1Password")
	}

	waitSec := min(max(cfg.PollWaitSeconds, 1), 20)
	pollCtx, cancel := context.WithTimeout(ctx, time.Duration(waitSec+10)*time.Second)
	defer cancel()

	msgs, err := sqsReceiveMessages(pollCtx, e.sqsHTTPClient(), cfg.SQSQueueURL, cfg.AWSRegion, ak, sk, waitSec)
	if err != nil {
		return err
	}
	failedMsgs := 0
	for _, msg := range msgs {
		shouldDelete := e.processInboxSQSMessage(ctx, cfg, msg)
		if !shouldDelete {
			failedMsgs++
			continue
		}
		if msg.ReceiptHandle != "" {
			delCtx, delCancel := context.WithTimeout(ctx, 10*time.Second)
			_ = sqsDeleteMessage(delCtx, e.sqsHTTPClient(), cfg.SQSQueueURL, cfg.AWSRegion, ak, sk, msg.ReceiptHandle)
			delCancel()
		}
	}
	if failedMsgs > 0 {
		return sqsBatchProcessError{failed: failedMsgs}
	}
	return nil
}

type sqsBatchProcessError struct {
	failed int
}

func (e sqsBatchProcessError) Error() string {
	return fmt.Sprintf("%d SQS message(s) failed to process", e.failed)
}

var (
	defaultSQSHTTPOnce sync.Once
	defaultSQSHTTP     *http.Client

	defaultPluginLoopbackHTTPOnce sync.Once
	defaultPluginLoopbackHTTP     *http.Client
)

func (e *Engine) sqsHTTPClient() *http.Client {
	if e != nil && e.inboxHTTP != nil {
		return e.inboxHTTP
	}
	defaultSQSHTTPOnce.Do(func() {
		var tr *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr = base.Clone()
			tr.DialContext = safeCredentialDialContext
		} else {
			tr = &http.Transport{DialContext: safeCredentialDialContext}
		}
		defaultSQSHTTP = &http.Client{
			Timeout:   35 * time.Second,
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("SQS redirects are not allowed")
			},
		}
	})
	return defaultSQSHTTP
}

func (e *Engine) recordIngestionDeadEvent(consumer, source, evType string, rawBody []byte, headers map[string]string, errorCode string, err error) {
	if e == nil || e.deps == nil || err == nil {
		return
	}
	dlq, ok := e.deps.(DeadEventAccess)
	if !ok {
		return
	}
	headersJSON := "{}"
	if len(headers) > 0 {
		if b, mErr := json.Marshal(headers); mErr == nil {
			headersJSON = string(b)
		}
	}
	rawStr := strings.TrimSpace(string(rawBody))
	if rawStr == "" {
		rawStr = "{}"
	}
	_, _ = dlq.RecordDeadEvent(events.DeadEvent{
		Stage:          events.DeadEventStageIngestion,
		Consumer:       cmp.Or(strings.ToLower(strings.TrimSpace(consumer)), "ingestion"),
		Source:         source,
		EventType:      evType,
		RawPayloadJSON: rawStr,
		HeadersJSON:    headersJSON,
		ErrorCode:      errorCode,
		ErrorMessage:   err.Error(),
		Attempts:       1,
	})
}

func normalizeSQSWebhookEvent(source string, srcCfg InboxSourceConfig, rawBody []byte, headers map[string]string) (events.Event, bool, error) {
	if srcCfg.Kind == "plugin_webhook" {
		return normalizePluginWebhook(source, srcCfg, rawBody, headers)
	}
	return normalizeInboxWebhook(source, rawBody, headers, srcCfg.DefaultChannel)
}

func resolveSQSSourceConfig(cfg EventInboxConfig, headers map[string]string) (string, InboxSourceConfig, bool) {
	source := strings.ToLower(cmp.Or(headers["source"], "generic"))
	srcCfg, hasSrc := cfg.Sources[source]
	if (source == "generic" || source == "") && headers["x-fleet-source"] != "" {
		if candidateKey := strings.ToLower(strings.TrimSpace(headers["x-fleet-source"])); candidateKey != "" {
			if candidateCfg, ok := cfg.Sources[candidateKey]; ok {
				return candidateKey, candidateCfg, true
			}
		}
	}
	return source, srcCfg, hasSrc
}

func (e *Engine) recordSQSDeadAndDrop(dlqSource, evSource, evType string, rawBody []byte, headers map[string]string, errCode, msgPrefix string, err error) bool {
	e.recordIngestionDeadEvent(dlqSource, evSource, evType, rawBody, headers, errCode, err)
	e.setInboxState(func(st *InboxStatus) {
		st.DroppedCount++
		st.LastError = truncateText(fmt.Sprintf("%s: %v", msgPrefix, err), 240)
	})
	return true
}

func (e *Engine) processInboxSQSMessage(ctx context.Context, cfg EventInboxConfig, msg sqsMessage) bool {
	headers := extractWebhookHeaders(msg.MessageAttributes)
	source, srcCfg, hasSrc := resolveSQSSourceConfig(cfg, headers)
	if hasSrc && srcCfg.Enabled != nil && !*srcCfg.Enabled {
		e.setInboxState(func(st *InboxStatus) {
			st.DroppedCount++
			st.LastError = fmt.Sprintf("source %q is disabled", source)
		})
		return true
	}

	var secret string
	if srcCfg.WebhookSecretOPRef != "" {
		val, err := e.readOPSecretCached(ctx, srcCfg.WebhookSecretOPRef)
		if err != nil {
			e.setInboxState(func(st *InboxStatus) {
				st.LastError = truncateText(fmt.Sprintf("read %s webhook secret: %v", source, err), 240)
			})
			return false
		}
		secret = val
	}

	rawBody := []byte(msg.Body)
	if err := verifyInboxSQSSignature(source, srcCfg, rawBody, headers, secret, time.Now()); err != nil {
		return e.recordSQSDeadAndDrop("sqs:"+source, source, headers["x-fleet-event"], rawBody, headers, events.DeadEventErrInvalidSignature, source+" webhook rejected", err)
	}

	e.maybeTriggerReleaseCheckFromWebhook(rawBody, headers)

	if srcCfg.Kind == "plugin_webhook" && strings.TrimSpace(srcCfg.ForwardURL) != "" {
		if err := e.forwardPluginWebhook(ctx, srcCfg.ForwardURL, rawBody, headers); err != nil {
			e.setInboxState(func(st *InboxStatus) {
				st.LastError = truncateText(fmt.Sprintf("%s forward failed: %v", source, err), 240)
			})
			return false
		}
		if srcCfg.ForwardOnly {
			e.setInboxState(func(st *InboxStatus) {
				st.ReceivedCount++
			})
			return true
		}
	}

	ev, keep, err := normalizeSQSWebhookEvent(source, srcCfg, rawBody, headers)
	if err != nil {
		return e.recordSQSDeadAndDrop("sqs:"+source, source, headers["x-fleet-event"], rawBody, headers, events.DeadEventErrNormalizer, source+" normalize failed", err)
	}
	if !keep {
		return true
	}
	if e.deps == nil {
		return false
	}
	if _, _, err := e.deps.PublishEvent(ev); err != nil {
		errMsg := err.Error()
		if strings.Contains(errMsg, events.SchemaVersionV1) || strings.Contains(errMsg, "exceeds max size") {
			return e.recordSQSDeadAndDrop("sqs:"+source, ev.Source, ev.Type, rawBody, headers, events.DeadEventErrSchemaInvalid, "schema "+source+" event", err)
		}
		e.setInboxState(func(st *InboxStatus) {
			st.LastError = truncateText(fmt.Sprintf("publish %s event: %v", source, err), 240)
		})
		return false
	}
	e.setInboxState(func(st *InboxStatus) {
		st.ReceivedCount++
	})
	return true
}

func (e *Engine) triggerMatchingPluginUpdateChecks(repo, pluginName, reason string) {
	if e == nil || e.deps == nil {
		return
	}
	cleanRepo := strings.TrimSpace(repo)
	cleanPlugin := strings.TrimSpace(pluginName)
	if cleanRepo == "" && cleanPlugin == "" {
		return
	}
	snap := e.currentPluginSnapshot()
	for _, mf := range snap.Plugins {
		if !mf.AutoUpdateEnabled() {
			continue
		}
		matched := (cleanRepo != "" && plugins.MatchesAutoUpdateRepo(mf, cleanRepo)) ||
			(cleanPlugin != "" && strings.EqualFold(mf.Name, cleanPlugin))
		if matched {
			_ = e.deps.TriggerPluginUpdateCheck(mf.Name, reason)
		}
	}
}

func (e *Engine) maybeTriggerReleaseCheckFromWebhook(rawBody []byte, headers map[string]string) {
	if e == nil || e.deps == nil {
		return
	}
	repoFn := e.trustedRepoFn
	if repoFn == nil {
		repoFn = func() (string, bool) {
			r, err := release.TrustedRepo()
			return r, err == nil && r != ""
		}
	}
	trustedRepo, ok := repoFn()
	if !ok {
		trustedRepo = ""
	}
	trustedRepo = strings.TrimSpace(trustedRepo)

	switch {
	case strings.EqualFold(strings.TrimSpace(headers["x-github-event"]), "release"):
		var payload struct {
			Action     string `json:"action"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
			Release struct {
				TagName string `json:"tag_name"`
			} `json:"release"`
		}
		if json.Unmarshal(rawBody, &payload) != nil {
			return
		}
		if !strings.EqualFold(strings.TrimSpace(payload.Action), "published") {
			return
		}
		repo := strings.TrimSpace(payload.Repository.FullName)
		tag := strings.TrimSpace(payload.Release.TagName)
		reason := "sqs_release"
		if tag != "" {
			reason = "sqs_release:" + tag
		}
		if trustedRepo != "" && strings.EqualFold(repo, trustedRepo) {
			_ = e.deps.TriggerReleaseCheck(reason)
		}
		e.triggerMatchingPluginUpdateChecks(repo, "", reason)
	case strings.EqualFold(strings.TrimSpace(headers["x-fleet-event"]), "release.published"):
		var payload struct {
			Repo   string `json:"repo"`
			Tag    string `json:"tag"`
			Plugin string `json:"plugin"`
		}
		if json.Unmarshal(rawBody, &payload) != nil {
			return
		}
		repo := strings.TrimSpace(payload.Repo)
		pluginName := strings.TrimSpace(payload.Plugin)
		tag := strings.TrimSpace(payload.Tag)
		reason := "sqs_release"
		if tag != "" {
			reason = "sqs_release:" + tag
		}
		if trustedRepo != "" && ((repo == "" && pluginName == "") || (repo != "" && strings.EqualFold(repo, trustedRepo))) {
			_ = e.deps.TriggerReleaseCheck(reason)
		}
		e.triggerMatchingPluginUpdateChecks(repo, pluginName, reason)
	}
}

func verifyInboxSQSSignature(
	source string,
	srcCfg InboxSourceConfig,
	rawBody []byte,
	headers map[string]string,
	secret string,
	now time.Time,
) error {
	if srcCfg.Kind == "plugin_webhook" &&
		srcCfg.ForwardOnly &&
		strings.TrimSpace(srcCfg.ForwardURL) != "" &&
		strings.TrimSpace(srcCfg.WebhookSecretOPRef) == "" {
		return nil
	}
	sigSource := source
	if srcCfg.Kind == "plugin_webhook" {
		sigSource = "plugin_webhook"
	}
	return verifyWebhookSignature(sigSource, rawBody, headers, srcCfg, secret, now)
}

func (e *Engine) forwardPluginWebhook(ctx context.Context, forwardURL string, rawBody []byte, headers map[string]string) error {
	if !isLoopbackURL(forwardURL) {
		return fmt.Errorf("forward_url %q must target loopback", forwardURL)
	}
	fCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(fCtx, http.MethodPost, forwardURL, bytes.NewReader(rawBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for _, h := range []string{
		"authorization",
		"x-fleet-source",
		"x-fleet-event",
		"x-fleet-delivery",
		"x-fleet-signature",
		"x-github-event",
		"x-github-delivery",
		"x-hub-signature-256",
		"x-goog-channel-id",
		"x-goog-resource-id",
		"x-goog-resource-state",
		"x-goog-message-number",
		"x-goog-channel-token",
	} {
		if v := strings.TrimSpace(headers[h]); v != "" {
			req.Header.Set(h, v)
		}
	}
	resp, err := e.pluginLoopbackHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func (e *Engine) pluginLoopbackHTTPClient() *http.Client {
	if e != nil && e.inboxHTTP != nil {
		return e.inboxHTTP
	}
	defaultPluginLoopbackHTTPOnce.Do(func() {
		defaultPluginLoopbackHTTP = &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, _ []*http.Request) error {
				if !isLoopbackURL(req.URL.String()) {
					return fmt.Errorf("non-loopback redirect blocked for plugin request")
				}
				return nil
			},
		}
	})
	return defaultPluginLoopbackHTTP
}

func sqsEndpointURL(queueURL string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(queueURL))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid SQS queue URL %q", queueURL)
	}
	endpoint := u.Scheme + "://" + u.Host + "/"
	return endpoint, u.Host, nil
}

func sqsReceiveMessages(ctx context.Context, client *http.Client, queueURL, region, accessKey, secretKey string, waitSec int) ([]sqsMessage, error) {
	payload := map[string]any{
		"QueueUrl":              queueURL,
		"MaxNumberOfMessages":   maxSQSReceiveBatchSize,
		"WaitTimeSeconds":       min(max(waitSec, 0), 20),
		"MessageAttributeNames": []string{"All"},
	}
	respBody, err := callSQSJSON(ctx, client, queueURL, region, accessKey, secretKey, "AmazonSQS.ReceiveMessage", payload)
	if err != nil {
		return nil, err
	}
	var out sqsReceiveResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode SQS ReceiveMessage response: %w", err)
	}
	return out.Messages, nil
}

func sqsDeleteMessage(ctx context.Context, client *http.Client, queueURL, region, accessKey, secretKey, receiptHandle string) error {
	payload := map[string]any{
		"QueueUrl":      queueURL,
		"ReceiptHandle": receiptHandle,
	}
	_, err := callSQSJSON(ctx, client, queueURL, region, accessKey, secretKey, "AmazonSQS.DeleteMessage", payload)
	return err
}

func callSQSJSON(ctx context.Context, client *http.Client, queueURL, region, accessKey, secretKey, target string, payload map[string]any) ([]byte, error) {
	endpoint, _, err := sqsEndpointURL(queueURL)
	if err != nil {
		return nil, err
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", target)
	signAWSV4(req, bodyBytes, accessKey, secretKey, cmp.Or(strings.TrimSpace(region), ParseSQSRegion(queueURL)), "sqs", time.Now().UTC())

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, rErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if rErr != nil {
		return nil, rErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("SQS %s HTTP %d: %s", target, resp.StatusCode, truncateText(string(respBytes), 240))
	}
	return respBytes, nil
}

func hmacBytes(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

// signAWSV4 attaches AWS Signature Version 4 headers for SQS JSON 1.0 requests.
func signAWSV4(req *http.Request, body []byte, accessKey, secretKey, region, service string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := now.UTC().Format("20060102")
	host := req.Host
	if host == "" && req.URL != nil {
		host = req.URL.Host
	}
	req.Header.Set("Host", host)
	req.Header.Set("X-Amz-Date", amzDate)

	canonicalURI := "/"
	if req.URL != nil && req.URL.Path != "" {
		canonicalURI = req.URL.EscapedPath()
	}
	canonicalQuery := ""
	if req.URL != nil {
		canonicalQuery = req.URL.RawQuery
	}

	contentType := strings.TrimSpace(req.Header.Get("Content-Type"))
	amzTarget := strings.TrimSpace(req.Header.Get("X-Amz-Target"))
	var headerLines strings.Builder
	var signedNames []string
	if contentType != "" {
		headerLines.WriteString("content-type:" + contentType + "\n")
		signedNames = append(signedNames, "content-type")
	}
	headerLines.WriteString("host:" + host + "\n")
	signedNames = append(signedNames, "host")
	headerLines.WriteString("x-amz-date:" + amzDate + "\n")
	signedNames = append(signedNames, "x-amz-date")
	if amzTarget != "" {
		headerLines.WriteString("x-amz-target:" + amzTarget + "\n")
		signedNames = append(signedNames, "x-amz-target")
	}
	sort.Strings(signedNames)
	// Rebuild canonical headers strictly in sorted order to match signedNames.
	headerMap := map[string]string{
		"content-type": contentType,
		"host":         host,
		"x-amz-date":   amzDate,
		"x-amz-target": amzTarget,
	}
	headerLines.Reset()
	for _, name := range signedNames {
		headerLines.WriteString(name + ":" + headerMap[name] + "\n")
	}
	signedHeaders := strings.Join(signedNames, ";")
	payloadHash := sha256Hex(body)
	canonicalReq := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		headerLines.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalReq)),
	}, "\n")

	kDate := hmacBytes([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacBytes(kDate, region)
	kService := hmacBytes(kRegion, service)
	kSigning := hmacBytes(kService, "aws4_request")
	sig := hex.EncodeToString(hmacBytes(kSigning, stringToSign))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", accessKey, scope, signedHeaders, sig)
	req.Header.Set("Authorization", auth)
}
