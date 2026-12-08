import { api, badge, clear, el, field, openModal, toast } from "./lib.js";

/**
 * Render the interactive Permissions & Event Trust UI inside container, using handlers for API mutations.
 */
export function renderPermissionsContent(container, data, handlers) {
  clear(container);

  const untrustedAllow = Boolean(data && data.untrusted_allow_network);
  const policy = (data && data.owner_policy) || {};
  const rules = Array.isArray(policy.event_trust) ? policy.event_trust : [];
  const observed = Array.isArray(data && data.observed_events) ? data.observed_events : [];
  const pathStatuses = Array.isArray(data && data.path_statuses) ? data.path_statuses : [];
  const activeGrants = Array.isArray(data && data.active_grants) ? data.active_grants : [];
  const assistantUser = (data && data.assistant_user) || "fleet-assistant";

  // 1. OS User Space & Untrusted Event Network Toggle
  const netToggleChk = el("input", {
    type: "checkbox",
    checked: untrustedAllow,
    onchange: () => handlers.onToggleUntrustedNetwork(Boolean(netToggleChk.checked)),
  });
  container.appendChild(
    el(
      "section",
      { className: "settings-card stack" },
      el("div", { className: "gen-mini-row" }, el("h4", { className: "card-title m-0", text: "OS User Space & Network Boundary" }), badge(assistantUser, "info")),
      el("div", {
        className: "small muted",
        text: "Trusted chat/turns have full workspace access and outbound network by default. Untrusted event turns run in ephemeral directories and block outbound internet unless enabled below.",
      }),
      el(
        "label",
        { className: "check-row" },
        netToggleChk,
        el("span", { text: "Allow outbound network during untrusted event runs (untrusted_allow_network)" }),
      ),
    ),
  );

  // 2. Observed Event Categories & Event Trust Rules (+ Jev Advisor)
  const suggestBox = el("div", { className: "stack-sm mt-2" });
  const suggestBtn = el("button", {
    type: "button",
    className: "btn btn-sm",
    text: "Scan & Suggest (jev)",
    onclick: async () => {
      suggestBtn.disabled = true;
      suggestBtn.textContent = "Scanning…";
      try {
        const res = await handlers.onSuggestEventTrust();
        const suggestions = Array.isArray(res && res.suggestions) ? res.suggestions : [];
        clear(suggestBox);
        if (suggestions.length === 0) {
          suggestBox.appendChild(el("div", { className: "small muted", text: "No new event-trust rule suggestions." }));
          return;
        }
        for (const s of suggestions) {
          const suggestedTrust = s.suggested_trust || s.recommended_trust || s.trust || "untrusted";
          suggestBox.appendChild(
            el(
              "div",
              { className: "gen-native-card" },
              el(
                "div",
                { className: "gen-mini-row" },
                el("strong", { className: "mono", text: `${s.source || "*"} / ${s.type || "*"}${s.actor ? ` / ${s.actor}` : ""}` }),
                badge(suggestedTrust, suggestedTrust === "trusted" ? "ok" : "warn"),
                el("button", {
                  type: "button",
                  className: "btn btn-sm btn-primary",
                  text: "Apply",
                  onclick: () =>
                    handlers.onUpsertEventTrust({
                      source: s.source || "",
                      type: s.type || "",
                      actor: s.actor || "",
                      trust: suggestedTrust,
                      note: s.reason || "jev suggestion",
                    }),
                }),
              ),
              s.reason ? el("div", { className: "small muted", text: s.reason }) : null,
            ),
          );
        }
      } finally {
        suggestBtn.disabled = false;
        suggestBtn.textContent = "Scan & Suggest (jev)";
      }
    },
  });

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

  const observedRows =
    observed.length > 0
      ? observed.map((ev) => {
          const isTrusted = ev.trusted === true || ev.trust === "trusted";
          return el(
            "div",
            { className: "gen-native-card" },
            el(
              "div",
              { className: "gen-mini-row" },
              el("strong", { className: "mono", text: `${ev.source || "?"} · ${ev.type || "?"}` }),
              ev.sample_actor ? badge(`actor: ${ev.sample_actor}`, "neutral") : null,
              badge(isTrusted ? "trusted" : "untrusted", isTrusted ? "ok" : "warn"),
              el("span", { className: "small muted", text: `${ev.count || 0}×` }),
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
            ev.rule_source ? el("div", { className: "small muted mono", text: `matched: ${ev.rule_source}` }) : null,
          );
        })
      : [el("div", { className: "small muted", text: "No events recorded in events.db yet." })];

  const ruleRows =
    rules.length > 0
      ? rules.map((r) =>
          el(
            "div",
            { className: "gen-native-card" },
            el(
              "div",
              { className: "gen-mini-row" },
              el("span", { className: "mono small", text: `${r.source || "*"} / ${r.type || "*"}${r.actor ? ` / ${r.actor}` : ""}` }),
              badge(r.trust || "untrusted", r.trust === "trusted" ? "ok" : "warn"),
              r.note ? el("span", { className: "small muted", text: r.note }) : null,
              el("button", {
                type: "button",
                className: "btn btn-sm btn-danger",
                text: "Delete",
                onclick: () => handlers.onDeleteEventTrust(r),
              }),
            ),
          ),
        )
      : [el("div", { className: "small muted", text: "No custom event trust rules configured." })];

  container.appendChild(
    el(
      "section",
      { className: "settings-card stack" },
      el("div", { className: "gen-mini-row" }, el("h4", { className: "card-title m-0", text: "Event Trust Scanner & Rules" }), suggestBtn),
      suggestBox,
      el("div", { className: "small muted", text: "Observed Event Categories (events.db)" }),
      el("div", { className: "stack-sm" }, ...observedRows),
      el("div", { className: "small muted mt-2", text: "Configured Trust Rules" }),
      el("div", { className: "stack-sm" }, ...ruleRows),
      el(
        "div",
        { className: "grid-2 mt-2" },
        field("Source", srcIn),
        field("Event Type", typeIn),
        field("Actor (optional)", actorIn),
        field("Trust", trustSel),
      ),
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
              type: typeIn.value.trim(),
              actor: actorIn.value.trim(),
              trust: trustSel.value,
              note: noteIn.value.trim(),
            }),
        }),
      ),
    ),
  );

  // 3. Host Directory POSIX ACL Grants
  const aclPathIn = el("input", { type: "text", placeholder: "~/Documents/Notes or /path/to/dir" });
  const aclModeSel = el(
    "select",
    null,
    el("option", { value: "read_only", text: "read_only" }),
    el("option", { value: "read_write", text: "read_write" }),
  );
  const aclReasonIn = el("input", { type: "text", placeholder: "reason (e.g. Obsidian vault)" });

  const pathRows =
    pathStatuses.length > 0
      ? pathStatuses.map((p) =>
          el(
            "div",
            { className: "gen-native-card" },
            el(
              "div",
              { className: "gen-mini-row" },
              el("strong", { className: "mono small", text: p.path }),
              badge(p.mode || "read_only", p.mode === "read_write" ? "warn" : "ok"),
              el("button", {
                type: "button",
                className: "btn btn-sm btn-danger",
                text: "Revoke ACL",
                onclick: () => handlers.onRevokePathACL(p.path),
              }),
            ),
            el("div", {
              className: "small muted",
              text: [p.reason || "", Array.isArray(p.entries) ? `${p.entries.length} ACE(s)` : "", p.error || ""].filter(Boolean).join(" · "),
            }),
          ),
        )
      : [el("div", { className: "small muted", text: "No host directory POSIX ACLs granted to assistant user." })];

  container.appendChild(
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Host Directory POSIX ACLs" }),
      el("div", { className: "stack-sm" }, ...pathRows),
      el("div", { className: "grid-2 mt-2" }, field("Host Directory Path", aclPathIn), field("Access Mode", aclModeSel)),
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

  // 4. Active Domain-Scoped Grants
  const grantRows =
    activeGrants.length > 0
      ? activeGrants.map((g) =>
          el(
            "div",
            { className: "gen-native-card" },
            el(
              "div",
              { className: "gen-mini-row" },
              badge(g.domain || "vault", "info"),
              badge(g.mode || "session", "neutral"),
              el("span", { className: "mono small", text: `#${g.channel_id}${g.topic_id ? ` / ${g.topic_id}` : ""}` }),
              el("button", {
                type: "button",
                className: "btn btn-sm btn-danger",
                text: "Revoke",
                onclick: () => handlers.onRevokeGrant(g),
              }),
            ),
            g.purpose || g.expires_at
              ? el("div", { className: "small muted", text: [g.purpose || "", g.expires_at ? `expires: ${g.expires_at}` : ""].filter(Boolean).join(" · ") })
              : null,
          ),
        )
      : [el("div", { className: "small muted", text: "No active domain-scoped grants." })];

  container.appendChild(
    el(
      "section",
      { className: "settings-card stack" },
      el("h4", { className: "card-title m-0", text: "Active Domain Grants" }),
      el("div", { className: "stack-sm" }, ...grantRows),
    ),
  );
}

