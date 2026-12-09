import { api, clear, closeModal, el, formatBytes, openModal, svgIcon, toast } from "./lib.js";
import { filterTopicsForAutocomplete, findTopicTrigger, topicDotClass, applyTopicTone } from "./chat_topics.js";

export const SLASH_COMMANDS = [
  { command: "/new", description: "Start a fresh topic for this message" },
  { command: "/merge", description: "Merge topics (/merge $target or /merge $src $dst)" },
  { command: "/grant", description: "Grant Full authorization (/grant [15m|30m|2h|topic|session] [purpose])" },
  { command: "/revoke", description: "Revoke active Full authorization grant" },
  { command: "/haiku", description: "Route this message with Claude Haiku" },
  { command: "/sol", description: "Route this message with GPT-6.2 Sol" },
  { command: "/sonnet", description: "Route this message with Claude Sonnet" },
  { command: "/opus", description: "Route this message with Claude Opus" },
];

export function parseSlashGrant(text) {
  const trimmed = String(text || "").trim();
  const m = trimmed.match(/^\/grant(?:\s+(.*))?$/i);
  if (!m) {
    return null;
  }
  const rest = String(m[1] || "").trim();
  if (!rest) {
    return { mode: "ttl_30m", purpose: "" };
  }
  const sp = rest.match(/^(\S+)(?:\s+(.*))?$/);
  const first = (sp ? sp[1] : rest).toLowerCase();
  const tail = sp && sp[2] ? sp[2].trim() : "";
  const modeAliases = {
    "15m": "ttl_15m",
    ttl_15m: "ttl_15m",
    "30m": "ttl_30m",
    ttl_30m: "ttl_30m",
    "2h": "ttl_2h",
    ttl_2h: "ttl_2h",
    topic: "topic",
    session: "session",
  };
  if (modeAliases[first]) {
    return { mode: modeAliases[first], purpose: tail };
  }
  return { mode: "ttl_30m", purpose: rest };
}

export function isSlashRevoke(text) {
  return /^\/revoke(?:\s+.*)?$/i.test(String(text || "").trim());
}

/**
 * Detect a leading slash-command autocomplete trigger at the caret position.
 */
export function findSlashTrigger(text, caretPos) {
  if (typeof text !== "string" || typeof caretPos !== "number") {
    return null;
  }
  const before = text.slice(0, caretPos);
  const m = before.match(/^(\s*)(\/[a-zA-Z0-9_-]*)$/);
  if (!m) {
    return null;
  }
  return {
    start: m[1].length,
    end: caretPos,
    query: m[2].slice(1).toLowerCase(),
  };
}

export function filterSlashCommands(query) {
  const q = String(query || "").trim().toLowerCase();
  if (!q) {
    return SLASH_COMMANDS.slice();
  }
  return SLASH_COMMANDS.filter(
    (item) => item.command.slice(1).startsWith(q) || item.description.toLowerCase().includes(q),
  );
}

/**
 * Classify a keydown event on the chat composer textarea into an action.
 */
export function classifyChatComposerKey(ev, opts = {}) {
  if (!ev || ev.isComposing || ev.keyCode === 229) {
    return "ignore";
  }
  if (ev.key === "Enter" && ev.shiftKey && !ev.altKey) {
    return "send";
  }
  if (opts.autocompleteOpen) {
    if (ev.key === "ArrowDown") {
      return "ac_next";
    }
    if (ev.key === "ArrowUp") {
      return "ac_prev";
    }
    if (ev.key === "Escape") {
      return "ac_close";
    }
    if (ev.key === "Tab" || (ev.key === "Enter" && !ev.shiftKey && !ev.altKey && !ev.ctrlKey && !ev.metaKey)) {
      return "ac_apply";
    }
  }
  if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey) && !ev.altKey) {
    return "send";
  }
  if (ev.key === "Enter" && !ev.shiftKey && !ev.altKey) {
    return "newline";
  }
  return "ignore";
}

/**
 * Compute target height and overflowY for the chat composer textarea.
 */
export function computeComposerHeight(elNode, maxHeight = 128) {
  if (!elNode || elNode.value === "") {
    return { height: "", overflowY: "hidden" };
  }
  elNode.style.height = "auto";
  const borderY = Math.max(0, (elNode.offsetHeight || 0) - (elNode.clientHeight || 0));
  const contentHeight = (elNode.scrollHeight || 0) + borderY;
  const next = Math.min(contentHeight, maxHeight);
  return {
    height: next > 0 ? `${next}px` : "",
    overflowY: contentHeight > maxHeight ? "auto" : "hidden",
  };
}

