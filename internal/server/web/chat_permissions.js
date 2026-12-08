import { api, badge, clear, closeModal, el, field, openModal, toast } from "./lib.js";

function suggestionTrust(s) {
  return String((s && (s.suggested_trust || s.recommended_trust || s.trust)) || "untrusted").toLowerCase();
}

function suggestionKey(s) {
  return `${String((s && s.source) || "").toLowerCase()}\0${String((s && s.type) || "*").toLowerCase()}\0${String((s && s.actor) || "").toLowerCase()}`;
}

function toTrustRulePayload(s, fallbackNote = "jev suggestion") {
  return {
    source: (s && s.source) || "",
    type: (s && s.type) || "",
    actor: (s && s.actor) || "",
    trust: suggestionTrust(s),
    note: (s && s.reason) || fallbackNote,
  };
}

function renderEmptyRow(text) {
  return el("div", { className: "perm-empty small muted", text });
}

/**
 * Render the interactive Permissions & Event Trust UI inside container, using handlers for API mutations.
 */
export function renderPermissionsContent(container, data, handlers = {}, uiState = {}) {
  clear(container);

  const untrustedAllow = Boolean(data && data.untrusted_allow_network);
  const policy = (data && data.owner_policy) || {};
  const rules = Array.isArray(policy.event_trust) ? policy.event_trust : [];
  const observed = Array.isArray(data && data.observed_events) ? data.observed_events : [];
  const pathStatuses = Array.isArray(data && data.path_statuses) ? data.path_statuses : [];
  const activeGrants = Array.isArray(data && data.active_grants) ? data.active_grants : [];
  const assistantUser = (data && data.assistant_user) || "fleet-assistant";

  if (!uiState.activeTab || !["events", "acls", "boundary"].includes(uiState.activeTab)) {
    uiState.activeTab = "events";
  }
  if (!uiState.filterMode || !["all", "untrusted", "trusted"].includes(uiState.filterMode)) {
    uiState.filterMode = "all";
  }
  if (typeof uiState.searchQuery !== "string") {
    uiState.searchQuery = "";
  }

  let trustedCount = 0;
  let untrustedCount = 0;
  for (const ev of observed) {
    if (ev && (ev.trusted === true || ev.trust === "trusted")) {
      trustedCount += 1;
    } else {
      untrustedCount += 1;
    }
  }

  // --- Shared batch/single suggestion applier ---
  const suggestSlot = el("div");
  let suggestBtn = null;

  const removeAppliedSuggestions = (appliedList) => {
    if (!Array.isArray(uiState.suggestions)) {
      return;
    }
    const done = new Set(appliedList.map(suggestionKey));
    const rem = uiState.suggestions.filter((s) => !done.has(suggestionKey(s)));
    uiState.suggestions = rem.length > 0 ? rem : null;
  };

  const applySuggestionList = async (items) => {
    if (!items || items.length === 0) {
      return;
    }
    const payloads = items.map((s) => toTrustRulePayload(s, "jev suggestion"));
    removeAppliedSuggestions(items);
    if (handlers.onApplyEventTrustBatch) {
      await handlers.onApplyEventTrustBatch(payloads);
    } else if (handlers.onUpsertEventTrust) {
      for (const p of payloads) {
        await handlers.onUpsertEventTrust(p);
      }
    }
    renderSuggestions();
  };

  const renderSuggestions = () => {
    clear(suggestSlot);
    const items = uiState.suggestions;
    if (!Array.isArray(items)) {
      return;
    }
    if (items.length === 0) {
      suggestSlot.appendChild(
        el(
          "div",
          { className: "perm-suggest-panel" },
          el(
            "div",
            { className: "perm-suggest-head" },
            el("div", { className: "perm-row-actions" }, el("strong", { text: "Jev Scan Complete" }), badge("0 new", "neutral")),
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: "Dismiss",
              onclick: () => {
                uiState.suggestions = null;
                renderSuggestions();
              },
            }),
          ),
          renderEmptyRow("No new event-trust rule suggestions for your unconfigured categories."),
        ),
      );
      return;
    }

    const trustedItems = items.filter((s) => suggestionTrust(s) === "trusted");
    const applyAllBtn = el("button", {
      type: "button",
      className: "btn btn-sm btn-primary",
      text: `Apply All (${items.length})`,
      onclick: async () => {
        applyAllBtn.disabled = true;
        applyAllBtn.textContent = "Applying…";
        try {
          await applySuggestionList(items);
        } finally {
          applyAllBtn.disabled = false;
          applyAllBtn.textContent = `Apply All (${items.length})`;
        }
      },
    });

    const headActions = [];
    if (trustedItems.length > 0 && trustedItems.length < items.length) {
      const applyTrustedBtn = el("button", {
        type: "button",
        className: "btn btn-sm",
        text: `Apply Trusted (${trustedItems.length})`,
        onclick: async () => {
          applyTrustedBtn.disabled = true;
          try {
            await applySuggestionList(trustedItems);
          } finally {
            applyTrustedBtn.disabled = false;
          }
        },
      });
      headActions.push(applyTrustedBtn);
    }
    headActions.push(
      applyAllBtn,
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Dismiss",
        onclick: () => {
          uiState.suggestions = null;
          renderSuggestions();
        },
      }),
    );

    const rows = items.map((s) => {
      const trustVal = suggestionTrust(s);
      const conf = typeof s.confidence === "number" && s.confidence > 0 ? `${Math.round(s.confidence * 100)}% confidence` : "";
      const meta = [s.reason || "", conf].filter(Boolean).join(" · ");
      return el(
        "div",
        { className: "perm-row" },
        el(
          "div",
          { className: "perm-row-main" },
          el(
            "div",
            { className: "perm-row-title" },
            el("span", { className: "mono", text: `${s.source || "*"} / ${s.type || "*"}` }),
            s.actor ? badge(`actor: ${s.actor}`, "neutral") : null,
          ),
          meta ? el("div", { className: "perm-row-meta small muted", text: meta }) : null,
        ),
        el(
          "div",
          { className: "perm-row-actions" },
          badge(trustVal, trustVal === "trusted" ? "ok" : "warn"),
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Apply",
            onclick: () => applySuggestionList([s]),
          }),
        ),
      );
    });

    suggestSlot.appendChild(
      el(
        "section",
        { className: "perm-suggest-panel" },
        el(
          "div",
          { className: "perm-suggest-head" },
          el("div", { className: "perm-row-actions" }, el("strong", { text: "Jev Rule Suggestions" }), badge(`${items.length} ready`, "info")),
          el("div", { className: "perm-row-actions" }, ...headActions),
        ),
        el("div", { className: "perm-list" }, ...rows),
      ),
    );
  };

  // --- Tab 1: Event Trust ---
  suggestBtn = el("button", {
    type: "button",
    className: "btn btn-sm btn-primary",
    text: "Scan & Suggest (jev)",
    onclick: async () => {
      suggestBtn.disabled = true;
      suggestBtn.textContent = "Scanning…";
      try {
        const res = await handlers.onSuggestEventTrust();
        uiState.suggestions = Array.isArray(res && res.suggestions) ? res.suggestions : [];
        renderSuggestions();
      } catch (err) {
        if (handlers.onError) {
          handlers.onError(err);
        }
      } finally {
        suggestBtn.disabled = false;
        suggestBtn.textContent = "Scan & Suggest (jev)";
      }
    },
  });
  renderSuggestions();

  const observedListEl = el("div", { className: "perm-list" });
  const filterBtns = [];
  const syncFilterButtons = () => {
    for (const fb of filterBtns) {
      fb.el.classList.toggle("active", fb.mode === uiState.filterMode);
    }
  };
  const renderObservedList = () => {
    clear(observedListEl);
    const q = uiState.searchQuery.trim().toLowerCase();
    const filtered = observed.filter((ev) => {
      const isTrusted = ev && (ev.trusted === true || ev.trust === "trusted");
      if (uiState.filterMode === "trusted" && !isTrusted) {
        return false;
      }
      if (uiState.filterMode === "untrusted" && isTrusted) {
        return false;
      }
      if (q) {
        const hay = [ev.source, ev.type, ev.sample_actor, ev.sample_title, ev.rule_source].filter(Boolean).join(" ").toLowerCase();
        if (!hay.includes(q)) {
          return false;
        }
      }
      return true;
    });
    if (filtered.length === 0) {
      observedListEl.appendChild(renderEmptyRow(observed.length === 0 ? "No events recorded in events.db yet." : "No observed event categories match this filter."));
      return;
    }
    for (const ev of filtered) {
      const isTrusted = ev.trusted === true || ev.trust === "trusted";
      const subParts = [ev.sample_title ? `“${ev.sample_title}”` : "", ev.rule_source ? `matched: ${ev.rule_source}` : ""].filter(Boolean);
      observedListEl.appendChild(
        el(
          "div",
          { className: "perm-row" },
          el(
            "div",
            { className: "perm-row-main" },
            el(
              "div",
              { className: "perm-row-title" },
              el("span", { className: "mono", text: `${ev.source || "?"} · ${ev.type || "?"}` }),
              ev.sample_actor ? badge(`actor: ${ev.sample_actor}`, "neutral") : null,
            ),
            subParts.length > 0 ? el("div", { className: "perm-row-meta small muted", text: subParts.join(" · ") }) : null,
          ),
          el(
            "div",
            { className: "perm-row-actions" },
            el("span", { className: "perm-count-pill", text: `${ev.count || 0}×` }),
            badge(isTrusted ? "trusted" : "untrusted", isTrusted ? "ok" : "warn"),
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: isTrusted ? "Mark Untrusted" : "Mark Trusted",
              onclick: () =>
                handlers.onUpsertEventTrust({
                  source: ev.source || "",
                  type: ev.type || "",
                  actor: ev.sample_actor || "",
                  trust: isTrusted ? "untrusted" : "trusted",
                  note: "web permissions toggle",
                }),
            }),
          ),
        ),
      );
    }
  };

  for (const spec of [
    { mode: "all", label: `All (${observed.length})` },
    { mode: "untrusted", label: `Untrusted (${untrustedCount})` },
    { mode: "trusted", label: `Trusted (${trustedCount})` },
  ]) {
    const btn = el("button", {
      type: "button",
      className: `perm-filter-btn${uiState.filterMode === spec.mode ? " active" : ""}`,
      text: spec.label,
      onclick: () => {
        uiState.filterMode = spec.mode;
        syncFilterButtons();
        renderObservedList();
      },
    });
    filterBtns.push({ mode: spec.mode, el: btn });
  }
  const searchIn = el("input", {
    type: "search",
    className: "perm-search",
    value: uiState.searchQuery,
    placeholder: "Filter source, type, or actor…",
    oninput: () => {
      uiState.searchQuery = searchIn.value;
      renderObservedList();
    },
  });
  renderObservedList();

  const srcIn = el("input", { type: "text", placeholder: "source (e.g. slacker)" });
  const typeIn = el("input", { type: "text", placeholder: "type (e.g. slack.message or *)" });
  const actorIn = el("input", { type: "text", placeholder: "actor (optional)" });
  const trustSel = el(
    "select",
    null,
    el("option", { value: "trusted", text: "trusted" }),
    el("option", { value: "untrusted", text: "untrusted" }),
  );
  const noteIn = el("input", { type: "text", placeholder: "note (optional)" });

  const ruleListEl =
    rules.length > 0
      ? el(
          "div",
          { className: "perm-list" },
          ...rules.map((r) =>
            el(
              "div",
              { className: "perm-row" },
              el(
                "div",
                { className: "perm-row-main" },
                el(
                  "div",
                  { className: "perm-row-title" },
                  el("span", { className: "mono", text: `${r.source || "*"} / ${r.type || "*"}` }),
                  r.actor ? badge(`actor: ${r.actor}`, "neutral") : null,
                ),
                r.note ? el("div", { className: "perm-row-meta small muted", text: r.note }) : null,
              ),
              el(
                "div",
                { className: "perm-row-actions" },
                badge(r.trust || "untrusted", r.trust === "trusted" ? "ok" : "warn"),
                el("button", {
                  type: "button",
                  className: "btn btn-sm btn-danger",
                  text: "Delete",
                  onclick: () => handlers.onDeleteEventTrust(r),
                }),
              ),
            ),
          ),
        )
      : el("div", { className: "perm-list" }, renderEmptyRow("No custom event trust rules configured."));

  const customRuleDetails = el(
    "details",
    { className: "perm-disclosure" },
    el("summary", { text: "+ Add Custom Event Trust Rule" }),
    el(
      "div",
      { className: "stack-sm mt-2" },
      el("div", { className: "grid-2" }, field("Source", srcIn), field("Event Type", typeIn), field("Actor (optional)", actorIn), field("Trust", trustSel)),
      field("Note", noteIn),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm btn-primary",
          text: "Add / Update Rule",
          onclick: () =>
            handlers.onUpsertEventTrust({
              source: srcIn.value.trim(),
              type: typeIn.value.trim() || "*",
              actor: actorIn.value.trim(),
              trust: trustSel.value,
              note: noteIn.value.trim(),
            }),
        }),
      ),
    ),
  );

  const eventsPanel = el(
    "div",
    { className: "stack" },
    el(
      "section",
      { className: "settings-card perm-hero" },
      el(
        "div",
        { className: "perm-row-main" },
        el(
          "div",
          { className: "perm-row-title" },
          el("h4", { className: "card-title m-0", text: "Event Trust Scanner" }),
          badge(assistantUser, "info"),
        ),
        el("div", {
          className: "perm-stats small muted",
          text: `${trustedCount} trusted · ${untrustedCount} untrusted · ${rules.length} rule(s)`,
        }),
      ),
      el("div", { className: "perm-row-actions" }, suggestBtn),
    ),
    suggestSlot,
    el(
      "section",
      { className: "settings-card stack-sm" },
      el("div", { className: "perm-section-head" }, el("h4", { className: "card-title m-0", text: "Observed Event Categories" }), badge(`${observed.length}`, "neutral")),
      el("div", { className: "perm-toolbar" }, el("div", { className: "perm-filter-group" }, ...filterBtns.map((f) => f.el)), searchIn),
      observedListEl,
    ),
    el(
      "section",
      { className: "settings-card stack-sm" },
      el("div", { className: "perm-section-head" }, el("h4", { className: "card-title m-0", text: "Configured Trust Rules" }), badge(`${rules.length}`, "neutral")),
      ruleListEl,
      customRuleDetails,
    ),
  );

  // --- Tab 2: Host ACLs ---
  const aclPathIn = el("input", { type: "text", placeholder: "~/Documents/PersonalNotes or /path/to/dir" });
  const aclModeSel = el(
    "select",
    null,
    el("option", { value: "read_only", text: "read_only" }),
    el("option", { value: "read_write", text: "read_write" }),
  );
  const aclReasonIn = el("input", { type: "text", placeholder: "reason (e.g. Obsidian vault)" });

  const aclListEl =
    pathStatuses.length > 0
      ? el(
          "div",
          { className: "perm-list" },
          ...pathStatuses.map((p) => {
            const sub = [p.reason || "", Array.isArray(p.entries) ? `${p.entries.length} ACE(s)` : "", p.error || ""].filter(Boolean).join(" · ");
            return el(
              "div",
              { className: "perm-row" },
              el(
                "div",
                { className: "perm-row-main" },
                el("div", { className: "perm-row-title mono", text: p.path }),
                sub ? el("div", { className: "perm-row-meta small muted", text: sub }) : null,
              ),
              el(
                "div",
                { className: "perm-row-actions" },
                badge(p.mode || "read_only", p.mode === "read_write" ? "warn" : "ok"),
                el("button", {
                  type: "button",
                  className: "btn btn-sm btn-danger",
                  text: "Revoke ACL",
                  onclick: () => handlers.onRevokePathACL(p.path),
                }),
              ),
            );
          }),
        )
      : el("div", { className: "perm-list" }, renderEmptyRow("No host directory POSIX ACLs granted to assistant user."));

  const aclsPanel = el(
    "div",
    { className: "stack" },
    el(
      "section",
      { className: "settings-card stack-sm" },
      el("div", { className: "perm-section-head" }, el("h4", { className: "card-title m-0", text: "Granted Host Directories" }), badge(`${pathStatuses.length}`, "neutral")),
      el("div", {
        className: "small muted",
        text: `Only explicit paths below (excluding secrets such as ~/.ssh, ~/.fleet, Keychains) are readable by ${assistantUser}.`,
      }),
      aclListEl,
    ),
    el(
      "section",
      { className: "settings-card stack-sm" },
      el("h4", { className: "card-title m-0", text: "Grant Path ACL" }),
      el("div", { className: "grid-2" }, field("Host Directory Path", aclPathIn), field("Access Mode", aclModeSel)),
      field("Reason", aclReasonIn),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm btn-primary",
          text: "Grant Path ACL",
          onclick: () =>
            handlers.onGrantPathACL({
              path: aclPathIn.value.trim(),
              mode: aclModeSel.value,
              reason: aclReasonIn.value.trim(),
            }),
        }),
      ),
    ),
  );

  // --- Tab 3: Boundary & Grants ---
  const netToggleChk = el("input", {
    type: "checkbox",
    checked: untrustedAllow,
    onchange: () => handlers.onToggleUntrustedNetwork(Boolean(netToggleChk.checked)),
  });

  const grantsListEl =
    activeGrants.length > 0
      ? el(
          "div",
          { className: "perm-list" },
          ...activeGrants.map((g) => {
            const sub = [g.purpose || "", g.expires_at ? `expires: ${g.expires_at}` : ""].filter(Boolean).join(" · ");
            return el(
              "div",
              { className: "perm-row" },
              el(
                "div",
                { className: "perm-row-main" },
                el(
                  "div",
                  { className: "perm-row-title" },
                  badge(g.domain || "vault", "info"),
                  badge(g.mode || "session", "neutral"),
                  el("span", { className: "mono", text: `#${g.channel_id}${g.topic_id ? ` / ${g.topic_id}` : ""}` }),
                ),
                sub ? el("div", { className: "perm-row-meta small muted", text: sub }) : null,
              ),
              el(
                "div",
                { className: "perm-row-actions" },
                el("button", {
                  type: "button",
                  className: "btn btn-sm btn-danger",
                  text: "Revoke",
                  onclick: () => handlers.onRevokeGrant(g),
                }),
              ),
            );
          }),
        )
      : el("div", { className: "perm-list" }, renderEmptyRow("No active domain-scoped grants."));

  const boundaryPanel = el(
    "div",
    { className: "stack" },
    el(
      "section",
      { className: "settings-card stack" },
      el(
        "div",
        { className: "settings-card-head" },
        el(
          "label",
          { className: "check-row settings-feature-toggle" },
          netToggleChk,
          el(
            "div",
            { className: "settings-feature-title" },
            el("strong", { text: "Allow Untrusted Event Outbound Network" }),
            el("div", { className: "small muted", text: "Controls Seatbelt outbound internet during untrusted event runs (untrusted_allow_network)" }),
          ),
        ),
        badge(untrustedAllow ? "On" : "Off", untrustedAllow ? "warn" : "ok"),
      ),
      el(
        "div",
        { className: "perm-boundary-grid" },
        el(
          "div",
          { className: "perm-boundary-box" },
          el("div", { className: "perm-row-title" }, el("strong", { text: "Trusted Turns" }), badge("Online", "ok")),
          el("div", { className: "small muted", text: `Chat, timers, heartbeats, and trusted events have full ${assistantUser} workspace access and outbound network.` }),
        ),
        el(
          "div",
          { className: "perm-boundary-box" },
          el("div", { className: "perm-row-title" }, el("strong", { text: "Untrusted Event Turns" }), badge(untrustedAllow ? "Online" : "Offline", untrustedAllow ? "warn" : "neutral")),
          el("div", { className: "small muted", text: "Run inside isolated ephemeral mktemp directories and always require once-only approval for sensitive tools." }),
        ),
      ),
    ),
    el(
      "section",
      { className: "settings-card stack-sm" },
      el("div", { className: "perm-section-head" }, el("h4", { className: "card-title m-0", text: "Active Domain Grants" }), badge(`${activeGrants.length}`, "neutral")),
      grantsListEl,
    ),
  );

  // --- Navigation Shell ---
  const tabs = [
    { id: "events", label: "Event Trust", count: observed.length, panel: eventsPanel },
    { id: "acls", label: "Host ACLs", count: pathStatuses.length, panel: aclsPanel },
    { id: "boundary", label: "Boundary & Grants", count: activeGrants.length, panel: boundaryPanel },
  ];
  const navBtns = new Map();
  const selectTab = (id) => {
    uiState.activeTab = id;
    for (const tab of tabs) {
      const on = tab.id === id;
      const btn = navBtns.get(tab.id);
      if (btn) {
        btn.classList.toggle("active", on);
      }
      tab.panel.classList.toggle("hidden", !on);
    }
  };

  const navList = el(
    "nav",
    { className: "settings-nav", "aria-label": "Permissions sections" },
    ...tabs.map((tab) => {
      const btn = el(
        "button",
        {
          type: "button",
          className: `settings-nav-btn${uiState.activeTab === tab.id ? " active" : ""}`,
          onclick: () => selectTab(tab.id),
        },
        el("span", { text: tab.label }),
        el("span", { className: "badge badge-neutral", text: String(tab.count) }),
      );
      navBtns.set(tab.id, btn);
      return btn;
    }),
  );

  selectTab(uiState.activeTab);

  const shellChildren = [
    el(
      "div",
      { className: "settings-body" },
      navList,
      el("div", { className: "settings-content" }, eventsPanel, aclsPanel, boundaryPanel),
    ),
  ];
  if (handlers.onClose) {
    shellChildren.push(
      el(
        "div",
        { className: "settings-footer" },
        el("button", { type: "button", className: "btn btn-primary", text: "Done", onclick: handlers.onClose }),
      ),
    );
  }

  container.appendChild(el("div", { className: "settings-shell" }, ...shellChildren));
}

