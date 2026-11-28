import { bucketAgentJobs, renderAgentJobsPanel } from "./agents.js";
import {
  api,
  badge,
  buildRepoSuggestions,
  cell,
  clear,
  confirmDialog,
  createDevicePoolPicker,
  el,
  fetchPathsCatalog,
  field,
  makeCopyBtn,
  populateDatalist,
  section,
  state,
  toast,
} from "./lib.js";

export { bucketAgentJobs as bucketSlackerJobs };

const slackerState = {
  tab: "jobs", // jobs | routing | accounts
};

function renderStatusStrip(statusRes) {
  const cfg = statusRes.config || {};
  const counts = statusRes.counts || {};
  const runtimes = statusRes.runtimes || [];
  const listener = runtimes.find((r) => r.role === "listener");
  const acctListeners = runtimes.filter((r) => r.role.startsWith("listener:"));

  const acctChips = acctListeners.length > 0
    ? acctListeners.map((r) => badge(`${r.role.slice(9)}: ${r.connected ? "online" : "offline"}`, r.connected ? "ok" : "warn"))
    : [badge(`${Object.keys(cfg.accounts || {}).length} accounts`, "neutral")];

  const card = el(
    "div",
    { className: "card" },
    el(
      "div",
      { className: "actions-row flex-between" },
      el(
        "div",
        { className: "actions-row" },
        el("strong", { className: "small", text: "Socket Mode:" }),
        badge(
          cfg.enabled ? (listener && listener.connected ? "connected" : "enabled (offline)") : "disabled",
          cfg.enabled && listener && listener.connected ? "ok" : cfg.enabled ? "warn" : "neutral",
        ),
        ...acctChips,
      ),
      el(
        "div",
        { className: "small muted" },
        `${counts.queued || 0} queued · ${counts.claimed || 0} claimed · ${counts.launched || 0} launched · ${counts.failed || 0} failed (slack)`,
      ),
    ),
  );
  if (listener && listener.last_error) {
    card.appendChild(el("div", { className: "alert-banner alert-warn mt-2", text: `Listener: ${listener.last_error}` }));
  }
  return card;
}

