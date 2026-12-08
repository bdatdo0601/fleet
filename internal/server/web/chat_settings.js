import { api, badge, clear, closeModal, el, field, openModal, toast } from "./lib.js";
import { startMCPOAuth, subscribeMCPOAuthDone } from "./chat_oauth.js";

function makeFeatureCard(title, subtitle, checkbox, bodyChildren, extraClass = "") {
  const statusBadge = badge(checkbox.checked ? "On" : "Off", checkbox.checked ? "ok" : "neutral");
  const bodyEl = el("div", { className: `settings-card-body stack${checkbox.checked ? "" : " hidden"}` }, ...bodyChildren);
  const sync = () => {
    const on = Boolean(checkbox.checked);
    bodyEl.classList.toggle("hidden", !on);
    statusBadge.textContent = on ? "On" : "Off";
    statusBadge.className = `badge badge-${on ? "ok" : "neutral"}`;
  };
  checkbox.addEventListener("change", sync);
  return {
    card: el(
      "section",
      { className: `settings-card${extraClass ? ` ${extraClass}` : ""}` },
      el(
        "div",
        { className: "settings-card-head" },
        el(
          "label",
          { className: "check-row settings-feature-toggle" },
          checkbox,
          el(
            "div",
            { className: "settings-feature-title" },
            el("strong", { text: title }),
            subtitle ? el("div", { className: "small muted", text: subtitle }) : null,
          ),
        ),
        statusBadge,
      ),
      bodyEl,
    ),
    sync,
  };
}