export async function openAssistantPermissionsModal(onChanged) {
  const wrap = el("div", { className: "settings-shell" }, el("div", { className: "loading-box", text: "Loading permissions…" }));
  const uiState = { activeTab: "events", filterMode: "all", searchQuery: "", suggestions: null };

  const notifyChanged = () => {
    if (onChanged) {
      onChanged();
    }
  };

  const reload = async () => {
    const data = await api("GET", "/v1/assistant/permissions");
    renderPermissionsContent(
      wrap,
      data,
      {
        onClose: closeModal,
        onError: (err) => toast((err && err.message) || "Action failed", "error"),
        onToggleUntrustedNetwork: async (allow) => {
          try {
            await api("PUT", "/v1/assistant/permissions/untrusted-network", { allow });
            toast(`Untrusted event network ${allow ? "enabled" : "disabled"}`, "ok");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
          }
        },
        onSuggestEventTrust: async () => api("POST", "/v1/assistant/permissions/event-trust/suggest", {}),
        onUpsertEventTrust: async (rule) => {
          try {
            await api("PUT", "/v1/assistant/permissions/event-trust", rule);
            toast("Event trust rule saved", "ok");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
          }
        },
        onApplyEventTrustBatch: async (rules) => {
          try {
            for (const rule of rules) {
              await api("PUT", "/v1/assistant/permissions/event-trust", rule);
            }
            toast(`Applied ${rules.length} event trust rule${rules.length === 1 ? "" : "s"}`, "ok");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
            await reload();
          }
        },
        onDeleteEventTrust: async (rule) => {
          try {
            const q = new URLSearchParams({
              source: rule.source || "",
              type: rule.type || "",
              actor: rule.actor || "",
            });
            await api("DELETE", `/v1/assistant/permissions/event-trust?${q.toString()}`);
            toast("Event trust rule removed", "info");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
          }
        },
        onGrantPathACL: async (req) => {
          try {
            await api("POST", "/v1/assistant/permissions/paths", req);
            toast("Host path POSIX ACL granted", "ok");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
          }
        },
        onRevokePathACL: async (path) => {
          try {
            await api("DELETE", `/v1/assistant/permissions/paths?path=${encodeURIComponent(path)}`);
            toast("Host path POSIX ACL revoked", "info");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
          }
        },
        onRevokeGrant: async (g) => {
          try {
            const q = new URLSearchParams({
              channel: g.channel_id || "",
              topic_id: g.topic_id || "",
              domain: g.domain || "",
            });
            await api("DELETE", `/v1/assistant/permissions/grants?${q.toString()}`);
            toast("Domain grant revoked", "info");
            await reload();
            notifyChanged();
          } catch (err) {
            toast(err.message, "error");
          }
        },
      },
      uiState,
    );
  };
  openModal("Permissions & Event Trust", wrap, { wide: true });
  try {
    await reload();
  } catch (err) {
    clear(wrap);
    wrap.appendChild(el("div", { className: "settings-content" }, el("div", { className: "alert-banner alert-danger", text: err.message || "Failed loading permissions" })));
  }
}