function renderAccountsCard(cfg, runtimes, ctx) {
  const accounts = Object.values(cfg.accounts || {}).sort((a, b) => a.id.localeCompare(b.id));
  const card = el(
    "article",
    { className: "card" },
    el("div", { className: "card-header" }, el("h3", { className: "card-title", text: "Configured Workspaces" }), badge(`${accounts.length} account(s)`, "info")),
  );

  const idIn = el("input", { type: "text", value: accounts.length === 0 ? "default" : "", placeholder: "account id (e.g. default, work, personal)" });
  const enabledChk = el("input", { type: "checkbox", checked: true });
  const unmappedChk = el("input", { type: "checkbox" });
  const authUserIn = el("input", { type: "text", placeholder: "U0123456789 (or verify)" });
  const appTokIn = el("input", { type: "password", autocomplete: "off", placeholder: "xapp-..." });
  const userTokIn = el("input", { type: "password", autocomplete: "off", placeholder: "xoxp-..." });
  const botTokIn = el("input", { type: "password", autocomplete: "off", placeholder: "optional xoxb-... for agent sends" });
  const verifyChk = el("input", { type: "checkbox" });

  const formSummary = el("summary", { text: accounts.length === 0 ? "Add Slack Account" : "+ Add Slack Account" });
  const formDetails = el(
    "details",
    { className: "details-box m-0", open: accounts.length === 0 },
    formSummary,
  );

  if (accounts.length > 0) {
    const tbody = el("tbody");
    for (const a of accounts) {
      const rt = runtimes.find((r) => r.role === `listener:${a.id}`);
      const stBadge = !a.enabled ? badge("disabled", "neutral") : rt && rt.connected ? badge("connected", "ok") : badge("enabled", "warn");
      tbody.appendChild(
        el(
          "tr",
          null,
          cell("Account", { className: "mono cell-primary", text: a.id }),
          cell("Workspace / User", { className: "small", text: `${a.team_name || a.team_id || "-"} · ${a.authorized_user || a.authorized_user_id || "-"}` }),
          cell("Tokens", { className: "mono small", text: `app:${a.app_token_hint || "-"} · user:${a.user_token_hint || "-"}${a.bot_token_hint ? ` · bot:${a.bot_token_hint}` : ""}` }),
          cell("Status", null, stBadge, a.allow_unmapped_send ? " unmapped-send" : ""),
          cell(
            "Actions",
            { className: "cell-actions" },
            el(
              "div",
              { className: "actions-row" },
              el("button", {
                type: "button",
                className: "btn btn-sm",
                text: "Edit",
                onclick: () => {
                  idIn.value = a.id;
                  enabledChk.checked = Boolean(a.enabled);
                  unmappedChk.checked = Boolean(a.allow_unmapped_send);
                  authUserIn.value = a.authorized_user_id || "";
                  appTokIn.value = "";
                  appTokIn.placeholder = a.has_app_token ? `Keep (${a.app_token_hint})` : "xapp-...";
                  userTokIn.value = "";
                  userTokIn.placeholder = a.has_user_token ? `Keep (${a.user_token_hint})` : "xoxp-...";
                  botTokIn.value = "";
                  botTokIn.placeholder = a.has_bot_token ? `Keep (${a.bot_token_hint})` : "optional xoxb-...";
                  formSummary.textContent = `Edit Account: ${a.id}`;
                  formDetails.open = true;
                  idIn.focus();
                },
              }),
              el("button", {
                type: "button",
                className: "btn btn-sm btn-danger",
                text: "Delete",
                onclick: async () => {
                  if (!(await confirmDialog("Delete Slack account", `Remove account '${a.id}' and its channel mappings?`, "Delete", true))) {
                    return;
                  }
                  try {
                    await api("POST", "/v1/slacker/config", { delete_account: a.id });
                    toast(`Removed account ${a.id}`, "ok");
                    ctx.refresh();
                  } catch (err) {
                    toast(err.message, "error");
                  }
                },
              }),
            ),
          ),
        ),
      );
    }
    card.appendChild(
      el(
        "div",
        { className: "table-wrap mb-3" },
        el(
          "table",
          { className: "responsive-table" },
          el("thead", null, el("tr", null, el("th", { text: "Account" }), el("th", { text: "Workspace / User" }), el("th", { text: "Tokens" }), el("th", { text: "Status" }), el("th", { text: "Actions" }))),
          tbody,
        ),
      ),
    );
  }

  const saveAcctBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Save Account" });
  formDetails.appendChild(
    el(
      "form",
      {
        className: "form-grid mt-2",
        onsubmit: async (ev) => {
          ev.preventDefault();
          const acctID = idIn.value.trim() || "default";
          saveAcctBtn.disabled = true;
          try {
            const body = {
              account: acctID,
              enabled: enabledChk.checked,
              allow_unmapped_send: unmappedChk.checked,
              authorized_user_id: authUserIn.value.trim(),
              verify: verifyChk.checked,
            };
            if (appTokIn.value.trim()) {
              body.app_token = appTokIn.value.trim();
            }
            if (userTokIn.value.trim()) {
              body.user_token = userTokIn.value.trim();
            }
            if (botTokIn.value.trim()) {
              body.bot_token = botTokIn.value.trim();
            }
            await api("POST", "/v1/slacker/config", body);
            toast(`Saved Slack account ${acctID}`, "ok");
            ctx.refresh();
          } catch (err) {
            toast(err.message, "error");
          } finally {
            saveAcctBtn.disabled = false;
          }
        },
      },
      el(
        "div",
        { className: "form-row-2" },
        field("Account ID", idIn),
        field("Authorized Slack User ID", authUserIn),
      ),
      el(
        "div",
        { className: "form-row-2" },
        field("App-Level Token (xapp-...)", appTokIn),
        field("User OAuth Token (xoxp-...)", userTokIn),
      ),
      el(
        "div",
        { className: "form-row-2" },
        field("Optional Bot Token (xoxb-...)", botTokIn),
        el(
          "div",
          { className: "field" },
          el("span", { className: "field-label", text: "Options" }),
          el("div", { className: "actions-row" }, el("label", { className: "checkbox-row" }, enabledChk, "Enabled"), el("label", { className: "checkbox-row" }, unmappedChk, "Allow unmapped send"), el("label", { className: "checkbox-row" }, verifyChk, "Verify")),
        ),
      ),
      el("div", { className: "actions-row flex-end" }, saveAcctBtn),
    ),
  );
  card.appendChild(formDetails);
  return card;
}

