package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
)

func (e *Engine) checkNotificationsDoctor(ctx context.Context, cfg Config) DoctorCheck {
	n := normalizeNotificationsConfig(cfg.Notifications)
	if !n.Enabled {
		d := normalizeDiscordConfig(cfg.Discord)
		if d.Enabled && ValidateDiscordConfig(d) == nil {
			return DoctorCheck{Name: "notifications", Status: "ok", Detail: "Delivered via two-way Discord bot (optional outbound webhook disabled)"}
		}
		return DoctorCheck{Name: "notifications", Status: "skip", Detail: "Outbound Discord webhook notifications disabled"}
	}
	if n.DiscordWebhookOPRef == "" && len(n.DiscordChannelOPRefs) == 0 {
		return DoctorCheck{
			Name:   "notifications",
			Status: "fail",
			Detail: "notifications.enabled=true but no discord_webhook_op_ref configured",
			Hint:   "Set discord_webhook_op_ref (e.g. op://Fleet-Agent/Discord/webhook) in Settings or `fleet assistant setup`",
		}
	}
	reader := e.getOPReader()
	if reader == nil {
		reader = defaultOPReader
	}
	refs := make([]string, 0, 1+len(n.DiscordChannelOPRefs))
	if n.DiscordWebhookOPRef != "" {
		refs = append(refs, n.DiscordWebhookOPRef)
	}
	for _, r := range n.DiscordChannelOPRefs {
		refs = append(refs, r)
	}
	for _, ref := range refs {
		val, err := reader(ctx, ref)
		if err != nil {
			return DoctorCheck{
				Name:   "notifications",
				Status: "fail",
				Detail: fmt.Sprintf("Failed to resolve %s: %v", ref, err),
				Hint:   "Verify 1Password Service Account access to the Discord webhook item",
			}
		}
		if err := validateDiscordWebhookURL(val, false); err != nil {
			return DoctorCheck{
				Name:   "notifications",
				Status: "fail",
				Detail: fmt.Sprintf("%s: %s", ref, scrubSecret(err.Error(), val)),
			}
		}
	}
	return DoctorCheck{
		Name:   "notifications",
		Status: "ok",
		Detail: fmt.Sprintf("Discord webhook ready (%d ref(s), min_priority=%s)", len(refs), n.MinPriority),
	}
}

func (e *Engine) checkDiscordBotDoctor(ctx context.Context, cfg Config) DoctorCheck {
	d := normalizeDiscordConfig(cfg.Discord)
	if !d.Enabled {
		return DoctorCheck{Name: "discord_bot", Status: "skip", Detail: "Two-way Discord Gateway bot disabled"}
	}
	if err := ValidateDiscordConfig(d); err != nil {
		return DoctorCheck{Name: "discord_bot", Status: "fail", Detail: err.Error()}
	}
	tok, err := e.resolveDiscordBotToken(ctx, d)
	if err != nil {
		return DoctorCheck{
			Name:   "discord_bot",
			Status: "fail",
			Detail: "Failed to resolve bot_token_op_ref: " + err.Error(),
			Hint:   "Verify 1Password Service Account access to the Discord bot token item",
		}
	}
	api := e.discordClient()
	user, err := api.GetMe(ctx, tok)
	if err != nil {
		return DoctorCheck{
			Name:   "discord_bot",
			Status: "fail",
			Detail: err.Error(),
			Hint:   "Verify the Discord bot token and Gateway Message Content Intent",
		}
	}
	autoSync := d.AutoSyncChannels == nil || *d.AutoSyncChannels
	guildID := d.GuildID
	if autoSync && guildID == "" {
		guilds, gErr := api.GetCurrentUserGuilds(ctx, tok)
		if gErr == nil {
			switch len(guilds) {
			case 0:
				return DoctorCheck{
					Name:   "discord_bot",
					Status: "warn",
					Detail: fmt.Sprintf("@%s verified, but bot is in 0 Discord servers yet", cmp.Or(user.Username, user.ID)),
					Hint:   "Invite the bot to your Discord server with Manage Channels permission, then run `fleet assistant discord-sync`",
				}
			case 1:
				guildID = guilds[0].ID
			default:
				return DoctorCheck{
					Name:   "discord_bot",
					Status: "warn",
					Detail: fmt.Sprintf("@%s is in %d servers; set discord.guild_id for auto-sync", cmp.Or(user.Username, user.ID), len(guilds)),
					Hint:   "Pass `--discord-guild-id <ID>` to `fleet assistant setup` or set Server ID in Settings",
				}
			}
		}
	}
	e.discordMu.RLock()
	connected := e.discordConnected
	e.discordMu.RUnlock()
	return DoctorCheck{
		Name:   "discord_bot",
		Status: "ok",
		Detail: fmt.Sprintf("@%s (user=%s, guild=%s, %d channel(s), auto_sync=%v, gateway_connected=%v)", cmp.Or(user.Username, user.ID), d.AuthorizedUserID, cmp.Or(guildID, "auto"), len(d.Channels), autoSync, connected),
	}
}

