import { api, badge, clear, confirmDialog, el, formatBytes, openModal, relTime, toast } from "./lib.js";
import { applyTopicTone, topicDotClass } from "./chat_topics.js";

const TEXT_PREVIEW_EXTS = new Set([
  ".txt",
  ".md",
  ".markdown",
  ".csv",
  ".tsv",
  ".json",
  ".jsonl",
  ".yaml",
  ".yml",
  ".toml",
  ".xml",
  ".html",
  ".htm",
  ".css",
  ".js",
  ".mjs",
  ".ts",
  ".py",
  ".sh",
  ".sql",
  ".log",
  ".ini",
  ".env",
  ".cfg",
]);

const EXT_LABELS = {
  ".pdf": "PDF",
  ".png": "PNG",
  ".jpg": "JPEG",
  ".jpeg": "JPEG",
  ".webp": "WebP",
  ".gif": "GIF",
  ".svg": "SVG",
  ".csv": "CSV",
  ".tsv": "TSV",
  ".xlsx": "Excel",
  ".xls": "Excel",
  ".parquet": "Parquet",
  ".docx": "Word",
  ".doc": "Word",
  ".pptx": "PowerPoint",
  ".ppt": "PowerPoint",
  ".md": "Markdown",
  ".markdown": "Markdown",
  ".txt": "Text",
  ".rtf": "RTF",
  ".html": "HTML",
  ".htm": "HTML",
  ".json": "JSON",
  ".jsonl": "JSONL",
  ".yaml": "YAML",
  ".yml": "YAML",
  ".py": "Python",
  ".ts": "TypeScript",
  ".js": "JavaScript",
  ".mjs": "JS Module",
  ".sql": "SQL",
  ".sh": "Shell",
  ".xml": "XML",
  ".mp3": "Audio",
  ".wav": "Audio",
  ".m4a": "Audio",
  ".ogg": "Audio",
  ".opus": "Audio",
  ".flac": "Audio",
  ".aac": "Audio",
  ".mp4": "Video",
  ".webm": "Video",
  ".mov": "Video",
  ".zip": "ZIP",
  ".tar": "TAR",
  ".gz": "GZIP",
};

const SOURCE_LABELS = {
  upload: "Uploaded",
  vault: "Vault",
  tool_output: "Tool spill",
  mcp: "MCP",
  sandbox: "Generated",
  code_exec: "Code run",
  published: "Published",
  http: "HTTP fetch",
};

export function formatWorkspaceSourceLabel(source) {
  const key = String(source || "").trim().toLowerCase();
  if (!key) {
    return "";
  }
  return SOURCE_LABELS[key] || key;
}

function fileExt(name) {
  const clean = String(name || "").split("/").pop() || "";
  const idx = clean.lastIndexOf(".");
  return idx > 0 ? clean.slice(idx).toLowerCase() : "";
}

export function isTextPreviewableFile(item) {
  if (!item || item.is_dir) {
    return false;
  }
  const size = Number(item.size_bytes) || 0;
  if (size > 256 * 1024) {
    return false;
  }
  const mime = String(item.mime_type || "").toLowerCase();
  if (mime.startsWith("text/") || mime.startsWith("application/json") || mime.includes("xml") || mime.includes("javascript")) {
    return true;
  }
  return TEXT_PREVIEW_EXTS.has(fileExt(item.path));
}