function renderMappingsCard(cfg, agentCfg, devices, pathsCatalog, ctx) {
  const accountIDs = Object.keys(cfg.accounts || {}).sort();
  if (accountIDs.length === 0) {
    accountIDs.push("default");
  }
  const routing = agentCfg || {};
  const defaultDevices = Array.isArray(routing.default_devices) ? routing.default_devices : [];
  const globalStrategyLabel = (routing.default_strategy || "least_agents") === "round_robin" ? "round-robin" : "least agents";
  const globalPolicyLabel = routing.default_policy || "auto";
  const workspaceMap = routing.devices || {};

  const channels = Object.values(cfg.channels || {}).map((c) => {
    const chDevs = Array.isArray(c.devices) && c.devices.length > 0 ? [...c.devices] : c.device ? [c.device] : [];
    return { account: c.account || "default", ...c, devices: chDevs, strategy: c.strategy || "", policy: c.policy || "" };
  });
  const emojis = Object.entries(cfg.emojis || {}).map(([emoji, harness]) => ({ emoji, harness }));
  if (emojis.length === 0) {
    emojis.push({ emoji: "claude", harness: "claude" }, { emoji: "agy", harness: "agy" }, { emoji: "codex", harness: "codex" });
  }

  const chanList = el("div", { className: "form-grid" });
  const renderChannels = () => {
    clear(chanList);
    if (channels.length === 0) {
      chanList.appendChild(el("div", { className: "muted small", text: "No channel mappings configured yet." }));
      return;
    }
    for (let i = 0; i < channels.length; i++) {
      const ch = channels[i];
      const acctSel = el(
        "select",
        { onchange: (e) => { ch.account = e.target.value; } },
        ...Array.from(new Set([...accountIDs, ch.account].filter(Boolean))).map((a) => el("option", { value: a, text: a, selected: a === ch.account })),
      );
      const idIn = el("input", { type: "text", value: ch.channel_id || "", placeholder: "C0123456789", oninput: (e) => { ch.channel_id = e.target.value; } });
      const chipPool = Array.from(new Set([...devices, ...(ch.devices || [])].filter(Boolean)));
      const repoListID = `slacker-ch-repo-${i}`;
      const repoDatalist = el("datalist", { id: repoListID });
      const repoIn = el("input", {
        type: "text",
        list: repoListID,
        value: ch.repo_path || "",
        placeholder: "subpath (e.g. fleet), blank=workspace, or ~/path",
        oninput: (e) => { ch.repo_path = e.target.value; },
      });
      const repoPickSel = el("select", {
        onchange: (e) => {
          if (e.target.value) {
            repoIn.value = e.target.value;
            ch.repo_path = e.target.value;
            e.target.value = "";
          }
        },
      });
      const syncRowRepoChoices = () => {
        const effDevs = (ch.devices || []).length > 0 ? ch.devices : defaultDevices;
        const suggestions = buildRepoSuggestions(pathsCatalog, effDevs, workspaceMap);
        populateDatalist(repoDatalist, suggestions);
        clear(repoPickSel);
        repoPickSel.appendChild(el("option", { value: "", text: suggestions.length > 0 ? "Pick tracked dir/repo…" : "No tracked dirs" }));
        for (const s of suggestions) {
          repoPickSel.appendChild(el("option", { value: s.value, text: s.label, title: s.detail }));
        }
        repoPickSel.disabled = suggestions.length === 0;
      };
      syncRowRepoChoices();

      const { element: devChipsBox } = createDevicePoolPicker({
        pool: chipPool,
        selected: ch.devices || [],
        defaultDevices,
        onChange: (next) => {
          ch.devices = next;
          syncRowRepoChoices();
        },
      });
      const stratSel = el(
        "select",
        { onchange: (e) => { ch.strategy = e.target.value; } },
        el("option", { value: "", text: `Default (${globalStrategyLabel})`, selected: !ch.strategy }),
        el("option", { value: "least_agents", text: "Least agents", selected: ch.strategy === "least_agents" }),
        el("option", { value: "round_robin", text: "Round-robin", selected: ch.strategy === "round_robin" }),
      );
      const polSel = el(
        "select",
        { onchange: (e) => { ch.policy = e.target.value; } },
        el("option", { value: "", text: `Default (${globalPolicyLabel})`, selected: !ch.policy }),
        el("option", { value: "auto", text: "Auto", selected: ch.policy === "auto" }),
        el("option", { value: "bypass", text: "Bypass", selected: ch.policy === "bypass" }),
        el("option", { value: "safe", text: "Safe", selected: ch.policy === "safe" }),
      );
      const tmuxChk = el("input", { type: "checkbox", checked: Boolean(ch.use_tmux), onchange: (e) => { ch.use_tmux = e.target.checked; } });
      const rmBtn = el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Remove",
        onclick: () => {
          channels.splice(i, 1);
          renderChannels();
        },
      });
      chanList.appendChild(
        el(
          "div",
          { className: "mapping-card form-grid" },
          el(
            "div",
            { className: "actions-row flex-between" },
            el("strong", { className: "small mono", text: ch.channel_id ? `#${ch.channel_name || ch.channel_id}` : `Channel #${i + 1}` }),
            el("div", { className: "actions-row" }, el("label", { className: "checkbox-row" }, tmuxChk, "Use tmux"), rmBtn),
          ),
          el("div", { className: "form-row-2" }, field("Account", acctSel), field("Channel ID", idIn)),
          el("div", { className: "field" }, el("span", { className: "field-label", text: "Target Machine(s)" }), devChipsBox),
          el("div", { className: "form-row-2" }, field("Routing Strategy", stratSel), field("Permission Policy", polSel)),
          el("div", { className: "form-row-2" }, field("Repo / Directory", repoIn, repoDatalist), field("Tracked Preset", repoPickSel)),
        ),
      );
    }
  };
  renderChannels();

  const emojiList = el("div", { className: "form-grid" });
  const renderEmojis = () => {
    clear(emojiList);
    for (let i = 0; i < emojis.length; i++) {
      const row = emojis[i];
      const emIn = el("input", { type: "text", className: "grow", "aria-label": "Emoji name", value: row.emoji, placeholder: "emoji_name", oninput: (e) => { row.emoji = e.target.value; } });
      const hSel = el(
        "select",
        { "aria-label": "Harness", onchange: (e) => { row.harness = e.target.value; } },
        ...["claude", "agy", "codex"].map((h) => el("option", { value: h, text: h, selected: row.harness === h })),
      );
      const rmBtn = el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Remove",
        onclick: () => {
          emojis.splice(i, 1);
          renderEmojis();
        },
      });
      emojiList.appendChild(el("div", { className: "toolbar m-0" }, emIn, hSel, rmBtn));
    }
  };
  renderEmojis();

  const saveMapBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Save Mappings" });
  return el(
    "form",
    {
      className: "card form-grid",
      onsubmit: async (ev) => {
        ev.preventDefault();
        saveMapBtn.disabled = true;
        try {
          const chMap = {};
          for (const ch of channels) {
            const cid = (ch.channel_id || "").trim();
            const acct = (ch.account || "default").trim();
            const devs = Array.isArray(ch.devices) ? ch.devices.map((d) => d.trim()).filter(Boolean) : [];
            if (cid) {
              const key = acct === "default" ? cid : `${acct}:${cid}`;
              chMap[key] = {
                account: acct,
                channel_id: cid,
                channel_name: (ch.channel_name || "").trim(),
                device: devs.length === 1 ? devs[0] : "",
                devices: devs,
                strategy: (ch.strategy || "").trim(),
                policy: (ch.policy || "").trim(),
                repo_path: (ch.repo_path || "").trim(),
                use_tmux: Boolean(ch.use_tmux),
              };
            }
          }
          const emMap = {};
          for (const e of emojis) {
            const name = (e.emoji || "").trim();
            if (name) {
              emMap[name] = e.harness;
            }
          }
          await api("POST", "/v1/slacker/config", { channels: chMap, emojis: emMap });
          toast("Mappings saved", "ok");
          ctx.refresh();
        } catch (err) {
          toast(err.message, "error");
        } finally {
          saveMapBtn.disabled = false;
        }
      },
    },
    el(
      "div",
      { className: "card-header" },
      el("h3", { className: "card-title", text: "Channel → Account / Machines / Repo" }),
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "+ Add Channel",
        onclick: () => {
          channels.push({
            account: accountIDs[0] || "default",
            channel_id: "",
            devices: defaultDevices.length > 0 ? [] : devices.length > 0 ? [devices[0]] : [],
            strategy: "",
            policy: "",
            repo_path: "",
          });
          renderChannels();
        },
      }),
    ),
    chanList,
    el("div", { className: "card-header mt-2" }, el("h3", { className: "card-title", text: "Emoji → Harness" }), el("button", { type: "button", className: "btn btn-sm", text: "+ Add Emoji", onclick: () => { emojis.push({ emoji: "", harness: "claude" }); renderEmojis(); } })),
    emojiList,
    el("div", { className: "actions-row flex-end" }, saveMapBtn),
  );
}