export async function openAssistantSettingsModal(onSaved, onNavigate, opts = {}) {
  let cfgData;
  let timersData;
  try {
    [cfgData, timersData] = await Promise.all([api("GET", "/v1/assistant/config"), api("GET", "/v1/assistant/timers")]);
  } catch (err) {
    toast(err.message, "error");
    return;
  }
  const cfg = cfgData.config || {};
  const models = cfg.models || {};
  const routing = cfg.routing || {};
  const enabledChk = el("input", { type: "checkbox", checked: Boolean(cfg.enabled) });
  const zdrChk = el("input", { type: "checkbox", checked: cfg.zdr !== false });
  const autoApproveChk = el("input", { type: "checkbox", checked: Boolean(cfg.auto_approve) });
  const apiKeyIn = el("input", { type: "password", placeholder: cfg.api_key_hint ? `Current: ${cfg.api_key_hint}` : "sk-or-v1-..." });
  const vaultIn = el("input", { type: "text", value: cfg.vault_path || "", placeholder: cfg.effective_vault_path || "" });
  const vaultExposureSel = el(
    "select",
    null,
    ...[
      { value: "assistant_only", label: "assistant_only (default)" },
      { value: "personal_devices", label: "personal_devices (personal MCP profile)" },
    ].map((opt) => el("option", { value: opt.value, text: opt.label, selected: (cfg.vault_exposure || "assistant_only") === opt.value })),
  );
  const defaultChatIn = el("input", { type: "text", value: models.default_chat || "" });
  const fastIn = el("input", { type: "text", value: models.fast || "" });
  const frontierIn = el("input", { type: "text", value: models.frontier || "" });
  const decisionIn = el("input", { type: "text", value: models.decision || "" });
  const observerIn = el("input", { type: "text", value: models.observer || "" });
  const observerThresholdIn = el("input", { type: "number", value: String(cfg.observer_threshold_tokens ?? 3000), min: "500", step: "250" });
  const observerIdleIn = el("input", { type: "number", value: String(cfg.observer_idle_minutes ?? 30), min: "0" });
  const hbIn = el("input", { type: "number", value: String(cfg.heartbeat_interval_minutes ?? 30), min: "0" });
  const routingModeSel = el(
    "select",
    null,
    ...[
      { value: "hybrid", label: "Hybrid (Auto + 1-tap Retry + HITL)" },
      { value: "gate", label: "HITL Gate Only (Complex asks first)" },
      { value: "auto", label: "Unattended Auto (No HITL)" },
      { value: "off", label: "Off (Always Default Chat Model)" },
    ].map((opt) => el("option", { value: opt.value, text: opt.label, selected: (routing.mode || "hybrid") === opt.value })),
  );
  const grantTurnsIn = el("input", { type: "number", value: String(routing.grant_max_turns ?? 5), min: "1", max: "50" });
  const grantCostIn = el("input", { type: "number", step: "0.05", min: "0.05", value: String(routing.grant_max_cost_usd ?? 0.25) });
  const grantIdleIn = el("input", { type: "number", value: String(routing.grant_idle_minutes ?? 25), min: "1", max: "240" });
  const dailyCapIn = el("input", { type: "number", step: "0.25", min: "0", value: String(routing.daily_soft_cap_usd ?? 0) });
  const topicsCfg = cfg.topics || {};
  const topicArchiveIn = el("input", { type: "number", min: "0", max: "10080", value: String(topicsCfg.auto_archive_minutes ?? 60) });
  const locCfg = cfg.location || {};
  const locPrecisionSel = el(
    "select",
    null,
    ...[
      { value: "coarse", label: "Coarse (~1 km, recommended)" },
      { value: "exact", label: "Exact (~11 m)" },
    ].map((opt) => el("option", { value: opt.value, text: opt.label, selected: (locCfg.precision || "coarse") === opt.value })),
  );
  const locReverseChk = el("input", { type: "checkbox", checked: locCfg.reverse_geocode !== false });
  const locTTLIn = el("input", { type: "number", min: "5", max: "10080", value: String(locCfg.ttl_minutes ?? 360) });
  const locHomeLabelIn = el("input", { type: "text", value: locCfg.home_label || "", placeholder: "e.g. Boston, MA" });
  const locHomeAirportsIn = el("input", {
    type: "text",
    value: Array.isArray(locCfg.home_airports) ? locCfg.home_airports.join(", ") : "",
    placeholder: "e.g. BOS or SFO, OAK, SJC",
  });
  const locDefaultTZIn = el("input", { type: "text", value: locCfg.default_timezone || "", placeholder: "e.g. America/New_York" });

  const extraVaultsList = cfg.extra_vaults || [];
  const extraVaultsIn = el("textarea", {
    rows: "4",
    className: "mono",
    value: JSON.stringify(extraVaultsList, null, 2),
    placeholder: `[{"name":"personal","path":"~/personal-vault","exposure":"assistant_only","read_only":false,"auto_write_dirs":["Inbox"]}]`,
  });
  const mcpList = cfg.mcp_servers || [];
  const mcpIn = el("textarea", { rows: "5", className: "mono", value: JSON.stringify(mcpList, null, 2) });
  const mcpStatusBox = el("div", { className: "stack-sm" });
  const loadMCPStatus = async () => {
    clear(mcpStatusBox);
    try {
      const res = await api("GET", "/v1/assistant/mcp");
      const servers = res.servers || [];
      const byName = new Map((res.statuses || []).map((st) => [st.name, st]));
      if (servers.length === 0) {
        mcpStatusBox.appendChild(el("div", { className: "small muted", text: "No MCP servers configured yet." }));
        return;
      }
      for (const srv of servers) {
        const st = byName.get(srv.name) || {};
        const oauthOn = Boolean(srv.oauth && srv.oauth.enabled);
        const actions = [];
        if (oauthOn) {
          const openTabLink = el("a", {
            className: "btn btn-sm btn-primary hidden",
            target: "_blank",
            rel: "noopener noreferrer",
            text: "Open Sign-In Tab ↗",
          });
          actions.push(
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: st.oauth_authorized ? "Reconnect OAuth" : "Connect OAuth",
              onclick: async () => {
                try {
                  const { startRes, popupBlocked } = await startMCPOAuth(srv.name, {
                    explicitRedirectURI: srv.oauth && srv.oauth.redirect_uri,
                    preferOriginRedirect: true,
                    warnIfInsecure: true,
                  });
                  if (popupBlocked && startRes && startRes.authorize_url) {
                    openTabLink.href = startRes.authorize_url;
                    openTabLink.classList.remove("hidden");
                    toast("Popup blocked — tap Open Sign-In Tab to continue", "warn");
                  }
                } catch (err) {
                  toast(err.message, "error");
                }
              },
            }),
            openTabLink,
          );
          if (st.oauth_authorized) {
            actions.push(
              el("button", {
                type: "button",
                className: "btn btn-sm",
                text: "Disconnect",
                onclick: async () => {
                  try {
                    await api("DELETE", `/v1/assistant/mcp/${encodeURIComponent(srv.name)}/oauth`);
                    toast(`Disconnected OAuth for ${srv.name}`, "ok");
                    await loadMCPStatus();
                  } catch (err) {
                    toast(err.message, "error");
                  }
                },
              }),
            );
          }
        }
        if (srv.enabled) {
          const restartBtn = el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Restart",
            onclick: async () => {
              restartBtn.disabled = true;
              restartBtn.textContent = "Restarting...";
              try {
                const r = await api("POST", `/v1/assistant/mcp/${encodeURIComponent(srv.name)}/restart`);
                if (r && r.status === "oauth_required") {
                  toast(r.next_step || `${srv.name} requires OAuth sign-in`, "warn");
                } else {
                  const count = r && typeof r.tool_count === "number" ? r.tool_count : 0;
                  const added = r && Array.isArray(r.added_tools) ? r.added_tools.length : 0;
                  const removed = r && Array.isArray(r.removed_tools) ? r.removed_tools.length : 0;
                  const diff = added || removed ? ` (+${added}/-${removed})` : "";
                  toast(`Restarted ${srv.name} (${count} tool(s)${diff})`, "ok");
                }
              } catch (err) {
                toast(err.message, "error");
              } finally {
                restartBtn.disabled = false;
                restartBtn.textContent = "Restart";
                await loadMCPStatus();
              }
            },
          });
          actions.push(restartBtn);
        }
        const loadMode = srv.load_mode === "on_demand" ? "on_demand" : "default";
        let detail = "";
        if (st.error) {
          detail = st.error;
        } else if (!srv.enabled) {
          detail = "Disabled";
        } else if (loadMode === "on_demand") {
          detail = st.connected
            ? `On-demand · ${st.tool_count || 0} tool(s) ready`
            : "On-demand (loads via skill)";
        } else {
          detail = `${st.tool_count || 0} tool(s) ready`;
        }
        mcpStatusBox.appendChild(
          el(
            "div",
            { className: "gen-native-card" },
            el(
              "div",
              { className: "gen-mini-row" },
              el("strong", { text: srv.name }),
              badge(srv.transport || "stdio", "neutral"),
              badge(loadMode, loadMode === "on_demand" ? "info" : "neutral"),
              badge(srv.exposure === "personal_devices" ? "personal_devices" : "assistant_only", srv.exposure === "personal_devices" ? "ok" : "neutral"),
              oauthOn ? badge(st.oauth_authorized ? "OAuth: Authorized" : "OAuth: Not connected", st.oauth_authorized ? "ok" : "warn") : null,
            ),
            el("div", { className: "small muted", text: detail }),
            actions.length > 0 ? el("div", { className: "actions-row mt-1" }, ...actions) : null,
          ),
        );
      }
    } catch (err) {
      mcpStatusBox.appendChild(el("div", { className: "small muted", text: `Failed to load MCP status: ${err.message}` }));
    }
  };
  void loadMCPStatus();
  const unsubOAuth = subscribeMCPOAuthDone(() => {
    void loadMCPStatus();
  });

  const credsIn = el("textarea", {
    rows: "4",
    className: "mono",
    placeholder: `[{"alias":"linear","op_ref":"op://Fleet-Agent/Linear/token","allowed_hosts":["api.linear.app"],"require_approval":true}]`,
  });

  const notifCfg = cfg.notifications || {};
  const discCfg = cfg.discord || {};
  const sharedBaseURLIn = el("input", {
    type: "text",
    value: discCfg.fleet_base_url || notifCfg.fleet_base_url || "",
    placeholder: "https://fleet.example.com",
  });

  const notifEnabledChk = el("input", { type: "checkbox", checked: Boolean(notifCfg.enabled) });
  const notifApprovalsChk = el("input", { type: "checkbox", checked: notifCfg.notify_approvals !== false });
  const notifWebhookRefIn = el("input", { type: "text", value: notifCfg.discord_webhook_op_ref || "", placeholder: "op://Fleet-Agent/Discord/webhook" });
  const notifMinPrioSel = el(
    "select",
    null,
    ...["low", "normal", "urgent"].map((p) => el("option", { value: p, text: p, selected: (notifCfg.min_priority || "normal") === p })),
  );
  const notifChannelRefsIn = el("textarea", {
    rows: "3",
    className: "mono",
    value: JSON.stringify(notifCfg.discord_channel_op_refs || {}, null, 2),
    placeholder: `{"approvals":"op://Fleet-Agent/Discord-Approvals/webhook"}`,
  });

  const discEnabledChk = el("input", { type: "checkbox", checked: Boolean(discCfg.enabled) });
  const discAutoSyncChk = el("input", { type: "checkbox", checked: discCfg.auto_sync_channels !== false });
  const discAllowApprovalsChk = el("input", { type: "checkbox", checked: discCfg.allow_approvals !== false });
  const discAutoApproveChk = el("input", { type: "checkbox", checked: Boolean(discCfg.auto_approve) });
  const discMirrorWebChk = el("input", { type: "checkbox", checked: discCfg.mirror_web_turns !== false });
  const discSilentMirrorsChk = el("input", { type: "checkbox", checked: discCfg.silent_web_mirrors !== false });
  const discTokenRefIn = el("input", { type: "text", value: discCfg.bot_token_op_ref || "", placeholder: "op://Fleet-Agent/Discord/bot_token" });
  const discUserIDIn = el("input", { type: "text", value: discCfg.authorized_user_id || "", placeholder: "18-digit Discord User ID" });
  const discGuildIDIn = el("input", { type: "text", value: discCfg.guild_id || "", placeholder: "Auto-detected if in 1 server" });
  const discCategoryIn = el("input", { type: "text", value: discCfg.category_name || "Fleet Assistant", placeholder: "Fleet Assistant" });
  const discPingNameIn = el("input", { type: "text", value: discCfg.ping_channel_name || "pings", placeholder: "pings" });
  const discPingIDIn = el("input", { type: "text", value: discCfg.ping_channel_id || "", placeholder: "Auto-synced #pings channel ID" });
  const discAsyncPingSecIn = el("input", { type: "number", min: "5", max: "3600", value: String(discCfg.async_ping_min_seconds ?? 30) });
  const discChannelsIn = el("textarea", {
    rows: "4",
    className: "mono",
    value: JSON.stringify(discCfg.channels || {}, null, 2),
    placeholder: `{"general":"123456789012345678","fleet-ops":"234567890123456789","briefing":"345678901234567890"}`,
  });

  const sbCfg = cfg.sandbox || {};
  const sbEnabledChk = el("input", { type: "checkbox", checked: Boolean(sbCfg.enabled) });
  const sbCodeModeSel = el(
    "select",
    {},
    el("option", { value: "code_only", text: "Code Only (Default)", selected: (sbCfg.code_mode || "code_only") === "code_only" }),
    el("option", { value: "hybrid", text: "Hybrid (Direct + Code)", selected: sbCfg.code_mode === "hybrid" }),
    el("option", { value: "off", text: "Off (Direct Tools Only)", selected: sbCfg.code_mode === "off" }),
  );
  const sbCodeAprTimeoutIn = el("input", { type: "number", min: "15", max: "600", value: String(sbCfg.code_approval_timeout_sec ?? 120) });
  const sbCPUsIn = el("input", { type: "number", min: "1", max: "8", value: String(sbCfg.cpus ?? 4) });
  const sbMemIn = el("input", { type: "number", min: "256", max: "8192", step: "128", value: String(sbCfg.memory_mb ?? 4096) });
  const sbIdleIn = el("input", { type: "number", min: "1", max: "120", value: String(sbCfg.idle_minutes ?? 20) });
  const sbRetentionIn = el("input", { type: "number", min: "0", max: "365", value: String(sbCfg.retention_days ?? 7) });
  const sbMaxFileIn = el("input", { type: "number", min: "1", max: "100", value: String(sbCfg.max_file_mb ?? 50) });
  const sbMaxActiveIn = el("input", { type: "number", min: "1", max: "3", value: String(sbCfg.max_active ?? 3) });
  const sbProfiles = new Set(sbCfg.profiles || []);
  const sbProfileChks = {
    browser: el("input", { type: "checkbox", checked: sbProfiles.has("browser") }),
    office: el("input", { type: "checkbox", checked: sbProfiles.has("office") }),
    media: el("input", { type: "checkbox", checked: sbProfiles.has("media") }),
  };

  const haCfg = cfg.host_access || {};
  const haEnabledChk = el("input", { type: "checkbox", checked: Boolean(haCfg.enabled) });
  const haAllowExecChk = el("input", { type: "checkbox", checked: Boolean(haCfg.allow_exec) });
  const haAutoReadChk = el("input", { type: "checkbox", checked: Boolean(haCfg.auto_allow_read_exec) });
  const haTimeoutIn = el("input", { type: "number", min: "1", max: "120", value: String(haCfg.exec_timeout_sec ?? 30) });
  const haPathsIn = el("textarea", {
    rows: "4",
    className: "mono",
    value: JSON.stringify(haCfg.paths || [], null, 2),
    placeholder: `[{"name":"dotfiles","path":"~/.config","mode":"read_write"},{"name":"logs","path":"~/.fleet","mode":"read_only","include":["*.log"]}]`,
  });

  const localCfg = cfg.local_llm || {};
  const localEnabledChk = el("input", { type: "checkbox", checked: Boolean(localCfg.enabled) });
  const localURLIn = el("input", { type: "text", value: localCfg.base_url || "", placeholder: "http://127.0.0.1:11434/v1" });
  const localModelIn = el("input", { type: "text", value: localCfg.model || "", placeholder: "qwen3:8b" });
  const localKeepAliveIn = el("input", { type: "text", value: localCfg.keep_alive || "", placeholder: "2m" });
  const localNumCtxIn = el("input", { type: "number", min: "2048", max: "65536", step: "1024", value: String(localCfg.num_ctx ?? 16384) });

  const embedCfg = cfg.embeddings || {};
  const embedEnabledChk = el("input", { type: "checkbox", checked: Boolean(embedCfg.enabled) });
  const embedProvSel = el(
    "select",
    null,
    ...["ollama", "openai"].map((p) => el("option", { value: p, text: p, selected: (embedCfg.provider || "ollama") === p })),
  );
  const embedURLIn = el("input", { type: "text", value: embedCfg.base_url || "", placeholder: "http://127.0.0.1:11434" });
  const embedModelIn = el("input", { type: "text", value: embedCfg.model || "", placeholder: "nomic-embed-text" });
  const embedKeepAliveIn = el("input", { type: "text", value: embedCfg.keep_alive || "", placeholder: "5m" });

  const evCfg = cfg.events || {};
  const evProactiveCfg = evCfg.proactive || {};
  const evAlertCfg = evCfg.alerting || {};
  const evDefaultPolicy = evAlertCfg.default_policy || {};
  const evEnabledChk = el("input", { type: "checkbox", checked: evCfg.enabled !== false });
  const evAgentNotifySelected = new Set(
    Array.isArray(evProactiveCfg.agent_notify_states)
      ? evProactiveCfg.agent_notify_states.map((s) => String(s).trim().toLowerCase())
      : ["idle", "waiting_permission", "waiting_question"],
  );
  const evAgentNotifyOptions = [
    { value: "idle", label: "Idle (turn completed)" },
    { value: "waiting_permission", label: "Waiting Permission" },
    { value: "waiting_question", label: "Waiting Question" },
    { value: "working", label: "Working" },
    { value: "waiting_process", label: "Waiting Process (background)" },
    { value: "closed", label: "Closed" },
  ];
  const evAgentNotifyChecks = evAgentNotifyOptions.map((opt) => ({
    value: opt.value,
    label: opt.label,
    chk: el("input", {
      type: "checkbox",
      checked: evAgentNotifySelected.has(opt.value),
      dataset: { agentNotifyState: opt.value },
    }),
  }));
  const evDefaultPingSel = el(
    "select",
    null,
    ...[
      { value: "opt_in", label: "Opt-in only (Sacred — Notify Jobs & critical only)" },
      { value: "smart", label: "Smart (System-1 LLM gate)" },
      { value: "action_only", label: "Actionable items only" },
      { value: "urgent_only", label: "Urgent alerts only" },
      { value: "always", label: "Always ping" },
      { value: "never", label: "Never ping" },
    ].map((opt) =>
      el("option", { value: opt.value, text: opt.label, selected: (evDefaultPolicy.discord_ping || "opt_in") === opt.value }),
    ),
  );
  const evDefaultChannelNotifySel = el(
    "select",
    null,
    ...[
      { value: "smart", label: "Smart (quiet mirrors when #pings fires)" },
      { value: "silent", label: "Silent mirrors" },
      { value: "loud", label: "Loud mirrors" },
      { value: "off", label: "Off (no channel mirror)" },
    ].map((opt) =>
      el("option", { value: opt.value, text: opt.label, selected: (evDefaultPolicy.channel_notify || "smart") === opt.value }),
    ),
  );
  const evSmartPingChk = el("input", { type: "checkbox", checked: evAlertCfg.smart_ping_gate !== false });
  const evQuietStartIn = el("input", { type: "text", value: evCfg.quiet_hours_start || "23:00", placeholder: "23:00" });
  const evQuietEndIn = el("input", { type: "text", value: evCfg.quiet_hours_end || "07:00", placeholder: "07:00" });
  const evTZIn = el("input", { type: "text", value: evCfg.timezone || "Local", placeholder: "Local" });
  const evDwellIn = el("input", { type: "number", min: "1", value: String(evCfg.waiting_dwell_minutes ?? 2) });
  const evCooldownIn = el("input", { type: "number", min: "1", value: String(evCfg.escalation_cooldown_minutes ?? 30) });

  const transCfg = cfg.transcribe || {};
  const transEnabledChk = el("input", { type: "checkbox", checked: Boolean(transCfg.enabled) });
  const transAutoChk = el("input", { type: "checkbox", checked: transCfg.auto_transcribe !== false });
  const transModelIn = el("input", { type: "text", value: transCfg.model_path || "", placeholder: "~/.fleet/models/ggml-small.en.bin" });
  const transLangIn = el("input", { type: "text", value: transCfg.language || "", placeholder: "auto" });

  const extraPkgsSummary = [
    ...(sbCfg.extra_apt_packages || []).map((p) => `apt:${p}`),
    ...(sbCfg.extra_pip_packages || []).map((p) => `pip:${p}`),
  ];

  const doctorBox = el("div", { className: "stack-sm mt-2" });
  const renderDoctorResults = (rep) => {
    clear(doctorBox);
    for (const c of rep.checks || []) {
      const variant = c.status === "ok" ? "ok" : c.status === "fail" ? "danger" : c.status === "warn" ? "warn" : "neutral";
      doctorBox.appendChild(
        el(
          "div",
          { className: "gen-native-card" },
          el("div", { className: "gen-mini-row" }, el("strong", { text: c.name }), badge(c.status, variant)),
          el("div", { className: "small", text: c.detail || "" }),
          c.hint ? el("div", { className: "small muted mono mt-1", text: c.hint }) : null,
        ),
      );
    }
  };

  // --- Tab 1: General ---
  const generalPanel = el(
    "div",
    { className: "settings-panel stack" },
    el(
      "section",
      { className: "settings-card" },
      el("h4", { className: "card-title mb-2", text: "Core Assistant" }),
      el(
        "div",
        { className: "stack-sm" },
        el("label", { className: "check-row" }, enabledChk, el("span", { text: "Enable always-on scheduler & heartbeat" })),
        el("label", { className: "check-row" }, zdrChk, el("span", { text: "Enforce OpenRouter Zero Data Retention (ZDR)" })),
        el("label", { className: "check-row" }, autoApproveChk, el("span", { text: "Auto-approve all tool calls & frontier escalations (bypass HITL)" })),
      ),
    ),
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "API & Heartbeat" }),
      el(
        "div",
        { className: "grid-2" },
        field("OpenRouter API Key (blank = keep current)", apiKeyIn),
        field("Heartbeat Interval (mins, 0=off)", hbIn),
      ),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Test Connection",
          onclick: async () => {
            try {
              await api("POST", "/v1/assistant/test");
              toast("OpenRouter connection OK", "ok");
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    ),
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Primary Obsidian Vault" }),
      field("Obsidian Vault Path on Lighthouse", vaultIn, el("div", { className: "small muted", text: `Active: ${cfg.effective_vault_path || ""}` })),
      field("Primary Vault Exposure (MCP Profile)", vaultExposureSel),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Open Observational Memory",
          onclick: () => {
            closeModal();
            if (onNavigate) {
              onNavigate("#skills/memory");
            } else {
              window.location.hash = "#skills/memory";
            }
          },
        }),
      ),
    ),
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Location & Travel Defaults" }),
      el("div", { className: "small muted", text: "Location sharing is opt-in per device. Used by Maps, Flights, and personal MCP tools." }),
      el(
        "div",
        { className: "grid-2" },
        field("Precision", locPrecisionSel),
        field("Cache TTL (minutes)", locTTLIn),
        field("Home City / Label (fallback)", locHomeLabelIn),
        field("Home Airports (IATA/ICAO, comma-separated)", locHomeAirportsIn),
        field("Default Timezone (IANA)", locDefaultTZIn),
      ),
      el("label", { className: "check-row" }, locReverseChk, el("span", { text: "Reverse-geocode coarse coordinates to city/region (cached)" })),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Clear Cached Location",
          onclick: async () => {
            try {
              await api("DELETE", "/v1/assistant/location");
              toast("Cleared cached server location", "ok");
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    ),
  );

  // --- Tab 2: Models & AI ---
  const localFeature = makeFeatureCard(
    "Local LLM (Ollama / MLX)",
    "Routing for local/<model> alias & private Observer/Reflector",
    localEnabledChk,
    [
      el(
        "div",
        { className: "grid-2" },
        field("Base URL", localURLIn),
        field("Default Model", localModelIn),
        field("Keep Alive", localKeepAliveIn),
        field("Num Context (tokens)", localNumCtxIn),
      ),
    ],
  );
  const embedFeature = makeFeatureCard(
    "Vault Semantic Search (Embeddings)",
    "Hybrid FTS5 + cosine vector search for Obsidian vaults",
    embedEnabledChk,
    [
      el(
        "div",
        { className: "grid-2" },
        field("Provider", embedProvSel),
        field("Base URL", embedURLIn),
        field("Model", embedModelIn),
        field("Keep Alive", embedKeepAliveIn),
      ),
    ],
  );
  const transFeature = makeFeatureCard(
    "Local Voice Transcription (Whisper)",
    "Local whisper-cli + ffmpeg transcription",
    transEnabledChk,
    [
      el("label", { className: "check-row" }, transAutoChk, el("span", { text: "Auto-transcribe uploaded voice/audio attachments on arrival" })),
      el(
        "div",
        { className: "grid-2" },
        field("Whisper Model Path (optional auto-detect)", transModelIn),
        field("Language (auto or ISO code)", transLangIn),
      ),
    ],
  );

  const modelsPanel = el(
    "div",
    { className: "settings-panel stack hidden" },
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Cloud Models & Observer" }),
      el(
        "div",
        { className: "grid-2" },
        field("Default Chat Model", defaultChatIn),
        field("Fast / Heartbeat Model", fastIn),
        field("Frontier Model", frontierIn),
        field("Decision Model", decisionIn),
        field("Observer / Reflector Model", observerIn),
        field("Observer Threshold (tokens)", observerThresholdIn),
        field("Observer Idle Flush (mins, 0=off)", observerIdleIn),
      ),
    ),
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Frontier Auto-Routing & Topic Grants" }),
      el(
        "div",
        { className: "grid-2" },
        field("Routing Mode", routingModeSel),
        field("Topic Grant Max Turns", grantTurnsIn),
        field("Topic Grant Budget ($)", grantCostIn),
        field("Topic Grant Idle Timeout (mins)", grantIdleIn),
        field("Daily Spend Soft Cap ($, 0=off)", dailyCapIn),
        field("Topic Auto-Archive Idle (mins, 0=off)", topicArchiveIn),
      ),
    ),
    localFeature.card,
    embedFeature.card,
    transFeature.card,
  );

  // --- Tab 3: Integrations ---
  const mcpDetails = el(
    "details",
    { className: "details-box m-0", open: mcpList.length === 0 },
    el("summary", { text: `Edit MCP Servers JSON (${mcpList.length})` }),
    el("div", { className: "mt-2" }, field("External stdio / HTTP MCP Servers (JSON)", mcpIn)),
  );
  const extraVaultsDetails = el(
    "details",
    { className: "details-box m-0", open: extraVaultsList.length > 0 },
    el("summary", { text: `Mounted Extra Vaults (${extraVaultsList.length})` }),
    el(
      "div",
      { className: "mt-2" },
      field(
        "Extra Vaults (JSON)",
        extraVaultsIn,
        el("div", { className: "small muted", text: "Extra vaults are never scaffolded; writes/deletes outside auto_write_dirs require approval." }),
      ),
    ),
  );
  const credsDetails = el(
    "details",
    { className: "details-box m-0" },
    el("summary", { text: "Replace 1Password Credential Aliases (JSON)" }),
    el("div", { className: "mt-2" }, field("Credential Aliases (optional JSON, replaces current list)", credsIn)),
  );

  const integrationsPanel = el(
    "div",
    { className: "settings-panel stack hidden" },
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "MCP Servers & OAuth" }),
      mcpStatusBox,
      mcpDetails,
    ),
    extraVaultsDetails,
    credsDetails,
  );

  // --- Tab 4: Sandbox & Host ---
  const sandboxFeature = makeFeatureCard(
    "Apple Container Micro-VM Sandbox",
    "Isolated micro-VM for file reading, media & document generation",
    sbEnabledChk,
    [
      el(
        "div",
        { className: "grid-2" },
        field("Tool Calling Mode", sbCodeModeSel),
        field("Live Approval Wait Timeout (s, 15-600)", sbCodeAprTimeoutIn),
        field("CPUs (1-8)", sbCPUsIn),
        field("Memory MB (256-8192)", sbMemIn),
        field("Idle Auto-Stop (mins)", sbIdleIn),
        field("Workspace Auto-Cleanup (days, 0 = off)", sbRetentionIn),
        field("Max File Size (MB)", sbMaxFileIn),
        field("Max Active VMs (1-3)", sbMaxActiveIn),
      ),
      el(
        "div",
        { className: "stack-sm" },
        el("div", { className: "small muted", text: "Optional sandbox capability profiles (rebuild image after toggling):" }),
        el("label", { className: "check-row" }, sbProfileChks.browser, el("span", { text: "browser (headless Chromium + Playwright)" })),
        el("label", { className: "check-row" }, sbProfileChks.office, el("span", { text: "office (LibreOffice headless DOCX/XLSX/PPTX → PDF)" })),
        el("label", { className: "check-row" }, sbProfileChks.media, el("span", { text: "media (ffmpeg audio/video processing)" })),
      ),
      extraPkgsSummary.length > 0
        ? el("div", { className: "small muted mono", text: `Custom packages: ${extraPkgsSummary.join(", ")}` })
        : el("div", { className: "small muted", text: "Pre-baked offline PDF/Office/CSV/chart toolkit; extra packages are approval-gated." }),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Build Sandbox Image",
          onclick: async (ev) => {
            const btn = ev.currentTarget;
            btn.disabled = true;
            btn.textContent = "Building…";
            try {
              const res = await api("POST", "/v1/assistant/sandbox/build", { rebuild_base: false });
              toast(`Sandbox image ready: ${res.image}`, "ok");
            } catch (err) {
              toast(err.message, "error");
            } finally {
              btn.disabled = false;
              btn.textContent = "Build Sandbox Image";
            }
          },
        }),
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Reset Sandbox",
          onclick: async () => {
            try {
              await api("POST", "/v1/assistant/sandbox/reset", { channel: localStorage.getItem("fleet_chat_channel") || "general", clear_output: true });
              toast("Sandbox reset", "ok");
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    ],
  );
  const hostAccessFeature = makeFeatureCard(
    "Host File & Seatbelt Shell Access",
    "Scoped host file reads/writes (Layer A) and macOS Seatbelt host_exec over gui/<uid> sandbox-agent (Layer B). Secret stores remain hard-denied; writes and Tier-1 commands always require HITL approval.",
    haEnabledChk,
    [
      el("label", { className: "check-row" }, haAllowExecChk, el("span", { text: "Enable Seatbelt-sandboxed host_exec (direct chat only)" })),
      el("label", { className: "check-row" }, haAutoReadChk, el("span", { text: "Auto-allow safe read-only argv commands in host_exec (ls, rg, git status/diff/log, brew list, launchctl list)" })),
      field("host_exec Timeout (seconds, 1-120)", haTimeoutIn),
      field("Allowed Host Paths (JSON array)", haPathsIn),
    ],
  );
  const sandboxPanel = el("div", { className: "settings-panel stack hidden" }, sandboxFeature.card, hostAccessFeature.card);

  // --- Tab 5: Alerts & Discord ---
  const discChannelsDetails = el(
    "details",
    { className: "details-box m-0" },
    el("summary", { text: "1-to-1 Channel Map (JSON override)" }),
    el("div", { className: "mt-2" }, field("Channel Map", discChannelsIn)),
  );
  const notifChannelRefsDetails = el(
    "details",
    { className: "details-box m-0" },
    el("summary", { text: "Per-Category / Channel Webhook Refs (optional JSON)" }),
    el("div", { className: "mt-2" }, field("Channel Webhook Refs", notifChannelRefsIn)),
  );

  const eventsFeature = makeFeatureCard(
    "Events & Smart Alerting",
    "Smart event routing from Event Bus (#events log always stays on)",
    evEnabledChk,
    [
      el(
        "div",
        { className: "grid-2" },
        field("Default Discord Ping Policy", evDefaultPingSel),
        field("Default Channel Mirrors", evDefaultChannelNotifySel),
      ),
      el("label", { className: "check-row" }, evSmartPingChk, el("span", { text: "Smart Ping Gate (use System-1 LLM when policy is Smart)" })),
      el(
        "div",
        { className: "grid-2" },
        field("Quiet Hours Start (HH:MM)", evQuietStartIn),
        field("Quiet Hours End (HH:MM)", evQuietEndIn),
        field("Timezone (Local, UTC, IANA)", evTZIn),
        field("Waiting Dwell Alert (mins)", evDwellIn),
        field("Escalation Cooldown (mins)", evCooldownIn),
      ),
      field(
        "Agent Transition Notifications",
        el(
          "div",
          { className: "stack-sm" },
          el(
            "div",
            { className: "grid-2" },
            ...evAgentNotifyChecks.map((item) => el("label", { className: "check-row" }, item.chk, el("span", { text: item.label }))),
          ),
          el("div", {
            className: "small muted",
            text: "Actionable states for proactive triage and default watches. Explicit per-session watches override this list.",
          }),
        ),
      ),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Manage Notify Jobs →",
          onclick: () => {
            closeModal();
            if (onNavigate) {
              onNavigate("#inbox/notify");
            } else {
              window.location.hash = "#inbox/notify";
            }
          },
        }),
      ),
    ],
  );

  const discordBotFeature = makeFeatureCard(
    "Discord Bot (Two-Way Sync & Approvals)",
    "Interactive 1-to-1 channel mirroring & Approve / Deny buttons",
    discEnabledChk,
    [
      el("label", { className: "check-row" }, discAutoSyncChk, el("span", { text: "Auto-manage Discord channels under category (requires Manage Channels)" })),
      el("label", { className: "check-row" }, discAllowApprovalsChk, el("span", { text: "Allow interactive Approve / Deny buttons in Discord" })),
      el("label", { className: "check-row" }, discAutoApproveChk, el("span", { text: "Auto-approve Discord turns (bypass HITL for Discord messages)" })),
      el("label", { className: "check-row" }, discMirrorWebChk, el("span", { text: "Mirror Fleet Console & timer turns to Discord (keeps history synced)" })),
      el("label", { className: "check-row" }, discSilentMirrorsChk, el("span", { text: "Suppress notifications on Web mirrors (flags: 4096; ping #pings only when async/done)" })),
      el(
        "div",
        { className: "grid-2" },
        field("Bot Token 1Password Ref", discTokenRefIn),
        field("Authorized Discord User ID", discUserIDIn),
        field("Discord Server ID (optional if 1 server)", discGuildIDIn),
        field("Category Name", discCategoryIn),
        field("Ping Channel Name", discPingNameIn),
        field("Ping Channel ID (auto-synced)", discPingIDIn),
        field("Async Done Ping Threshold (sec)", discAsyncPingSecIn),
      ),
      discChannelsDetails,
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Sync Discord Channels",
          onclick: async (ev) => {
            const btn = ev.currentTarget;
            btn.disabled = true;
            btn.textContent = "Syncing…";
            try {
              const res = await api("POST", "/v1/assistant/discord/sync");
              const s = res.sync || {};
              if (s.guild_id) {
                discGuildIDIn.value = s.guild_id;
              }
              if (s.ping_channel_id) {
                discPingIDIn.value = s.ping_channel_id;
              }
              if (s.channels) {
                discChannelsIn.value = JSON.stringify(s.channels, null, 2);
              }
              toast(
                `Synced ${Object.keys(s.channels || {}).length} Discord channel(s) (created: ${(s.created_in_discord || []).length}, adopted: ${(s.adopted_in_discord || []).length})`,
                "ok",
              );
            } catch (err) {
              toast(err.message, "error");
            } finally {
              btn.disabled = false;
              btn.textContent = "Sync Discord Channels";
            }
          },
        }),
      ),
    ],
  );

  const discordWebhookFeature = makeFeatureCard(
    "Discord Webhooks (Read-Only Fallback)",
    "Optional if Two-Way Discord Bot is enabled above",
    notifEnabledChk,
    [
      el("label", { className: "check-row" }, notifApprovalsChk, el("span", { text: "Notify immediately on pending HITL approvals" })),
      el(
        "div",
        { className: "grid-2" },
        field("Discord Webhook 1Password Ref", notifWebhookRefIn),
        field("Minimum Outbox Priority", notifMinPrioSel),
      ),
      notifChannelRefsDetails,
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Test Discord Alert",
          onclick: async () => {
            try {
              await api("POST", "/v1/assistant/notifications/test");
              toast("Test Discord alert sent", "ok");
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    ],
  );

  const alertsPanel = el(
    "div",
    { className: "settings-panel stack hidden" },
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Deep Links" }),
      field("Fleet Console Base URL (shared by Discord Bot & Webhooks)", sharedBaseURLIn),
    ),
    eventsFeature.card,
    discordBotFeature.card,
    discordWebhookFeature.card,
  );

  // --- Tab 6: Timers & Health ---
  const timersHeading = el("h4", { className: "card-title m-0", text: `Scheduled Timers (${(timersData.timers || []).length})` });
  const timersListEl = el("div", { className: "stack-sm" });

  const renderTimersList = (timers) => {
    timersHeading.textContent = `Scheduled Timers (${timers.length})`;
    clear(timersListEl);
    if (timers.length === 0) {
      timersListEl.appendChild(el("div", { className: "small muted", text: "No timers scheduled yet." }));
      return;
    }
    for (const t of timers) {
      const meta = [el("strong", { className: "small", text: t.name }), badge(`#${t.channel_id}`, "neutral")];
      if (t.topic_id) {
        meta.push(badge("topic", "neutral"));
      }
      if (t.max_runs > 0) {
        meta.push(badge(`${t.run_count || 0}/${t.max_runs}`, "neutral"));
      }
      if (t.enabled === false) {
        meta.push(badge("done", "neutral"));
      }
      meta.push(el("span", { className: "small muted", text: `next ${t.next_run_at || "-"}` }));
      timersListEl.appendChild(
        el(
          "div",
          { className: "gen-mini-row" },
          el("div", { className: "actions-row" }, ...meta),
          el("button", {
            type: "button",
            className: "btn btn-sm btn-danger",
            text: "Delete",
            onclick: async () => {
              try {
                await api("DELETE", `/v1/assistant/timers/${encodeURIComponent(t.id)}`);
                toast(`Deleted timer ${t.name}`, "ok");
                await reloadTimers();
              } catch (err) {
                toast(err.message, "error");
              }
            },
          }),
        ),
      );
    }
  };

  const reloadTimers = async () => {
    try {
      const next = await api("GET", "/v1/assistant/timers");
      renderTimersList(next.timers || []);
    } catch (err) {
      toast(err.message, "error");
    }
  };
  renderTimersList(timersData.timers || []);

  const timersPanel = el(
    "div",
    { className: "settings-panel stack hidden" },
    el(
      "section",
      { className: "settings-card stack" },
      el(
        "div",
        { className: "card-header m-0" },
        timersHeading,
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "+ Weekday Morning Briefing (8am)",
          onclick: async () => {
            try {
              await api("POST", "/v1/assistant/timers", {
                channel_id: "briefing",
                name: "morning-briefing",
                schedule_kind: "cron",
                cron_expr: "0 8 * * 1-5",
                prompt: "Morning briefing: check waiting Fleet agents, unread Slack channels, and today's calendar/vault tasks, then send a concise summary.",
              });
              toast("Added 8:00 AM weekday briefing timer", "ok");
              await reloadTimers();
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
      timersListEl,
    ),
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Diagnostics & Doctor" }),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm btn-primary",
          text: "Run Doctor",
          onclick: async () => {
            try {
              const rep = await api("GET", "/v1/assistant/doctor");
              renderDoctorResults(rep);
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Test OpenRouter",
          onclick: async () => {
            try {
              await api("POST", "/v1/assistant/test");
              toast("OpenRouter connection OK", "ok");
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
      doctorBox,
    ),
  );

  // --- Tab Navigation & Shell ---
  const tabSpecs = [
    { id: "general", label: "General", panel: generalPanel },
    { id: "models", label: "Models & AI", panel: modelsPanel },
    { id: "integrations", label: "Integrations", panel: integrationsPanel },
    { id: "sandbox", label: "Sandbox & Host", panel: sandboxPanel },
    { id: "alerts", label: "Alerts & Discord", panel: alertsPanel },
    { id: "timers", label: "Timers & Health", panel: timersPanel },
  ];
  const initialTab = tabSpecs.some((t) => t.id === opts.initialTab) ? opts.initialTab : "general";
  const tabButtons = new Map();

  const selectTab = (tabId) => {
    for (const t of tabSpecs) {
      const active = t.id === tabId;
      t.panel.classList.toggle("hidden", !active);
      const btn = tabButtons.get(t.id);
      if (btn) {
        btn.classList.toggle("active", active);
        btn.setAttribute("aria-selected", active ? "true" : "false");
      }
    }
  };

  const navList = el(
    "nav",
    { className: "settings-nav", role: "tablist", "aria-label": "Assistant settings sections" },
    ...tabSpecs.map((t) => {
      const btn = el("button", {
        type: "button",
        role: "tab",
        className: "settings-nav-btn",
        dataset: { settingsTab: t.id },
        text: t.label,
        onclick: () => selectTab(t.id),
      });
      tabButtons.set(t.id, btn);
      return btn;
    }),
  );

  const focusInvalidField = (tabId, inputEl, detailsEl = null) => {
    selectTab(tabId);
    if (detailsEl) {
      detailsEl.open = true;
    }
    if (inputEl && typeof inputEl.focus === "function") {
      inputEl.focus();
    }
  };

  const saveBtn = el("button", {
    type: "button",
    className: "btn btn-primary",
    text: "Save Settings",
    onclick: async () => {
      let mcpServers = cfg.mcp_servers || [];
      try {
        mcpServers = JSON.parse(mcpIn.value || "[]");
      } catch {
        focusInvalidField("integrations", mcpIn, mcpDetails);
        toast("Invalid MCP servers JSON", "error");
        return;
      }
      let extraVaults = cfg.extra_vaults || [];
      try {
        extraVaults = JSON.parse(extraVaultsIn.value || "[]");
        if (!Array.isArray(extraVaults)) {
          throw new Error("extra_vaults must be a JSON array");
        }
      } catch {
        focusInvalidField("integrations", extraVaultsIn, extraVaultsDetails);
        toast("Invalid extra vaults JSON", "error");
        return;
      }
      let hostPaths = haCfg.paths || [];
      try {
        hostPaths = JSON.parse(haPathsIn.value || "[]");
        if (!Array.isArray(hostPaths)) {
          throw new Error("host_access.paths must be a JSON array");
        }
      } catch {
        focusInvalidField("sandbox", haPathsIn);
        toast("Invalid host_access paths JSON", "error");
        return;
      }
      let credentialsPayload = null;
      if (credsIn.value.trim()) {
        try {
          credentialsPayload = JSON.parse(credsIn.value);
        } catch {
          focusInvalidField("integrations", credsIn, credsDetails);
          toast("Invalid credentials JSON", "error");
          return;
        }
      }
      let discordChannelOPRefs = {};
      if (notifChannelRefsIn.value.trim()) {
        try {
          discordChannelOPRefs = JSON.parse(notifChannelRefsIn.value);
        } catch {
          focusInvalidField("alerts", notifChannelRefsIn, notifChannelRefsDetails);
          toast("Invalid Discord channel refs JSON", "error");
          return;
        }
      }
      let discordChannels = {};
      if (discChannelsIn.value.trim()) {
        try {
          discordChannels = JSON.parse(discChannelsIn.value);
        } catch {
          focusInvalidField("alerts", discChannelsIn, discChannelsDetails);
          toast("Invalid Discord channel map JSON", "error");
          return;
        }
      }

      const baseURL = sharedBaseURLIn.value.trim();
      const payload = {
        enabled: enabledChk.checked,
        zdr: zdrChk.checked,
        auto_approve: autoApproveChk.checked,
        base_url: cfg.base_url,
        data_collection: cfg.data_collection,
        vault_path: vaultIn.value.trim(),
        vault_exposure: vaultExposureSel.value,
        auto_write_dirs: cfg.auto_write_dirs,
        extra_vaults: extraVaults,
        git_auto_commit: cfg.git_auto_commit !== false,
        heartbeat_interval_minutes: Number.parseInt(hbIn.value || "0", 10) || 0,
        observer_threshold_tokens: Math.max(500, Number.parseInt(observerThresholdIn.value || "3000", 10) || 3000),
        observer_idle_minutes: Math.max(0, Number.parseInt(observerIdleIn.value || "0", 10) || 0),
        reflector_threshold_bytes: cfg.reflector_threshold_bytes || 24000,
        models: {
          ...models,
          default_chat: defaultChatIn.value.trim(),
          fast: fastIn.value.trim(),
          heartbeat: fastIn.value.trim(),
          frontier: frontierIn.value.trim(),
          decision: decisionIn.value.trim(),
          observer: observerIn.value.trim(),
          reflector: observerIn.value.trim(),
        },
        routing: {
          ...routing,
          mode: routingModeSel.value,
          grant_max_turns: Number.parseInt(grantTurnsIn.value || "5", 10) || 5,
          grant_max_cost_usd: Number.parseFloat(grantCostIn.value || "0.25") || 0.25,
          grant_idle_minutes: Number.parseInt(grantIdleIn.value || "25", 10) || 25,
          daily_soft_cap_usd: Math.max(0, Number.parseFloat(dailyCapIn.value || "0") || 0),
        },
        topics: {
          ...topicsCfg,
          auto_archive_minutes: Math.max(0, Number.parseInt(topicArchiveIn.value === "" ? "60" : topicArchiveIn.value, 10) || 0),
        },
        location: {
          ...locCfg,
          precision: locPrecisionSel.value || "coarse",
          reverse_geocode: locReverseChk.checked,
          ttl_minutes: Math.min(10080, Math.max(5, Number.parseInt(locTTLIn.value || "360", 10) || 360)),
          home_label: locHomeLabelIn.value.trim(),
          home_airports: locHomeAirportsIn.value
            .split(/[,\s]+/)
            .map((s) => s.trim().toUpperCase())
            .filter(Boolean),
          default_timezone: locDefaultTZIn.value.trim(),
        },
        events: {
          ...evCfg,
          enabled: evEnabledChk.checked,
          quiet_hours_start: evQuietStartIn.value.trim() || "23:00",
          quiet_hours_end: evQuietEndIn.value.trim() || "07:00",
          timezone: evTZIn.value.trim() || "Local",
          waiting_dwell_minutes: Math.max(1, Number.parseInt(evDwellIn.value || "2", 10) || 2),
          escalation_cooldown_minutes: Math.max(1, Number.parseInt(evCooldownIn.value || "30", 10) || 30),
          proactive: {
            ...evProactiveCfg,
            agent_notify_states: evAgentNotifyChecks.filter((item) => item.chk.checked).map((item) => item.value),
          },
          alerting: {
            ...evAlertCfg,
            smart_ping_gate: evSmartPingChk.checked,
            default_policy: {
              ...evDefaultPolicy,
              discord_ping: evDefaultPingSel.value || "opt_in",
              channel_notify: evDefaultChannelNotifySel.value || "smart",
            },
          },
        },
        mcp_servers: mcpServers,
        notifications: {
          enabled: notifEnabledChk.checked,
          fleet_base_url: baseURL,
          discord_webhook_op_ref: notifWebhookRefIn.value.trim(),
          discord_channel_op_refs: discordChannelOPRefs,
          notify_approvals: notifApprovalsChk.checked,
          min_priority: notifMinPrioSel.value,
        },
        discord: {
          ...discCfg,
          enabled: discEnabledChk.checked,
          bot_token_op_ref: discTokenRefIn.value.trim(),
          authorized_user_id: discUserIDIn.value.trim(),
          guild_id: discGuildIDIn.value.trim(),
          category_name: discCategoryIn.value.trim(),
          ping_channel_name: discPingNameIn.value.trim() || "pings",
          ping_channel_id: discPingIDIn.value.trim(),
          auto_sync_channels: discAutoSyncChk.checked,
          channels: discordChannels,
          allow_approvals: discAllowApprovalsChk.checked,
          auto_approve: discAutoApproveChk.checked,
          mirror_web_turns: discMirrorWebChk.checked,
          silent_web_mirrors: discSilentMirrorsChk.checked,
          async_ping_min_seconds: Math.max(5, Number.parseInt(discAsyncPingSecIn.value || "30", 10) || 30),
          fleet_base_url: baseURL,
        },
        sandbox: {
          ...sbCfg,
          enabled: sbEnabledChk.checked,
          code_mode: sbCodeModeSel.value || "code_only",
          code_approval_timeout_sec: Number.parseInt(sbCodeAprTimeoutIn.value || "120", 10) || 120,
          cpus: Number.parseInt(sbCPUsIn.value || "4", 10) || 4,
          memory_mb: Number.parseInt(sbMemIn.value || "4096", 10) || 4096,
          idle_minutes: Number.parseInt(sbIdleIn.value || "20", 10) || 20,
          retention_days: (() => {
            const parsed = Number.parseInt(sbRetentionIn.value, 10);
            return Number.isNaN(parsed) ? 7 : Math.min(365, Math.max(0, parsed));
          })(),
          max_file_mb: Number.parseInt(sbMaxFileIn.value || "50", 10) || 50,
          max_active: Number.parseInt(sbMaxActiveIn.value || "3", 10) || 3,
          profiles: Object.entries(sbProfileChks)
            .filter(([, chk]) => chk.checked)
            .map(([name]) => name),
        },
        local_llm: {
          ...localCfg,
          enabled: localEnabledChk.checked,
          base_url: localURLIn.value.trim(),
          model: localModelIn.value.trim(),
          keep_alive: localKeepAliveIn.value.trim(),
          num_ctx: Number.parseInt(localNumCtxIn.value || "16384", 10) || 16384,
        },
        embeddings: {
          ...embedCfg,
          enabled: embedEnabledChk.checked,
          provider: embedProvSel.value,
          base_url: embedURLIn.value.trim(),
          model: embedModelIn.value.trim(),
          keep_alive: embedKeepAliveIn.value.trim(),
        },
        transcribe: {
          ...transCfg,
          enabled: transEnabledChk.checked,
          auto_transcribe: transAutoChk.checked,
          model_path: transModelIn.value.trim(),
          language: transLangIn.value.trim(),
        },
        host_access: {
          ...haCfg,
          enabled: haEnabledChk.checked,
          allow_exec: haAllowExecChk.checked,
          auto_allow_read_exec: haAutoReadChk.checked,
          exec_timeout_sec: Math.min(120, Math.max(1, Number.parseInt(haTimeoutIn.value || "30", 10) || 30)),
          paths: hostPaths,
        },
        test: Boolean(apiKeyIn.value.trim()),
      };
      if (apiKeyIn.value.trim()) {
        payload.api_key = apiKeyIn.value.trim();
      }
      if (credentialsPayload !== null) {
        payload.credentials = credentialsPayload;
      }

      saveBtn.disabled = true;
      try {
        await api("POST", "/v1/assistant/config", payload);
        toast("Assistant configuration saved", "ok");
        closeModal();
        if (onSaved) {
          await onSaved();
        }
      } catch (err) {
        toast(err.message, "error");
      } finally {
        saveBtn.disabled = false;
      }
    },
  });

  const shell = el(
    "div",
    { className: "settings-shell" },
    el(
      "div",
      { className: "settings-body" },
      navList,
      el(
        "div",
        { className: "settings-content" },
        generalPanel,
        modelsPanel,
        integrationsPanel,
        sandboxPanel,
        alertsPanel,
        timersPanel,
      ),
    ),
    el(
      "div",
      { className: "settings-footer" },
      el("button", { type: "button", className: "btn", text: "Cancel", onclick: closeModal }),
      saveBtn,
    ),
  );

  selectTab(initialTab);
  openModal("Assistant Settings", shell, {
    wide: true,
    onClose: unsubOAuth,
  });
}