export function classifyWorkspaceFile(item) {
  const rawPath = String((item && item.path) || "");
  let direction = "root";
  let rel = rawPath;
  if (rawPath.startsWith("out/")) {
    direction = "out";
    rel = rawPath.slice(4);
  } else if (rawPath.startsWith("in/")) {
    direction = "in";
    rel = rawPath.slice(3);
  }
  const slashIdx = rel.lastIndexOf("/");
  const filename = slashIdx >= 0 ? rel.slice(slashIdx + 1) : rel;
  const folder = slashIdx >= 0 ? rel.slice(0, slashIdx + 1) : "";
  const ext = fileExt(filename);
  const mime = String((item && item.mime_type) || "").toLowerCase();
  const source = String((item && item.source) || "").toLowerCase();
  const isSpill = source === "tool_output" || (direction === "in" && /^out-[0-9a-f]{8,}\.txt$/i.test(filename));
  const isImage = mime.startsWith("image/") && !mime.includes("svg");
  const isPDF = ext === ".pdf" || mime === "application/pdf";

  let kind = "file";
  let tileText = "FILE";
  if (isSpill) {
    kind = "spill";
    tileText = "LOG";
  } else if (isPDF) {
    kind = "pdf";
    tileText = "PDF";
  } else if (isImage) {
    kind = "image";
    tileText = "IMG";
  } else if ([".csv", ".tsv", ".xlsx", ".xls", ".parquet"].includes(ext) || mime.includes("spreadsheet") || mime.includes("csv")) {
    kind = "sheet";
    tileText = "DATA";
  } else if ([".docx", ".doc", ".pptx", ".ppt", ".md", ".markdown", ".txt", ".rtf", ".html", ".htm"].includes(ext) || mime.includes("wordprocessing") || mime.includes("presentation")) {
    kind = "doc";
    tileText = "DOC";
  } else if ([".py", ".ts", ".js", ".mjs", ".json", ".jsonl", ".yaml", ".yml", ".sql", ".sh", ".xml", ".toml"].includes(ext) || mime.includes("json")) {
    kind = "code";
    tileText = "CODE";
  } else if (mime.startsWith("audio/") || mime.startsWith("video/") || [".mp3", ".wav", ".m4a", ".ogg", ".opus", ".flac", ".aac", ".mp4", ".webm", ".mov"].includes(ext)) {
    kind = "media";
    tileText = "AV";
  } else if ([".zip", ".tar", ".gz", ".tgz"].includes(ext) || mime.includes("zip")) {
    kind = "archive";
    tileText = "ZIP";
  }

  let kindLabel = isSpill ? "Tool Spill" : EXT_LABELS[ext] || "";
  if (!kindLabel) {
    if (isImage) {
      kindLabel = "Image";
    } else if (mime.startsWith("audio/")) {
      kindLabel = "Audio";
    } else if (mime.startsWith("video/")) {
      kindLabel = "Video";
    } else if (mime.startsWith("text/")) {
      kindLabel = "Text";
    } else {
      kindLabel = "File";
    }
  }

  return {
    direction,
    filename,
    folder,
    kind,
    tileText,
    kindLabel,
    isSpill,
    isImage,
    isPDF,
    isTextPreviewable: isTextPreviewableFile(item),
  };
}

export function collectWorkspaceTopics(listing, channelTopics = []) {
  const topicMetaMap = new Map();
  for (const t of Array.isArray(channelTopics) ? channelTopics : []) {
    if (t && t.id) {
      topicMetaMap.set(t.id, t);
    }
  }
  const all = [
    ...(Array.isArray(listing && listing.out) ? listing.out : []),
    ...(Array.isArray(listing && listing.in) ? listing.in : []),
    ...(Array.isArray(listing && listing.root) ? listing.root : []),
  ];
  const byID = new Map();
  let unassignedCount = 0;
  for (const item of all) {
    const cls = classifyWorkspaceFile(item);
    if (!item || !item.topic_id) {
      unassignedCount++;
      continue;
    }
    const existing = byID.get(item.topic_id) || {
      id: item.topic_id,
      slug: item.topic_slug || "",
      title: item.topic_title || "",
      status: item.topic_status || "",
      attention_state: "",
      count: 0,
      outCount: 0,
      inCount: 0,
      totalBytes: 0,
      latestAt: "",
    };
    const known = topicMetaMap.get(item.topic_id);
    if (known) {
      existing.slug = existing.slug || known.slug || "";
      existing.title = existing.title || known.title || "";
      existing.status = existing.status || known.status || "";
      existing.attention_state = known.attention_state || "";
    }
    existing.count++;
    if (cls.direction === "out") {
      existing.outCount++;
    } else if (cls.direction === "in") {
      existing.inCount++;
    }
    existing.totalBytes += Number(item.size_bytes) || 0;
    if (item.modified_at && (!existing.latestAt || item.modified_at > existing.latestAt)) {
      existing.latestAt = item.modified_at;
    }
    byID.set(item.topic_id, existing);
  }
  const topics = Array.from(byID.values()).sort((a, b) => {
    if (a.latestAt !== b.latestAt) {
      return b.latestAt.localeCompare(a.latestAt);
    }
    return (a.title || a.slug || a.id).localeCompare(b.title || b.slug || b.id);
  });
  return { topics, unassignedCount };
}