func (e *Engine) checkSandboxDoctor(ctx context.Context, cfg Config) DoctorCheck {
	sb := normalizeSandboxConfig(cfg.Sandbox)
	if !sb.Enabled {
		return DoctorCheck{Name: "sandbox", Status: "skip", Detail: "Code workspace disabled"}
	}
	if e.Probes.SandboxProbe != nil {
		return e.Probes.SandboxProbe(ctx, sb)
	}
	var runner SandboxRunner
	if e.sandbox != nil && e.sandbox.runner != nil {
		runner = e.sandbox.runner
	} else {
		runner = NewLocalSeatbeltRunner()
	}
	sandboxBackend, sandboxMissingHint := sandboxDoctorLabels()
	if err := runner.Available(ctx); err != nil {
		return DoctorCheck{
			Name:   "sandbox",
			Status: "fail",
			Detail: err.Error(),
			Hint:   sandboxMissingHint,
		}
	}
	py := ResolvePythonBinary(e.stateRoot, sb.PythonBin)
	if py == "" {
		return DoctorCheck{
			Name:   "sandbox",
			Status: "warn",
			Detail: fmt.Sprintf("%s ready, but python3 not found", sandboxBackend),
			Hint:   "Run `fleet assistant user update` to install the Python environment",
		}
	}
	bun := ResolveBunBinary(sb.BunBin)
	detail := fmt.Sprintf("Native %s ready (python=%s, bun=%s, untrusted_network=%v)", sandboxBackend, py, cmp.Or(bun, "missing"), e.effectiveUntrustedAllowNetwork(cfg))
	if bun == "" {
		return DoctorCheck{
			Name:   "sandbox",
			Status: "warn",
			Detail: detail,
			Hint:   "Install bun to enable TypeScript Code Mode",
		}
	}
	return DoctorCheck{
		Name:   "sandbox",
		Status: "ok",
		Detail: detail,
	}
}

func (e *Engine) checkHostAccessDoctor(ctx context.Context, cfg Config) DoctorCheck {
	ha := normalizeHostAccessConfig(cfg.HostAccess)
	if !ha.Enabled {
		return DoctorCheck{Name: "host_access", Status: "skip", Detail: "Scoped host file/exec access disabled"}
	}
	if e.Probes.HostAccessProbe != nil {
		return e.Probes.HostAccessProbe(ctx, ha)
	}
	var missing []string
	for _, m := range ha.Paths {
		resolved := ResolveVaultRoot(m.Path, "")
		if fi, err := os.Stat(resolved); err != nil || !fi.IsDir() {
			missing = append(missing, fmt.Sprintf("%s (%s)", m.Name, resolved))
		}
	}
	if ha.AllowExec {
		if err := e.getHostExecRunner().Available(ctx); err != nil {
			return DoctorCheck{
				Name:   "host_access",
				Status: "fail",
				Detail: err.Error(),
				Hint:   hostAccessExecDoctorHint(),
			}
		}
	}
	if len(missing) > 0 {
		return DoctorCheck{
			Name:   "host_access",
			Status: "warn",
			Detail: fmt.Sprintf("%d mount(s), missing directory: %s (allow_exec=%v)", len(ha.Paths), strings.Join(missing, ", "), ha.AllowExec),
			Hint:   "Create the missing host directory or update host_access.paths",
		}
	}
	return DoctorCheck{
		Name:   "host_access",
		Status: "ok",
		Detail: fmt.Sprintf("%d mount(s), allow_exec=%v, auto_allow_read_exec=%v, timeout=%ds", len(ha.Paths), ha.AllowExec, ha.AutoAllowReadExec, ha.ExecTimeoutSec),
	}
}