/**
 * Cycle per-turn sandbox execution mode: auto -> force -> off -> auto.
 */
export function nextSandboxMode(cur) {
  const norm = String(cur || "auto").toLowerCase();
  if (norm === "auto" || norm === "") {
    return "force";
  }
  if (norm === "force") {
    return "off";
  }
  return "auto";
}

/**
 * Format human-readable label for a per-turn sandbox mode.
 */
export function formatSandboxModeLabel(mode) {
  const norm = String(mode || "auto").toLowerCase();
  if (norm === "force") {
    return "Sandbox: Force";
  }
  if (norm === "off") {
    return "Sandbox: Off";
  }
  return "Sandbox: Auto";
}

/**
 * Controller managing chat composer input, attachments, slash/topic autocomplete menu, reply chip, and voice recording.
 */
export function createChatComposer(deps) {
  const {
    signal,
    activeChannel,
    isEventsFeed,
    sandboxEnabled,
    transcribeEnabled,
    activityStripEl,
    locBtn,
    getFocusedTopicID,
    getChannelTopics,
    getTopicByID,
    onSend,
    onBeforeOpenActionsMenu,
    onWorkspaceMutated,
    onFocusInput,
  } = deps;

  const inputEl = el("textarea", {
    className: "chat-input",
    rows: "1",
    disabled: isEventsFeed,
    title: isEventsFeed ? "#events is a live zero-token Fleet event feed (read-only)" : "Shift+Enter to send · Enter for newline · Tip: $topic, /new, /haiku, /sol",
    placeholder: isEventsFeed ? "#events is read-only" : "Message assistant…",
  });
  const fileInput = el("input", { type: "file", multiple: true, className: "hidden" });
  const attachBtn = el("button", {
    type: "button",
    className: "btn btn-sm chat-composer-icon-btn chat-composer-attach-btn",
    text: "+",
    disabled: isEventsFeed,
    title: "Attach files, Vault notes, Sandbox mode, or Voice",
    "aria-label": "Attachments and tools",
    "aria-expanded": "false",
  });
  const actionsMenuEl = el("div", { className: "composer-actions-menu hidden", role: "menu" });
  const sandboxModeChipEl = el("div", { className: "sandbox-mode-chip hidden" });
  const recChipEl = el("div", { className: "rec-chip hidden" });
  const attachListEl = el("div", { className: "composer-attachments hidden" });
  const replyChipEl = el("div", { className: "reply-chip hidden" });
  const acBox = el("div", { className: "topic-autocomplete hidden", role: "listbox", "aria-label": "Suggestions" });
  const sendBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm btn-primary chat-send-btn",
      disabled: isEventsFeed,
      title: "Send message",
      "aria-label": "Send message",
    },
    svgIcon(["M12 19V5", "M5 12l7-7 7 7"], "chat-send-icon"),
    el("span", { className: "chat-send-label", text: "Send" }),
  );

  let sandboxMode = "auto";
  let pendingFiles = [];
  let replyTarget = null;
  let mediaRecorder = null;
  let mediaStream = null;
  let recTimer = null;
  let recStartMs = 0;

  let acState = null;
  let acKind = "";
  let acItems = [];
  let acIndex = 0;

  const resizeComposer = () => {
    const { height, overflowY } = computeComposerHeight(inputEl, 128);
    inputEl.style.height = height;
    inputEl.style.overflowY = overflowY;
  };

  const renderPendingFiles = () => {
    clear(attachListEl);
    attachListEl.classList.toggle("hidden", pendingFiles.length === 0);
    for (const f of pendingFiles) {
      const isImg = Boolean(f.is_image || (f.mime_type && String(f.mime_type).startsWith("image/")));
      const previewURL = `${f.url || `/v1/assistant/files/${f.id}`}?inline=1`;
      attachListEl.appendChild(
        el(
          "span",
          { className: "attach-chip mono small" },
          isImg ? el("img", { className: "attach-chip-thumb", src: previewURL, alt: f.name || "image" }) : null,
          el("span", { text: f.name }),
          el("button", {
            type: "button",
            className: "attach-chip-rm",
            "aria-label": `Remove ${f.name}`,
            text: "×",
            onclick: () => {
              pendingFiles = pendingFiles.filter((it) => it.id !== f.id);
              renderPendingFiles();
            },
          }),
        ),
      );
    }
  };

  const uploadSelectedFiles = async (files) => {
    if (!files || files.length === 0) {
      return;
    }
    const focusedTopicID = getFocusedTopicID();
    attachBtn.disabled = true;
    try {
      for (const file of files) {
        const fd = new FormData();
        fd.append("channel", activeChannel);
        if (focusedTopicID) {
          fd.append("topic_id", focusedTopicID);
        }
        fd.append("file", file);
        const resp = await fetch("/v1/assistant/files", { method: "POST", body: fd, credentials: "same-origin", signal });
        const data = await resp.json().catch(() => null);
        if (!resp.ok) {
          throw new Error((data && data.error) || `${resp.status} ${resp.statusText}`);
        }
        if (data && data.file) {
          pendingFiles.push(data.file);
        }
      }
      renderPendingFiles();
      if (onWorkspaceMutated) {
        onWorkspaceMutated();
      }
    } catch (err) {
      if (err && err.name === "AbortError") {
        return;
      }
      toast(err.message, "error");
    } finally {
      attachBtn.disabled = false;
      fileInput.value = "";
    }
  };

  const renderSandboxModeChip = () => {
    clear(sandboxModeChipEl);
    if (sandboxMode === "auto" || !sandboxEnabled) {
      sandboxModeChipEl.classList.add("hidden");
      return;
    }
    sandboxModeChipEl.classList.remove("hidden");
    sandboxModeChipEl.append(
      el("span", { className: `badge ${sandboxMode === "force" ? "badge-info" : "badge-warn"}`, text: formatSandboxModeLabel(sandboxMode) }),
      el("button", {
        type: "button",
        className: "attach-chip-rm",
        "aria-label": "Reset sandbox mode to Auto",
        text: "×",
        onclick: () => {
          sandboxMode = "auto";
          renderSandboxModeChip();
        },
      }),
    );
  };

  const closeActionsMenu = () => {
    actionsMenuEl.classList.add("hidden");
    attachBtn.setAttribute("aria-expanded", "false");
  };

  const openVaultPickerModal = () => {
    const focusedTopicID = getFocusedTopicID();
    const searchIn = el("input", { type: "search", placeholder: "Filter Obsidian vault files (PDF, CSV, images, notes)…" });
    const listEl = el("div", { className: "vault-picker-list stack" }, el("div", { className: "muted small", text: "Loading vault files…" }));
    const loadVaultFiles = async (q) => {
      try {
        const res = await api("GET", `/v1/assistant/vault/files?vault=all&limit=40&q=${encodeURIComponent(q || "")}`, undefined, { signal });
        const files = Array.isArray(res.files) ? res.files : [];
        clear(listEl);
        if (files.length === 0) {
          listEl.appendChild(el("div", { className: "muted small", text: "No matching files found." }));
          return;
        }
        for (const vf of files) {
          listEl.appendChild(
            el(
              "button",
              {
                type: "button",
                className: "vault-picker-item",
                onclick: async () => {
                  try {
                    const imp = await api("POST", "/v1/assistant/sandbox/vault-import", {
                      channel: activeChannel,
                      topic_id: focusedTopicID || "",
                      vault: vf.vault || "agent",
                      vault_path: vf.path,
                    });
                    if (imp && imp.file) {
                      pendingFiles.push(imp.file);
                      renderPendingFiles();
                      if (onWorkspaceMutated) {
                        onWorkspaceMutated();
                      }
                      toast(`Staged ${vf.name} to /work/in/`, "ok");
                    }
                    closeModal();
                  } catch (err) {
                    toast(err.message, "error");
                  }
                },
              },
              el("div", { className: "mono small", text: vf.path }),
              el("div", { className: "muted small", text: `${vf.vault || "agent"} · ${formatBytes(vf.size_bytes)} · ${vf.mime_type || "file"}` }),
            ),
          );
        }
      } catch (err) {
        clear(listEl);
        listEl.appendChild(el("div", { className: "muted small", text: err.message }));
      }
    };
    let searchTimer = null;
    searchIn.addEventListener("input", () => {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => void loadVaultFiles(searchIn.value), 160);
    });
    openModal("Attach from Obsidian Vault", el("div", { className: "stack" }, searchIn, listEl));
    void loadVaultFiles("");
  };

  const stopVoiceRecording = () => {
    clearInterval(recTimer);
    recTimer = null;
    recChipEl.classList.add("hidden");
    clear(recChipEl);
    if (mediaRecorder && mediaRecorder.state !== "inactive") {
      try {
        mediaRecorder.stop();
      } catch {
        // ignore stop error
      }
    }
    if (mediaStream) {
      for (const tr of mediaStream.getTracks()) {
        tr.stop();
      }
      mediaStream = null;
    }
  };

  const toggleVoiceRecording = async () => {
    if (mediaRecorder && mediaRecorder.state === "recording") {
      stopVoiceRecording();
      return;
    }
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia || typeof MediaRecorder === "undefined") {
      toast("Voice recording is not supported in this browser", "warn");
      return;
    }
    try {
      mediaStream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const chunks = [];
      const rec = new MediaRecorder(mediaStream);
      mediaRecorder = rec;
      recStartMs = Date.now();
      rec.ondataavailable = (ev) => {
        if (ev.data && ev.data.size > 0) {
          chunks.push(ev.data);
        }
      };
      rec.onstop = () => {
        const mime = rec.mimeType || "audio/webm";
        const ext = mime.includes("mp4") ? "m4a" : mime.includes("ogg") ? "ogg" : "webm";
        const blob = new Blob(chunks, { type: mime });
        mediaRecorder = null;
        if (blob.size > 0) {
          const f = new File([blob], `voice-note-${Date.now()}.${ext}`, { type: mime });
          void uploadSelectedFiles([f]);
        }
      };
      const renderRecChip = () => {
        const sec = Math.max(0, Math.floor((Date.now() - recStartMs) / 1000));
        clear(recChipEl);
        recChipEl.classList.remove("hidden");
        recChipEl.append(
          el("span", { className: "badge badge-danger", text: `● Recording ${sec}s` }),
          el("button", { type: "button", className: "btn btn-sm", text: "Stop & Attach", onclick: () => stopVoiceRecording() }),
        );
      };
      rec.start();
      renderRecChip();
      recTimer = setInterval(renderRecChip, 500);
    } catch (err) {
      stopVoiceRecording();
      toast(err.message || "Microphone access denied", "error");
    }
  };

  const renderActionsMenu = () => {
    clear(actionsMenuEl);
    actionsMenuEl.append(
      el("button", {
        type: "button",
        className: "composer-action-item",
        role: "menuitem",
        text: "📎 Upload file to /work/in/",
        onclick: () => {
          closeActionsMenu();
          fileInput.click();
        },
      }),
      el("button", {
        type: "button",
        className: "composer-action-item",
        role: "menuitem",
        text: "🗂 Attach from Obsidian Vault…",
        onclick: () => {
          closeActionsMenu();
          openVaultPickerModal();
        },
      }),
    );
    if (sandboxEnabled) {
      actionsMenuEl.appendChild(
        el("button", {
          type: "button",
          className: "composer-action-item",
          role: "menuitem",
          text: `🧪 ${formatSandboxModeLabel(sandboxMode)} (click to cycle)`,
          onclick: () => {
            sandboxMode = nextSandboxMode(sandboxMode);
            renderSandboxModeChip();
            closeActionsMenu();
          },
        }),
      );
    }
    if (transcribeEnabled && navigator.mediaDevices && navigator.mediaDevices.getUserMedia && typeof MediaRecorder !== "undefined") {
      actionsMenuEl.appendChild(
        el("button", {
          type: "button",
          className: "composer-action-item",
          role: "menuitem",
          text: mediaRecorder && mediaRecorder.state === "recording" ? "⏹ Stop voice recording" : "🎙 Record voice note",
          onclick: () => {
            closeActionsMenu();
            void toggleVoiceRecording();
          },
        }),
      );
    }
  };

  const renderReplyChip = () => {
    clear(replyChipEl);
    if (!replyTarget) {
      replyChipEl.classList.add("hidden");
      return;
    }
    replyChipEl.classList.remove("hidden");
    replyChipEl.append(
      el("span", { className: "small muted", text: `Replying to ${replyTarget.label}: ${replyTarget.preview}` }),
      el("button", {
        type: "button",
        className: "attach-chip-rm",
        "aria-label": "Clear reply target",
        text: "×",
        onclick: () => {
          replyTarget = null;
          renderReplyChip();
        },
      }),
    );
  };

  const setReplyTarget = (msg) => {
    if (!msg) {
      replyTarget = null;
      renderReplyChip();
      return;
    }
    const topicByID = getTopicByID();
    const top = msg.topic_id ? topicByID.get(msg.topic_id) : null;
    const label = top ? top.title : msg.role === "user" ? "your message" : "assistant";
    const preview = String(msg.content || "").replace(/\s+/g, " ").trim().slice(0, 60);
    replyTarget = { msgId: msg.id, topicId: msg.topic_id || "", label, preview };
    renderReplyChip();
    inputEl.focus();
  };

  const hideAutocomplete = () => {
    acState = null;
    acKind = "";
    acItems = [];
    acIndex = 0;
    clear(acBox);
    acBox.classList.add("hidden");
  };

  const applyAutocompleteItem = (item) => {
    if (!acState || !item) {
      return;
    }
    const val = inputEl.value;
    const insert = acKind === "slash" ? `${item.command} ` : `$${item.slug} `;
    const nextVal = val.slice(0, acState.start) + insert + val.slice(acState.end);
    inputEl.value = nextVal;
    const caret = acState.start + insert.length;
    if (typeof inputEl.setSelectionRange === "function") {
      inputEl.setSelectionRange(caret, caret);
    }
    hideAutocomplete();
    resizeComposer();
    inputEl.focus();
  };

  const renderAutocomplete = () => {
    if (!acState) {
      hideAutocomplete();
      return;
    }
    if (acKind === "slash") {
      acItems = filterSlashCommands(acState.query);
      if (acItems.length === 0) {
        hideAutocomplete();
        return;
      }
      if (acIndex >= acItems.length) {
        acIndex = 0;
      }
      clear(acBox);
      acBox.classList.remove("hidden");
      acItems.forEach((cmdItem, idx) => {
        acBox.appendChild(
          el(
            "button",
            {
              type: "button",
              role: "option",
              className: `topic-ac-item${idx === acIndex ? " active" : ""}`,
              "aria-selected": idx === acIndex ? "true" : "false",
              onmousedown: (ev) => {
                ev.preventDefault();
                applyAutocompleteItem(cmdItem);
              },
            },
            el("code", { className: "inline-code small", text: cmdItem.command }),
            el("span", { className: "topic-ac-title", text: cmdItem.description }),
          ),
        );
      });
      return;
    }

    const channelTopics = getChannelTopics();
    const { ongoing, archived } = filterTopicsForAutocomplete(channelTopics, acState.query);
    acItems = [...ongoing.slice(0, 8), ...archived.slice(0, 4)];
    if (acItems.length === 0) {
      hideAutocomplete();
      return;
    }
    if (acIndex >= acItems.length) {
      acIndex = 0;
    }
    clear(acBox);
    acBox.classList.remove("hidden");
    let renderedArchivedDivider = false;
    acItems.forEach((t, idx) => {
      if (t.status && t.status !== "ongoing" && !renderedArchivedDivider) {
        renderedArchivedDivider = true;
        acBox.appendChild(el("div", { className: "topic-ac-divider small muted", text: "Archived & done (resurfaces on select)" }));
      }
      const row = el(
        "button",
        {
          type: "button",
          role: "option",
          className: `topic-ac-item${idx === acIndex ? " active" : ""}`,
          "aria-selected": idx === acIndex ? "true" : "false",
          onmousedown: (ev) => {
            ev.preventDefault();
            applyAutocompleteItem(t);
          },
        },
        el("span", { className: topicDotClass(t.attention_state) }),
        el("code", { className: "inline-code small", text: `$${t.slug}` }),
        el("span", { className: "topic-ac-title", text: t.title || "" }),
      );
      applyTopicTone(row, t.id);
      acBox.appendChild(row);
    });
  };

  const updateAutocompleteFromCaret = () => {
    if (isEventsFeed) {
      hideAutocomplete();
      return;
    }
    const slashTrig = findSlashTrigger(inputEl.value, inputEl.selectionStart);
    if (slashTrig) {
      acState = slashTrig;
      acKind = "slash";
      renderAutocomplete();
      return;
    }
    const channelTopics = getChannelTopics();
    if (channelTopics.length === 0) {
      hideAutocomplete();
      return;
    }
    const trig = findTopicTrigger(inputEl.value, inputEl.selectionStart);
    if (!trig) {
      hideAutocomplete();
      return;
    }
    acState = trig;
    acKind = "topic";
    renderAutocomplete();
  };

  attachBtn.addEventListener("click", (ev) => {
    ev.stopPropagation();
    if (onBeforeOpenActionsMenu) {
      onBeforeOpenActionsMenu();
    }
    const willOpen = actionsMenuEl.classList.contains("hidden");
    if (willOpen) {
      renderActionsMenu();
      actionsMenuEl.classList.remove("hidden");
      attachBtn.setAttribute("aria-expanded", "true");
    } else {
      closeActionsMenu();
    }
  });
  fileInput.addEventListener("change", () => uploadSelectedFiles(Array.from(fileInput.files || [])));
  inputEl.addEventListener("paste", (ev) => {
    const files = Array.from((ev.clipboardData && ev.clipboardData.files) || []);
    if (files.length > 0) {
      ev.preventDefault();
      uploadSelectedFiles(files);
    }
  });
  inputEl.addEventListener("input", resizeComposer);
  inputEl.addEventListener("input", updateAutocompleteFromCaret);
  inputEl.addEventListener("click", updateAutocompleteFromCaret);
  if (onFocusInput) {
    inputEl.addEventListener("focus", onFocusInput);
  }
  sendBtn.addEventListener("click", () => void onSend(null));
  inputEl.addEventListener("keydown", (ev) => {
    const action = classifyChatComposerKey(ev, { autocompleteOpen: Boolean(acState && acItems.length > 0) });
    if (action === "ac_next") {
      ev.preventDefault();
      acIndex = (acIndex + 1) % acItems.length;
      renderAutocomplete();
    } else if (action === "ac_prev") {
      ev.preventDefault();
      acIndex = (acIndex - 1 + acItems.length) % acItems.length;
      renderAutocomplete();
    } else if (action === "ac_apply") {
      ev.preventDefault();
      applyAutocompleteItem(acItems[acIndex]);
    } else if (action === "ac_close") {
      ev.preventDefault();
      hideAutocomplete();
    } else if (action === "newline") {
      if (acState) {
        hideAutocomplete();
      }
    } else if (action === "send") {
      ev.preventDefault();
      void onSend(null);
    }
  });

  const composerBox = el(
    "div",
    { className: "chat-composer" },
    el(
      "div",
      { className: "chat-composer-inner" },
      acBox,
      actionsMenuEl,
      activityStripEl,
      sandboxModeChipEl,
      recChipEl,
      replyChipEl,
      attachListEl,
      fileInput,
      el(
        "div",
        { className: "chat-composer-row" },
        attachBtn,
        locBtn,
        inputEl,
        sendBtn,
      ),
    ),
  );
  composerBox.addEventListener("dragover", (ev) => {
    ev.preventDefault();
  });
  composerBox.addEventListener("drop", (ev) => {
    ev.preventDefault();
    const files = Array.from((ev.dataTransfer && ev.dataTransfer.files) || []);
    if (files.length > 0) {
      uploadSelectedFiles(files);
    }
  });

  return {
    composerBox,
    inputEl,
    attachBtn,
    actionsMenuEl,
    acBox,
    sendBtn,
    getDraftState: () => ({
      rawText: inputEl.value,
      pendingFiles: pendingFiles.slice(),
      replyTarget,
      sandboxMode,
    }),
    clearAfterSend: () => {
      inputEl.value = "";
      pendingFiles = [];
      replyTarget = null;
      renderPendingFiles();
      renderReplyChip();
      hideAutocomplete();
      resizeComposer();
    },
    clearReplyAndInput: () => {
      inputEl.value = "";
      replyTarget = null;
      renderReplyChip();
      hideAutocomplete();
      resizeComposer();
    },
    prefillText: (text) => {
      inputEl.value = String(text || "");
      const end = inputEl.value.length;
      if (typeof inputEl.setSelectionRange === "function") {
        inputEl.setSelectionRange(end, end);
      }
      resizeComposer();
      inputEl.focus();
    },
    setReplyTarget,
    closeActionsMenu,
    stopVoiceRecording,
    destroy: () => {
      stopVoiceRecording();
      if (onFocusInput && typeof inputEl.removeEventListener === "function") {
        inputEl.removeEventListener("focus", onFocusInput);
      }
    },
  };
}