export function filterWorkspaceItems(items, { topicFilter = "", query = "", includeSpills = false } = {}) {
  const list = Array.isArray(items) ? items : [];
  const q = String(query || "").trim().toLowerCase();
  return list.filter((item) => {
    if (!item) {
      return false;
    }
    const cls = classifyWorkspaceFile(item);
    if (!includeSpills && cls.isSpill) {
      return false;
    }
    if (topicFilter === "__unassigned__") {
      if (item.topic_id) {
        return false;
      }
    } else if (topicFilter) {
      if (item.topic_id !== topicFilter) {
        return false;
      }
    }
    if (!q) {
      return true;
    }
    const hay = [item.path, item.label, item.source, formatWorkspaceSourceLabel(item.source), item.topic_slug, item.topic_title, item.mime_type, cls.kindLabel]
      .filter(Boolean)
      .join(" ")
      .toLowerCase();
    return hay.includes(q);
  });
}

export function groupWorkspaceByTopic(items, { focusedTopicID = "", channelTopics = [] } = {}) {
  const topicMetaMap = new Map();
  for (const t of Array.isArray(channelTopics) ? channelTopics : []) {
    if (t && t.id) {
      topicMetaMap.set(t.id, t);
    }
  }
  const groups = new Map();
  for (const item of Array.isArray(items) ? items : []) {
    if (!item) {
      continue;
    }
    const key = item.topic_id || "__unassigned__";
    let g = groups.get(key);
    if (!g) {
      const known = item.topic_id ? topicMetaMap.get(item.topic_id) : null;
      g = {
        id: item.topic_id || "",
        key,
        slug: item.topic_slug || (known && known.slug) || "",
        title: item.topic_title || (known && known.title) || (item.topic_id ? item.topic_id : "Unassigned / Channel-wide"),
        status: item.topic_status || (known && known.status) || "",
        attention_state: (known && known.attention_state) || "",
        outputs: [],
        inputs: [],
        other: [],
        totalBytes: 0,
        latestAt: "",
      };
      groups.set(key, g);
    }
    const cls = classifyWorkspaceFile(item);
    if (cls.direction === "out") {
      g.outputs.push(item);
    } else if (cls.direction === "in") {
      g.inputs.push(item);
    } else {
      g.other.push(item);
    }
    g.totalBytes += Number(item.size_bytes) || 0;
    if (item.modified_at && (!g.latestAt || item.modified_at > g.latestAt)) {
      g.latestAt = item.modified_at;
    }
  }
  return Array.from(groups.values()).sort((a, b) => {
    if (a.key === "__unassigned__" && b.key !== "__unassigned__") {
      return 1;
    }
    if (b.key === "__unassigned__" && a.key !== "__unassigned__") {
      return -1;
    }
    if (focusedTopicID) {
      if (a.id === focusedTopicID && b.id !== focusedTopicID) {
        return -1;
      }
      if (b.id === focusedTopicID && a.id !== focusedTopicID) {
        return 1;
      }
    }
    if (a.latestAt !== b.latestAt) {
      return b.latestAt.localeCompare(a.latestAt);
    }
    return a.title.localeCompare(b.title);
  });
}