func (e *Engine) checkLocalLLMDoctor(ctx context.Context, cfg Config) DoctorCheck {
	l := normalizeLocalLLMConfig(cfg.LocalLLM)
	if !l.Enabled {
		return DoctorCheck{Name: "local_llm", Status: "skip", Detail: "Local LLM routing disabled"}
	}
	if e.Probes.LocalLLMProbe != nil {
		return e.Probes.LocalLLMProbe(ctx, l)
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, strings.TrimRight(l.BaseURL, "/")+"/models", nil)
	if err != nil {
		return DoctorCheck{Name: "local_llm", Status: "fail", Detail: err.Error()}
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return DoctorCheck{
			Name:   "local_llm",
			Status: "warn",
			Detail: fmt.Sprintf("Local LLM unreachable at %s (%v)", l.BaseURL, err),
			Hint:   fmt.Sprintf("Start Ollama (`ollama serve`) and pull %s (`ollama pull %s`)", l.Model, l.Model),
		}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode >= 400 {
		return DoctorCheck{
			Name:   "local_llm",
			Status: "warn",
			Detail: fmt.Sprintf("Local LLM HTTP %d at %s", resp.StatusCode, l.BaseURL),
		}
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) == nil && len(parsed.Data) > 0 {
		found := false
		for _, m := range parsed.Data {
			if m.ID == l.Model || strings.HasPrefix(m.ID, l.Model+":") {
				found = true
				break
			}
		}
		if !found {
			return DoctorCheck{
				Name:   "local_llm",
				Status: "warn",
				Detail: fmt.Sprintf("Connected to %s (%d models), but %q is not pulled yet", l.BaseURL, len(parsed.Data), l.Model),
				Hint:   fmt.Sprintf("Run `ollama pull %s` on the lighthouse", l.Model),
			}
		}
	}
	return DoctorCheck{
		Name:   "local_llm",
		Status: "ok",
		Detail: fmt.Sprintf("Connected (%s, model=%s, keep_alive=%s, num_ctx=%d)", l.BaseURL, l.Model, l.KeepAlive, l.NumCtx),
	}
}

func (e *Engine) checkEmbeddingsDoctor(ctx context.Context, cfg Config) DoctorCheck {
	emb := normalizeAssistantEmbedConfig(cfg.Embeddings)
	if !emb.Enabled {
		return DoctorCheck{Name: "embeddings", Status: "skip", Detail: "Vault semantic embeddings disabled"}
	}
	if e.Probes.EmbeddingsProbe != nil {
		return e.Probes.EmbeddingsProbe(ctx, emb)
	}
	chunks, embedded, cErr := e.store.VaultChunkCounts(emb.Model)
	if cErr != nil {
		return DoctorCheck{Name: "embeddings", Status: "warn", Detail: fmt.Sprintf("Vault index query failed: %v", cErr)}
	}
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := memory.EmbedTextsWithResult(pCtx, &http.Client{Timeout: 5 * time.Second}, emb, []string{"vault embedding health check"})
	e.recordVaultEmbedCall(pCtx, emb, "probe", "probes.vault_embeddings", res, err)
	if err != nil {
		return DoctorCheck{
			Name:   "embeddings",
			Status: "warn",
			Detail: fmt.Sprintf("Embedder unreachable (%s, model=%s): %v", emb.BaseURL, emb.Model, err),
			Hint:   fmt.Sprintf("Run `ollama pull %s` on the lighthouse and ensure Ollama is running", emb.Model),
		}
	}
	return DoctorCheck{
		Name:   "embeddings",
		Status: "ok",
		Detail: fmt.Sprintf("Ready (%s, model=%s, chunks=%d/%d embedded)", emb.Provider, emb.Model, embedded, chunks),
	}
}

func (e *Engine) checkTranscribeDoctor(cfg Config) DoctorCheck {
	tcfg := normalizeTranscribeConfig(cfg.Transcribe)
	if !tcfg.Enabled {
		return DoctorCheck{Name: "transcribe", Status: "skip", Detail: "Local audio transcription disabled"}
	}
	if e.Probes.TranscribeProbe != nil {
		return e.Probes.TranscribeProbe(tcfg)
	}
	tr := e.getTranscriber()
	bin := tr.FindBinary(tcfg.Command)
	if bin == "" {
		return DoctorCheck{
			Name:   "transcribe",
			Status: "fail",
			Detail: "whisper-cli not found on lighthouse",
			Hint:   "Install with `brew install whisper-cpp ffmpeg` on the lighthouse",
		}
	}
	ffmpegBin := tr.FindFFmpeg()
	if ffmpegBin == "" {
		return DoctorCheck{
			Name:   "transcribe",
			Status: "fail",
			Detail: "ffmpeg not found on lighthouse",
			Hint:   "Install with `brew install ffmpeg` on the lighthouse",
		}
	}
	modelPath := tr.ResolveModelPath(tcfg.ModelPath)
	if modelPath == "" {
		return DoctorCheck{
			Name:   "transcribe",
			Status: "warn",
			Detail: fmt.Sprintf("whisper-cli (%s) and ffmpeg ready, but no GGML model file found", bin),
			Hint:   "Download ggml-large-v3-turbo-q5_0.bin into <stateRoot>/models/ or ~/.fleet/models/ or set transcribe.model_path",
		}
	}
	return DoctorCheck{
		Name:   "transcribe",
		Status: "ok",
		Detail: fmt.Sprintf("Ready (%s, model=%s, auto=%v)", bin, filepath.Base(modelPath), tcfg.AutoTranscribe == nil || *tcfg.AutoTranscribe),
	}
}

func (e *Engine) checkLighthouseWorkerDoctor(ctx context.Context) DoctorCheck {
	if e.Probes.LighthouseWorkerProbe != nil {
		return e.Probes.LighthouseWorkerProbe(ctx)
	}
	if e.deps == nil {
		return DoctorCheck{Name: "lighthouse_worker", Status: "skip", Detail: "Fleet dependencies unavailable"}
	}
	st := e.deps.LighthouseWorkerStatus()
	if st.Device == "" {
		return DoctorCheck{Name: "lighthouse_worker", Status: "skip", Detail: "Lighthouse device not configured"}
	}
	if st.WorkerOnline {
		if st.InDefaultDevices {
			return DoctorCheck{
				Name:   "lighthouse_worker",
				Status: "warn",
				Detail: fmt.Sprintf("%s worker online, but listed in agent default_devices", st.Device),
				Hint:   fmt.Sprintf("Remove %q from agent default_devices unless normal coding spawns should route to the lighthouse", st.Device),
			}
		}
		return DoctorCheck{
			Name:   "lighthouse_worker",
			Status: "ok",
			Detail: fmt.Sprintf("%s worker online (last_poll=%s, isolated from default_devices)", st.Device, cmp.Or(st.LastPollAt, "just now")),
		}
	}
	if st.LastPollAt != "" {
		return DoctorCheck{
			Name:   "lighthouse_worker",
			Status: "warn",
			Detail: fmt.Sprintf("%s node offline (last_seen=%s)", st.Device, st.LastPollAt),
			Hint:   "Check ~/.local/state/fleet-node/node.log or run `fleet node install` on the lighthouse",
		}
	}
	return DoctorCheck{
		Name:   "lighthouse_worker",
		Status: "skip",
		Detail: fmt.Sprintf("%s node not enabled", st.Device),
		Hint:   "Run `fleet node install` on the lighthouse to enable approval-gated host self-configuration",
	}
}

func (e *Engine) checkInboxDoctor(ctx context.Context, _ Config) DoctorCheck {
	in := e.EffectiveInboxConfig()
	if !in.Enabled {
		return DoctorCheck{Name: "event_inbox", Status: "skip", Detail: "SQS event inbox disabled"}
	}
	if err := validateEventInboxConfig(in); err != nil {
		return DoctorCheck{Name: "event_inbox", Status: "fail", Detail: err.Error()}
	}
	ak, err1 := e.readOPSecretCached(ctx, in.AWSAccessKeyOPRef)
	sk, err2 := e.readOPSecretCached(ctx, in.AWSSecretKeyOPRef)
	if err1 != nil || err2 != nil || ak == "" || sk == "" {
		return DoctorCheck{
			Name:   "event_inbox",
			Status: "fail",
			Detail: fmt.Sprintf("Failed to resolve AWS SQS credentials from 1Password (%v / %v)", err1, err2),
			Hint:   "Verify AWS access_key and secret_key items exist in your 1Password Fleet-Agent vault",
		}
	}
	for name, src := range in.Sources {
		if src.Enabled != nil && !*src.Enabled {
			continue
		}
		if src.WebhookSecretOPRef != "" {
			if val, err := e.readOPSecretCached(ctx, src.WebhookSecretOPRef); err != nil || val == "" {
				return DoctorCheck{
					Name:   "event_inbox",
					Status: "warn",
					Detail: fmt.Sprintf("Webhook source %q secret %s unresolved: %v", name, src.WebhookSecretOPRef, err),
				}
			}
		}
	}
	st := e.InboxStatus()
	if st.LastError != "" && !st.Connected {
		return DoctorCheck{
			Name:   "event_inbox",
			Status: "warn",
			Detail: fmt.Sprintf("SQS inbox (%s) last error: %s", in.AWSRegion, st.LastError),
		}
	}
	return DoctorCheck{
		Name:   "event_inbox",
		Status: "ok",
		Detail: fmt.Sprintf("SQS inbox active (%s, sources=%d, pull=%d, received=%d)", in.AWSRegion, len(st.Sources), len(st.PullSources), st.ReceivedCount),
	}
}