export async function renderSlacker(root, ctx, subRoute = "") {
  const signal = ctx && ctx.signal;
  if (!state.isAdmin) {
    root.appendChild(el("div", { className: "empty-state", text: "Admin privileges required to configure Slacker." }));
    return;
  }

  if (["jobs", "routing", "accounts"].includes(subRoute)) {
    slackerState.tab = subRoute;
  }

  let statusRes;
  let cfgRes;
  let agentCfgRes;
  let jobsRes;
  let devicesRes;
  let pathsCatalog;
  try {
    [statusRes, cfgRes, agentCfgRes, jobsRes, devicesRes, pathsCatalog] = await Promise.all([
      api("GET", "/v1/slacker/status", undefined, { signal }),
      api("GET", "/v1/slacker/config", undefined, { signal }),
      api("GET", "/v1/agents/config", undefined, { signal }),
      api("GET", "/v1/agents/jobs?source=slack&limit=25", undefined, { signal }),
      api("GET", "/v1/devices", undefined, { signal }),
      fetchPathsCatalog("", { signal }),
    ]);
  } catch (err) {
    if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
      return;
    }
    clear(root);
    root.appendChild(el("div", { className: "alert-banner alert-danger", text: err.message }));
    return;
  }
  if (signal && signal.aborted) {
    return;
  }

  const cfg = cfgRes.config || {};
  const agentCfg = agentCfgRes.config || {};
  const runtimes = statusRes.runtimes || [];
  const devices = (devicesRes.devices || []).filter((d) => !d.revoked_at && d.kind !== "mobile").map((d) => d.name);
  const jobs = jobsRes.jobs || [];

  clear(root);
  root.appendChild(
    el(
      "header",
      { className: "page-header" },
      el(
        "div",
        null,
        el("h1", { className: "page-title", text: "Slack Integration" }),
        el("p", { className: "page-subtitle", text: "Multi-account Slack Socket Mode reaction listener, channel/emoji mappings, and agent read/send access" }),
      ),
    ),
  );

  const tabs = [
    ["jobs", `Listener & Slack Jobs (${jobs.length})`, "#slacker"],
    ["routing", "Channel & Emoji Mappings", "#slacker/routing"],
    ["accounts", "Accounts & Manifest", "#slacker/accounts"],
  ].map(([id, label, hash]) =>
    el("button", {
      type: "button",
      role: "tab",
      "aria-selected": slackerState.tab === id ? "true" : "false",
      className: `sub-tab${slackerState.tab === id ? " active" : ""}`,
      text: label,
      onclick: () => {
        slackerState.tab = id;
        ctx.navigate(hash);
      },
    }),
  );
  root.appendChild(el("div", { className: "sub-tabs", role: "tablist", "aria-label": "Slacker views" }, tabs));

  if (slackerState.tab === "routing") {
    root.appendChild(
      el(
        "div",
        { className: "alert-banner alert-info mb-3" },
        el("span", { text: "Machine workspaces, default pool, and worker status live under Agents → Routing & Workspaces." }),
        el("a", { href: "#agents/routing", className: "btn btn-sm", text: "Agents → Routing" }),
        el("a", { href: "#agents/paths", className: "btn btn-sm", text: "Agents → Directories" }),
      ),
    );
    root.appendChild(section("Channel & Emoji Mappings", { className: "ui-section" }, renderMappingsCard(cfg, agentCfg, devices, pathsCatalog, ctx)));
  } else if (slackerState.tab === "accounts") {
    root.appendChild(section("Slack Accounts", { className: "ui-section" }, renderAccountsCard(cfg, runtimes, ctx)));
    root.appendChild(
      section(
        "Slack App Manifest",
        { className: "ui-section" },
        el(
          "details",
          { className: "card details-box m-0" },
          el("summary", { text: "Slack App Manifest (YAML)" }),
          el("div", { className: "actions-row flex-end mt-2 mb-2" }, makeCopyBtn(cfgRes.manifest_yaml || "", "Copy Manifest")),
          el("pre", { className: "code-block", text: cfgRes.manifest_yaml || "" }),
        ),
      ),
    );
  } else {
    root.appendChild(section("Socket Mode Listener", { className: "ui-section" }, renderStatusStrip(statusRes)));
    root.appendChild(
      renderAgentJobsPanel(jobs, null, ctx, {
        title: "Recent Slack Dispatch Jobs",
        emptyText: "No Slack dispatch jobs recorded yet.",
        pruneSource: "slack",
        viewKey: "fleet_slacker_jobs_view",
      }),
    );
  }
}