export async function openSandboxWorkspaceModal({
  activeChannel,
  focusedTopicID = "",
  channelTopics = [],
  fileInput,
  signal,
  onMutated = null,
  onFocusTopic = null,
}) {
  const shell = el("div", { className: "workspace-shell" }, el("div", { className: "workspace-scroll muted small", text: "Loading /work workspace…" }));
  let latestData = null;
  let viewMode = "by_topic";
  let selectedTopic = "";
  let initialTopicPicked = false;
  let searchQuery = "";
  let showSpills = false;
  let spillsInitialized = false;
  const openPreviews = new Map();

  const notifyMutated = () => {
    if (typeof onMutated === "function") {
      onMutated();
    }
  };

  const renderFileRow = (item, { showTopicPill = false } = {}) => {
    const cls = classifyWorkspaceFile(item);
    const fileURL = `/v1/assistant/sandbox/file?channel=${encodeURIComponent(activeChannel)}&path=${encodeURIComponent(item.path)}`;
    const deletable = !item.is_dir && (cls.direction === "in" || cls.direction === "out");
    const rowCls = [
      "ws-file-row",
      cls.direction === "out" ? "ws-file-out" : cls.direction === "in" ? "ws-file-in" : "",
      cls.isSpill ? "ws-file-spill" : "",
    ]
      .filter(Boolean)
      .join(" ");

    const visual = cls.isImage
      ? el("img", { className: "file-thumb", src: `${fileURL}&inline=1`, alt: cls.filename })
      : el("div", { className: `ws-type-tile ws-kind-${cls.kind}`, text: cls.tileText });

    const dirBadge =
      cls.direction === "out"
        ? badge("OUTPUT", "ok")
        : cls.direction === "in"
          ? badge("INPUT", "info")
          : badge("WORK", "neutral");
    const srcText = formatWorkspaceSourceLabel(item.source);
    const srcBadge = srcText ? badge(srcText, cls.isSpill ? "neutral" : "info") : null;

    const contextParts = [];
    if (cls.folder) {
      contextParts.push(cls.folder);
    }
    if (item.label) {
      contextParts.push(item.label);
    }

    const topicPill =
      showTopicPill && item.topic_id
        ? el("button", {
            type: "button",
            className: "chip small ws-topic-pill",
            text: item.topic_slug ? `$${item.topic_slug}` : item.topic_title || item.topic_id,
            title: item.topic_title ? `Filter to topic: ${item.topic_title}` : "Filter to topic",
            onclick: () => {
              selectedTopic = item.topic_id;
              renderContent();
            },
          })
        : null;
    if (topicPill) {
      applyTopicTone(topicPill, item.topic_id);
    }

    const previewBox = el("div", { className: "ws-preview-box hidden" });
    const renderSavedPreview = async () => {
      if (!openPreviews.has(item.path)) {
        previewBox.classList.add("hidden");
        clear(previewBox);
        return;
      }
      previewBox.classList.remove("hidden");
      clear(previewBox);
      if (cls.isImage) {
        previewBox.appendChild(el("img", { className: "workspace-preview-img", src: `${fileURL}&inline=1`, alt: cls.filename }));
        return;
      }
      const cached = openPreviews.get(item.path);
      if (typeof cached === "string") {
        previewBox.appendChild(el("pre", { className: "workspace-preview-pre", text: cached }));
        return;
      }
      previewBox.appendChild(el("div", { className: "muted small", text: "Loading preview…" }));
      try {
        const resp = await fetch(fileURL, { credentials: "same-origin", signal });
        if (!resp.ok) {
          throw new Error(`${resp.status} ${resp.statusText}`);
        }
        let text = await resp.text();
        if (text.length > 65536) {
          text = `${text.slice(0, 65536)}\n… [preview truncated at 64 KB; download for full file]`;
        }
        openPreviews.set(item.path, text);
        clear(previewBox);
        previewBox.appendChild(el("pre", { className: "workspace-preview-pre", text: text || "(empty file)" }));
      } catch (err) {
        clear(previewBox);
        previewBox.appendChild(el("div", { className: "muted small", text: `Preview error: ${err.message}` }));
      }
    };

    const canInlinePreview = !item.is_dir && (cls.isTextPreviewable || cls.isImage);
    const previewBtn = canInlinePreview
      ? el("button", {
          type: "button",
          className: `btn btn-sm${openPreviews.has(item.path) ? " active" : ""}`,
          text: openPreviews.has(item.path) ? "Hide" : "Preview",
          onclick: () => {
            if (openPreviews.has(item.path)) {
              openPreviews.delete(item.path);
            } else {
              openPreviews.set(item.path, cls.isImage ? true : null);
            }
            previewBtn.textContent = openPreviews.has(item.path) ? "Hide" : "Preview";
            previewBtn.classList.toggle("active", openPreviews.has(item.path));
            void renderSavedPreview();
          },
        })
      : null;

    const actions = !item.is_dir
      ? el(
          "div",
          { className: "actions-row ws-file-actions" },
          previewBtn,
          cls.isImage || cls.isPDF
            ? el("a", { className: "btn btn-sm", href: `${fileURL}&inline=1`, target: "_blank", rel: "noopener noreferrer", text: "Open" })
            : null,
          el("a", { className: "btn btn-sm", href: fileURL, download: cls.filename || "file", text: "Download" }),
          deletable
            ? el("button", {
                type: "button",
                className: "btn btn-sm",
                text: "×",
                "aria-label": `Delete ${item.path}`,
                onclick: async () => {
                  await api("DELETE", fileURL);
                  openPreviews.delete(item.path);
                  await loadWorkspace();
                  notifyMutated();
                },
              })
            : null,
        )
      : null;

    const card = el(
      "div",
      { className: rowCls },
      el(
        "div",
        { className: "ws-file-main-row" },
        visual,
        el(
          "div",
          { className: "file-card-meta" },
          el(
            "div",
            { className: "ws-file-title-line" },
            el("span", { className: "ws-file-name", text: cls.filename || item.path, title: `/work/${item.path}` }),
            dirBadge,
            srcBadge,
          ),
          contextParts.length > 0 ? el("div", { className: "ws-file-context small muted", text: contextParts.join(" · ") }) : null,
          el(
            "div",
            { className: "ws-file-meta-line small muted" },
            el("span", {
              text: item.is_dir
                ? "directory"
                : `${formatBytes(item.size_bytes)} · ${item.modified_at ? relTime(item.modified_at) : "saved"} · ${cls.kindLabel}`,
            }),
            topicPill,
          ),
        ),
        actions,
      ),
      previewBox,
    );
    if (openPreviews.has(item.path)) {
      void renderSavedPreview();
    }
    return card;
  };

  const runCleanup = async (scope, extra = {}, confirmTitle = "", confirmMsg = "") => {
    if (confirmTitle) {
      const ok = await confirmDialog(confirmTitle, confirmMsg, "Clean Up", true);
      if (!ok) {
        return;
      }
    }
    const res = await api("POST", "/v1/assistant/sandbox/cleanup", {
      channel: activeChannel,
      scope,
      ...extra,
    });
    const count = Number(res.removed_files) || 0;
    const freed = formatBytes(Number(res.removed_bytes) || 0);
    toast(count > 0 ? `Removed ${count} file${count === 1 ? "" : "s"} (${freed})` : "Workspace is already clean", "ok");
    await loadWorkspace();
    notifyMutated();
  };

  const renderContent = () => {
    if (!latestData) {
      return;
    }
    const allIn = Array.isArray(latestData.in) ? latestData.in : [];
    const allOut = Array.isArray(latestData.out) ? latestData.out : [];
    const allRoot = Array.isArray(latestData.root) ? latestData.root : [];
    const allCombined = [...allOut, ...allIn, ...allRoot];
    const spillCount = allCombined.filter((it) => classifyWorkspaceFile(it).isSpill).length;
    const nonSpillCount = allCombined.length - spillCount;

    if (!spillsInitialized) {
      showSpills = nonSpillCount === 0 && spillCount > 0;
      spillsInitialized = true;
    }

    const { topics, unassignedCount } = collectWorkspaceTopics(latestData, channelTopics);
    if (!initialTopicPicked) {
      initialTopicPicked = true;
      if (focusedTopicID && topics.some((t) => t.id === focusedTopicID)) {
        selectedTopic = focusedTopicID;
      }
    }
    if (selectedTopic && selectedTopic !== "__unassigned__" && !topics.some((t) => t.id === selectedTopic)) {
      selectedTopic = "";
    }

    const retentionDays = Number(latestData.retention_days ?? 7);
    const totalBytes = Number(latestData.total_bytes) || 0;

    const nonSpillInCount = allIn.filter((it) => !classifyWorkspaceFile(it).isSpill).length;

    const headerEl = el("div", { className: "workspace-header stack-sm" });

    // 1. Summary Strip
    headerEl.appendChild(
      el(
        "div",
        { className: "workspace-summary" },
        badge(`${allOut.length} output${allOut.length === 1 ? "" : "s"}`, allOut.length > 0 ? "ok" : "neutral"),
        badge(`${nonSpillInCount} input${nonSpillInCount === 1 ? "" : "s"}`, nonSpillInCount > 0 ? "info" : "neutral"),
        spillCount > 0 ? badge(`${spillCount} tool spill${spillCount === 1 ? "" : "s"}`, "neutral") : null,
        badge(formatBytes(totalBytes), "neutral"),
        badge(retentionDays > 0 ? `Auto-cleanup: ${retentionDays}d` : "Auto-cleanup: Off", retentionDays > 0 ? "neutral" : "warn"),
      ),
    );

    // Focused-topic banner when scoped automatically or manually to current topic
    if (focusedTopicID && selectedTopic === focusedTopicID) {
      const curMeta = topics.find((t) => t.id === focusedTopicID);
      headerEl.appendChild(
        el(
          "div",
          { className: "workspace-banner small" },
          el("span", {
            text: `Showing files for current topic${curMeta && curMeta.title ? ` (“${curMeta.title}”)` : ""}.`,
          }),
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Show all topics",
            onclick: () => {
              selectedTopic = "";
              renderContent();
            },
          }),
        ),
      );
    }

    // 2. Toolbar (View Segmented Toggle + Topic Select + Search + Spills toggle)
    const viewToggle = el(
      "div",
      { className: "seg-control", role: "group", "aria-label": "Workspace view" },
      ...[
        ["by_topic", "By Topic"],
        ["outputs", `Outputs (${allOut.length})`],
        ["inputs", `Inputs (${allIn.length})`],
      ].map(([id, label]) =>
        el("button", {
          type: "button",
          className: `seg-btn${viewMode === id ? " active" : ""}`,
          "aria-pressed": viewMode === id ? "true" : "false",
          text: label,
          onclick: () => {
            if (viewMode !== id) {
              viewMode = id;
              renderContent();
            }
          },
        }),
      ),
    );

    const topicSelect = el(
      "select",
      {
        "aria-label": "Filter by topic",
        onchange: () => {
          selectedTopic = topicSelect.value;
          renderContent();
        },
      },
      el("option", { value: "", text: `All topics (${allCombined.length})`, selected: selectedTopic === "" }),
      ...topics.map((t) => {
        const curMark = focusedTopicID && t.id === focusedTopicID ? " (current)" : "";
        const slugPart = t.slug ? `$${t.slug} · ` : "";
        return el("option", {
          value: t.id,
          text: `${slugPart}${t.title || t.id}${curMark} (${t.count})`,
          selected: selectedTopic === t.id,
        });
      }),
      unassignedCount > 0
        ? el("option", { value: "__unassigned__", text: `Unassigned (${unassignedCount})`, selected: selectedTopic === "__unassigned__" })
        : null,
    );

    const searchInput = el("input", {
      type: "search",
      className: "workspace-search-in",
      placeholder: "Search files, topics, tools…",
      value: searchQuery,
      oninput: () => {
        searchQuery = searchInput.value;
        renderBodyOnly();
      },
    });

    const spillsBtn =
      spillCount > 0
        ? el("button", {
            type: "button",
            className: `chip${showSpills ? " active" : ""}`,
            text: `${showSpills ? "Hide" : "Show"} tool spills (${spillCount})`,
            onclick: () => {
              showSpills = !showSpills;
              renderContent();
            },
          })
        : null;

    headerEl.appendChild(
      el("div", { className: "workspace-toolbar" }, viewToggle, topicSelect, searchInput, spillsBtn),
    );

    // 3. Actions row
    const actionsRow = el(
      "div",
      { className: "actions-row" },
      el("button", {
        type: "button",
        className: "btn btn-sm btn-primary",
        text: "Upload to /work/in/",
        onclick: () => fileInput.click(),
      }),
      retentionDays > 0
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: `Clean Stale (${retentionDays}d+)`,
            onclick: () => void runCleanup("stale", { older_than_days: retentionDays }),
          })
        : null,
      selectedTopic && selectedTopic !== "__unassigned__"
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Clear Topic Files",
            onclick: () =>
              void runCleanup(
                "topic",
                { topic_id: selectedTopic },
                "Clear Topic Files",
                "Delete all /work/in/ and /work/out/ files linked to this topic?",
              ),
          })
        : null,
      !selectedTopic && allOut.length > 0
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Clear Outputs",
            onclick: () =>
              void runCleanup("out", {}, "Clear Outputs", `Delete all ${allOut.length} file(s) in /work/out/ for #${activeChannel}?`),
          })
        : null,
      !selectedTopic && allIn.length > 0
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Clear Inputs",
            onclick: () =>
              void runCleanup("in", {}, "Clear Inputs", `Delete all ${allIn.length} staged file(s) in /work/in/ for #${activeChannel}?`),
          })
        : null,
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Reset VM",
        onclick: async () => {
          const ok = await confirmDialog("Reset Sandbox", `Stop & reset sandbox micro-VM for #${activeChannel}? (Clears /work/out/)`, "Reset", true);
          if (!ok) {
            return;
          }
          await api("POST", "/v1/assistant/sandbox/reset", { channel: activeChannel, clear_output: true });
          toast("Sandbox reset", "ok");
          await loadWorkspace();
          notifyMutated();
        },
      }),
    );
    headerEl.appendChild(actionsRow);

    const scrollEl = el("div", { className: "workspace-scroll stack" });

    const renderBodyOnly = () => {
      clear(scrollEl);
      const filteredAll = filterWorkspaceItems(allCombined, {
        topicFilter: selectedTopic,
        query: searchQuery,
        includeSpills: showSpills,
      });

      if (allCombined.length === 0) {
        scrollEl.appendChild(
          el("div", {
            className: "muted small",
            text: "Sandbox /work/ is empty. Upload files or run a sandbox task to stage inputs and deliverables.",
          }),
        );
        return;
      }

      if (filteredAll.length === 0) {
        const hint =
          !showSpills && spillCount > 0 && !searchQuery && !selectedTopic
            ? `Only ${spillCount} internal tool output spill(s) present. Click “Show tool spills” above to inspect them.`
            : "No files match the current filter.";
        scrollEl.appendChild(el("div", { className: "muted small", text: hint }));
        return;
      }

      if (viewMode === "by_topic") {
        const groups = groupWorkspaceByTopic(filteredAll, { focusedTopicID, channelTopics });
        for (const g of groups) {
          const isCurrent = Boolean(focusedTopicID && g.id && g.id === focusedTopicID);
          const countParts = [];
          if (g.outputs.length > 0) {
            countParts.push(`${g.outputs.length} output${g.outputs.length === 1 ? "" : "s"}`);
          }
          if (g.inputs.length > 0) {
            countParts.push(`${g.inputs.length} input${g.inputs.length === 1 ? "" : "s"}`);
          }
          if (g.other.length > 0) {
            countParts.push(`${g.other.length} root`);
          }
          countParts.push(formatBytes(g.totalBytes));

          const groupHead = el(
            "div",
            { className: "workspace-topic-head" },
            el(
              "div",
              { className: "workspace-topic-title-wrap" },
              g.id ? el("span", { className: topicDotClass(g.attention_state || (g.status === "archived" ? "done" : "open")) }) : null,
              el("strong", { className: "workspace-topic-title", text: g.title }),
              g.slug ? el("code", { className: "inline-code small", text: `$${g.slug}` }) : null,
              isCurrent ? badge("Current", "ok") : null,
              g.status && g.status !== "ongoing" ? badge(g.status, "neutral") : null,
            ),
            el(
              "div",
              { className: "actions-row" },
              el("span", { className: "small muted", text: countParts.join(" · ") }),
              g.id && typeof onFocusTopic === "function"
                ? el("button", {
                    type: "button",
                    className: "btn btn-sm",
                    text: "Open in chat",
                    onclick: () => onFocusTopic(g.id),
                  })
                : null,
              g.id
                ? el("button", {
                    type: "button",
                    className: "btn btn-sm",
                    text: "Clear",
                    onclick: () =>
                      void runCleanup("topic", { topic_id: g.id }, "Clear Topic Files", `Delete all workspace files tied to “${g.title}”?`),
                  })
                : null,
            ),
          );

          const groupBody = el("div", { className: "stack-sm" });
          if (g.outputs.length > 0) {
            groupBody.appendChild(el("div", { className: "workspace-subhead small muted", text: `Outputs — deliverables & generated files (${g.outputs.length})` }));
            const list = el("div", { className: "file-card-list" });
            for (const item of g.outputs) {
              list.appendChild(renderFileRow(item));
            }
            groupBody.appendChild(list);
          }
          if (g.inputs.length > 0) {
            groupBody.appendChild(el("div", { className: "workspace-subhead small muted", text: `Inputs — uploads & staged files (${g.inputs.length})` }));
            const list = el("div", { className: "file-card-list" });
            for (const item of g.inputs) {
              list.appendChild(renderFileRow(item));
            }
            groupBody.appendChild(list);
          }
          if (g.other.length > 0) {
            groupBody.appendChild(el("div", { className: "workspace-subhead small muted", text: `Workspace Root (${g.other.length})` }));
            const list = el("div", { className: "file-card-list" });
            for (const item of g.other) {
              list.appendChild(renderFileRow(item));
            }
            groupBody.appendChild(list);
          }

          const groupEl = el("section", { className: `workspace-topic-group${isCurrent ? " is-current" : ""}` }, groupHead, groupBody);
          if (g.id) {
            applyTopicTone(groupEl, g.id);
          }
          scrollEl.appendChild(groupEl);
        }
        return;
      }

      const targetDir = viewMode === "outputs" ? "out" : "in";
      const flatItems = filteredAll.filter((it) => classifyWorkspaceFile(it).direction === targetDir);
      if (flatItems.length === 0) {
        scrollEl.appendChild(el("div", { className: "muted small", text: `No ${targetDir === "out" ? "output" : "input"} files match the current filter.` }));
        return;
      }
      const list = el("div", { className: "file-card-list" });
      for (const item of flatItems) {
        list.appendChild(renderFileRow(item, { showTopicPill: true }));
      }
      scrollEl.appendChild(list);
    };

    clear(shell);
    shell.append(headerEl, scrollEl);
    renderBodyOnly();
  };

  const loadWorkspace = async () => {
    try {
      latestData = await api("GET", `/v1/assistant/sandbox/files?channel=${encodeURIComponent(activeChannel)}`, undefined, { signal });
      renderContent();
    } catch (err) {
      if (err && err.name === "AbortError") {
        return;
      }
      clear(shell);
      shell.appendChild(el("div", { className: "workspace-scroll muted small", text: err.message }));
    }
  };

  openModal(`Sandbox Workspace (#${activeChannel})`, shell, { wide: true });
  await loadWorkspace();
}