export async function openAssistantPermissionsModal(onChanged) {
  const wrap = el("div", { className: "stack" }, el("div", { className: "loading-box", text: "Loading permissions…" }));
  const reload = async () => {
    const data = await api("GET", "/v1/assistant/permissions");
    renderPermissionsContent(wrap, data, {
      onToggleUntrustedNetwork: async (allow) => {
        try {
          await api("PUT", "/v1/assistant/permissions/untrusted-network", { allow });
          toast(`Untrusted event network ${allow ? "enabled" : "disabled"}`, "ok");
          await reload();
          if (onChanged) {
            onChanged();
          }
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
          if (onChanged) {
            onChanged();
          }
        } catch (err) {
          toast(err.message, "error");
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
          if (onChanged) {
            onChanged();
          }
        } catch (err) {
          toast(err.message, "error");
        }
      },
      onGrantPathACL: async (req) => {
        try {
          await api("POST", "/v1/assistant/permissions/paths", req);
          toast("Host path POSIX ACL granted", "ok");
          await reload();
          if (onChanged) {
            onChanged();
          }
        } catch (err) {
          toast(err.message, "error");
        }
      },
      onRevokePathACL: async (path) => {
        try {
          await api("DELETE", `/v1/assistant/permissions/paths?path=${encodeURIComponent(path)}`);
          toast("Host path POSIX ACL revoked", "info");
          await reload();
          if (onChanged) {
            onChanged();
          }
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
          if (onChanged) {
            onChanged();
          }
        } catch (err) {
          toast(err.message, "error");
        }
      },
    });
  };
  openModal("Permissions & Event Trust", wrap);
  try {
    await reload();
  } catch (err) {
    clear(wrap);
    wrap.appendChild(el("div", { className: "alert-banner alert-danger", text: err.message || "Failed loading permissions" }));
  }
}
