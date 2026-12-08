import { badge, el, openModal } from "./lib.js";
import { renderMarkdownDOM } from "./chat_markdown.js";

const ICON_GLYPHS = {
  check: "✓",
  ok: "✓",
  success: "✓",
  warn: "⚠",
  warning: "⚠",
  error: "✕",
  danger: "✕",
  info: "ℹ",
  clock: "⏱",
  time: "⏱",
  rocket: "🚀",
  deploy: "🚀",
  git: "⎇",
  branch: "⎇",
  bolt: "⚡",
  search: "🔍",
  link: "↗",
  settings: "⚙",
  agent: "🤖",
  shield: "🛡",
  chart: "📊",
  file: "📄",
  bell: "🔔",
};

function normalizeTone(raw) {
  const t = String(raw || "").trim().toLowerCase();
  if (t === "ok" || t === "success" || t === "green") return "ok";
  if (t === "warn" || t === "warning" || t === "yellow" || t === "amber") return "warn";
  if (t === "danger" || t === "error" || t === "err" || t === "red" || t === "fail") return "danger";
  if (t === "info" || t === "accent" || t === "blue") return "info";
  return "neutral";
}

function parsePointerSegments(pointer) {
  let clean = String(pointer || "").trim();
  if (clean.startsWith("@")) {
    clean = clean.slice(1).trim();
  }
  if (!clean.startsWith("/")) {
    return null;
  }
  return clean
    .slice(1)
    .split("/")
    .filter((s) => s.length > 0)
    .map((s) => s.replace(/~1/g, "/").replace(/~0/g, "~"));
}

/**
 * Resolve an RFC 6901 JSON Pointer (or @/path, or relative scope key) against dataModel/scopeItem.
 */
export function resolveA2UIPointer(dataModel, pointer, scopeItem = undefined) {
  const raw = String(pointer || "").trim();
  if (!raw) {
    return undefined;
  }
  const clean = raw.startsWith("@") ? raw.slice(1).trim() : raw;
  if (!clean.startsWith("/")) {
    if (scopeItem !== undefined && scopeItem !== null) {
      if (clean === "." || clean === "item") {
        return scopeItem;
      }
      if (typeof scopeItem === "object" && !Array.isArray(scopeItem)) {
        const segs = clean.split(".").filter(Boolean);
        let cur = scopeItem;
        for (const seg of segs) {
          if (cur && typeof cur === "object" && seg in cur) {
            cur = cur[seg];
          } else {
            cur = undefined;
            break;
          }
        }
        if (cur !== undefined) {
          return cur;
        }
      }
    }
    if (dataModel && typeof dataModel === "object" && clean in dataModel) {
      return dataModel[clean];
    }
    return undefined;
  }
  const segs = parsePointerSegments(clean);
  if (!segs) {
    return undefined;
  }
  if (segs.length === 0) {
    return dataModel;
  }
  let cur = dataModel;
  for (const seg of segs) {
    if (cur === null || cur === undefined) {
      return undefined;
    }
    if (Array.isArray(cur)) {
      const idx = Number.parseInt(seg, 10);
      if (Number.isNaN(idx) || idx < 0 || idx >= cur.length) {
        return undefined;
      }
      cur = cur[idx];
    } else if (typeof cur === "object") {
      if (!(seg in cur)) {
        return undefined;
      }
      cur = cur[seg];
    } else {
      return undefined;
    }
  }
  return cur;
}

const UNSAFE_POINTER_SEGMENTS = new Set(["__proto__", "constructor", "prototype"]);

/**
 * Mutate a JSON Pointer path in dataModel, creating intermediate objects as needed.
 */
export function setA2UIPointer(dataModel, pointer, value) {
  if (!dataModel || typeof dataModel !== "object") {
    return false;
  }
  const segs = parsePointerSegments(pointer);
  if (!segs || segs.length === 0) {
    return false;
  }
  if (segs.some((seg) => UNSAFE_POINTER_SEGMENTS.has(seg))) {
    return false;
  }
  let cur = dataModel;
  for (let i = 0; i < segs.length - 1; i++) {
    const seg = segs[i];
    if (!Object.prototype.hasOwnProperty.call(cur, seg) || !cur[seg] || typeof cur[seg] !== "object" || Array.isArray(cur[seg])) {
      cur[seg] = {};
    }
    cur = cur[seg];
  }
  cur[segs[segs.length - 1]] = value;
  return true;
}

function scalarText(val) {
  if (val === null || val === undefined) {
    return "";
  }
  if (typeof val === "string") {
    return val;
  }
  if (typeof val === "number" || typeof val === "boolean") {
    return String(val);
  }
  try {
    return JSON.stringify(val);
  } catch {
    return String(val);
  }
}

function interpolateString(str, dataModel, scopeItem) {
  if (!str.includes("{{")) {
    return str;
  }
  return str.replace(/\{\{\s*([^}]+?)\s*\}\}/g, (_, expr) => {
    const resolved = resolveA2UIPointer(dataModel, expr, scopeItem);
    return resolved === undefined ? "" : scalarText(resolved);
  });
}

/**
 * Resolve literal values, {"path": "/a/b"}, "@ /a/b", relative scope keys, and {{ /path }} interpolation.
 */
export function resolveA2UIValue(val, dataModel, scopeItem = undefined) {
  if (val === null || val === undefined) {
    return undefined;
  }
  if (typeof val === "string") {
    const trimmed = val.trim();
    if (trimmed.startsWith("@")) {
      const rest = trimmed.slice(1).trim();
      if (rest.startsWith("/") || scopeItem !== undefined) {
        return resolveA2UIPointer(dataModel, rest, scopeItem);
      }
    }
    return interpolateString(val, dataModel, scopeItem);
  }
  if (typeof val === "object" && !Array.isArray(val)) {
    if (typeof val.path === "string" && val.path.trim()) {
      const resolved = resolveA2UIPointer(dataModel, val.path, scopeItem);
      if (resolved !== undefined) {
        return resolved;
      }
      if (val.literalString !== undefined) return val.literalString;
      if (val.literal !== undefined) return val.literal;
      return undefined;
    }
    if (val.literalString !== undefined) return val.literalString;
    if (val.literal !== undefined) return val.literal;
  }
  return val;
}

function resolveBindingPath(prop) {
  if (typeof prop === "string") {
    const t = prop.trim();
    if (t.startsWith("@")) {
      const rest = t.slice(1).trim();
      return rest.startsWith("/") ? rest : "";
    }
    return t.startsWith("/") ? t : "";
  }
  if (prop && typeof prop === "object" && typeof prop.path === "string") {
    return prop.path.trim();
  }
  return "";
}

/**
 * Format an A2UI button or row action into a follow-up chat prompt string.
 */
export function formatA2UIActionPrompt(action, dataModel, scopeItem = undefined) {
  if (!action) {
    return "";
  }
  if (typeof action === "string") {
    return scalarText(resolveA2UIValue(action, dataModel, scopeItem)).trim();
  }
  if (typeof action !== "object") {
    return "";
  }
  if (action.prompt !== undefined) {
    const p = scalarText(resolveA2UIValue(action.prompt, dataModel, scopeItem)).trim();
    if (p) return p;
  }
  const ev = action.event && typeof action.event === "object" ? action.event : action;
  if (ev.prompt !== undefined) {
    const p = scalarText(resolveA2UIValue(ev.prompt, dataModel, scopeItem)).trim();
    if (p) return p;
  }
  const ctx = ev.context && typeof ev.context === "object" ? ev.context : null;
  if (ctx) {
    const keys = Object.keys(ctx);
    if (keys.length === 1 && (keys[0] === "prompt" || keys[0] === "value" || keys[0] === "message")) {
      const single = scalarText(resolveA2UIValue(ctx[keys[0]], dataModel, scopeItem)).trim();
      if (single) return single;
    }
    if (ctx.prompt !== undefined) {
      const p = scalarText(resolveA2UIValue(ctx.prompt, dataModel, scopeItem)).trim();
      if (p) return p;
    }
  }
  const name = String(ev.name || "").trim();
  if (!name) {
    return "";
  }
  if (!ctx) {
    return `[A2UI: ${name}]`;
  }
  const pairs = [];
  for (const k of Object.keys(ctx).sort()) {
    const resolved = resolveA2UIValue(ctx[k], dataModel, scopeItem);
    const txt = scalarText(resolved).trim();
    if (txt !== "") {
      pairs.push(`${k}=${txt}`);
    }
  }
  return pairs.length > 0 ? `[A2UI: ${name}] ${pairs.join(", ")}` : `[A2UI: ${name}]`;
}

/**
 * Allow only inline data:image/... URIs or same-origin /v1/assistant/files/... paths.
 */
export function isSafeA2UIImageURL(url) {
  const s = String(url || "").trim();
  if (!s) {
    return false;
  }
  const low = s.toLowerCase();
  if (low.startsWith("data:image/")) {
    return true;
  }
  return s.startsWith("/v1/assistant/files/") && !s.includes("..");
}

function clonePlain(obj) {
  if (!obj || typeof obj !== "object") {
    return {};
  }
  try {
    return JSON.parse(JSON.stringify(obj));
  } catch {
    return { ...obj };
  }
}

function buttonClassForVariant(variant) {
  const v = String(variant || "").trim().toLowerCase();
  if (v === "primary" || v === "filled") return "btn btn-sm btn-primary";
  if (v === "danger" || v === "destructive") return "btn btn-sm btn-danger";
  if (v === "ghost" || v === "text") return "btn btn-sm btn-ghost";
  return "btn btn-sm";
}

/**
 * Render an A2UI v0.9 surface into a native Fleet Console card.
 */
export function renderA2UISurface(surfaceData, title, sendPromptFn) {
  const card = el("div", { className: "gen-native-card a2ui-surface" });
  if (title) {
    card.appendChild(el("div", { className: "gen-widget-title", text: title }));
  }
  if (!surfaceData || typeof surfaceData !== "object") {
    card.appendChild(el("div", { className: "a2ui-empty", text: "Invalid A2UI surface" }));
    return card;
  }

  const rawComps = Array.isArray(surfaceData.components) ? surfaceData.components : [];
  const byID = new Map();
  for (const c of rawComps) {
    if (c && typeof c === "object" && c.id) {
      byID.set(String(c.id), c);
    }
  }
  const rootID = String(surfaceData.root || (rawComps[0] && rawComps[0].id) || "");
  if (!rootID || !byID.has(rootID)) {
    card.appendChild(el("div", { className: "a2ui-empty", text: "Empty A2UI surface" }));
    return card;
  }

  const dataModel = clonePlain(surfaceData.dataModel || surfaceData.data_model || {});
  const activeTabs = new Map();
  const bindings = [];
  const notifyBindings = () => {
    for (const fn of bindings) {
      try {
        fn();
      } catch {
        // keep other reactive bindings updating
      }
    }
  };
  const registerBinding = (fn) => {
    bindings.push(fn);
    fn();
  };

  const componentKind = (compID) => {
    const c = byID.get(String(compID || ""));
    return c ? String(c.component || c.type || "").trim() : "";
  };

  const findDuplicateTitleID = (rootCompID) => {
    const normTitle = String(title || "").trim().toLowerCase();
    if (!normTitle) return "";
    const rootComp = byID.get(String(rootCompID || ""));
    if (!rootComp || String(rootComp.component || rootComp.type || "").trim() !== "Card") {
      return "";
    }
    let candidateID = "";
    if (rootComp.child) {
      const inner = byID.get(String(rootComp.child));
      const innerKind = inner ? String(inner.component || inner.type || "").trim() : "";
      if (innerKind === "Column" && Array.isArray(inner.children) && inner.children.length > 0) {
        candidateID = String(inner.children[0] || "");
      } else {
        candidateID = String(rootComp.child);
      }
    } else if (Array.isArray(rootComp.children) && rootComp.children.length > 0) {
      candidateID = String(rootComp.children[0] || "");
    }
    if (!candidateID) return "";
    const cand = byID.get(candidateID);
    if (!cand || String(cand.component || cand.type || "").trim() !== "Text") {
      return "";
    }
    const rawTxt = typeof cand.text === "string"
      ? cand.text
      : cand.text && typeof cand.text === "object"
        ? cand.text.literalString ?? cand.text.literal ?? ""
        : "";
    return String(rawTxt || "").trim().toLowerCase() === normTitle ? candidateID : "";
  };

  const duplicateTitleID = findDuplicateTitleID(rootID);

  const renderComponent = (compID, scopeItem = undefined, visiting = new Set(), isSurfaceRoot = false) => {
    const id = String(compID || "");
    if (!id || !byID.has(id)) {
      return el("span", { className: "small muted", text: id ? `[missing ${id}]` : "" });
    }
    if (visiting.has(id)) {
      return el("span", { className: "small muted", text: `[cycle ${id}]` });
    }
    const comp = byID.get(id);
    const nextVisiting = new Set(visiting);
    nextVisiting.add(id);
    const kind = String(comp.component || comp.type || "").trim();

    switch (kind) {
      case "Column": {
        const cls = ["a2ui-col"];
        if (comp.align) cls.push(`a2ui-align-${String(comp.align).toLowerCase()}`);
        if (comp.justify) cls.push(`a2ui-justify-${String(comp.justify).toLowerCase()}`);
        const box = el("div", { className: cls.join(" ") });
        const children = Array.isArray(comp.children) ? comp.children : [];
        for (const cid of children) {
          if (duplicateTitleID && String(cid) === duplicateTitleID) continue;
          box.appendChild(renderComponent(cid, scopeItem, nextVisiting));
        }
        return box;
      }

      case "Row": {
        const children = Array.isArray(comp.children) ? comp.children : [];
        const cls = ["a2ui-row"];
        if (children.length > 0 && children.every((cid) => componentKind(cid) === "Metric")) {
          cls.push("a2ui-metrics-row");
        } else if (children.length > 0 && children.every((cid) => componentKind(cid) === "Button")) {
          cls.push("a2ui-actions-row");
        }
        if (comp.align) cls.push(`a2ui-align-${String(comp.align).toLowerCase()}`);
        if (comp.justify) cls.push(`a2ui-justify-${String(comp.justify).toLowerCase()}`);
        const box = el("div", { className: cls.join(" ") });
        for (const cid of children) {
          box.appendChild(renderComponent(cid, scopeItem, nextVisiting));
        }
        return box;
      }

      case "Card": {
        const tone = comp.tone ? normalizeTone(comp.tone) : "";
        const cls = ["a2ui-card"];
        if (tone) {
          cls.push(`a2ui-card-${tone}`);
        } else if (isSurfaceRoot) {
          cls.push("a2ui-card-flat");
        }
        const box = el("div", { className: cls.join(" ") });
        if (comp.child) {
          if (!(duplicateTitleID && String(comp.child) === duplicateTitleID)) {
            box.appendChild(renderComponent(comp.child, scopeItem, nextVisiting));
          }
        } else if (Array.isArray(comp.children)) {
          for (const cid of comp.children) {
            if (duplicateTitleID && String(cid) === duplicateTitleID) continue;
            box.appendChild(renderComponent(cid, scopeItem, nextVisiting));
          }
        }
        return box;
      }

      case "List": {
        const box = el("div", { className: "a2ui-list" });
        const ch = comp.children;
        if (Array.isArray(ch)) {
          if (ch.length === 0) {
            box.appendChild(el("div", { className: "a2ui-empty", text: "No items" }));
            return box;
          }
          for (const cid of ch) {
            box.appendChild(renderComponent(cid, scopeItem, nextVisiting));
          }
          return box;
        }
        if (ch && typeof ch === "object") {
          const tmplID = String(ch.componentId || ch.component_id || "");
          const listPath = String(ch.path || ch.dataBinding || "");
          registerBinding(() => {
            while (box.firstChild) box.removeChild(box.firstChild);
            const items = resolveA2UIPointer(dataModel, listPath, scopeItem);
            if (!Array.isArray(items) || items.length === 0) {
              box.appendChild(el("div", { className: "a2ui-empty", text: "No items" }));
              return;
            }
            for (const item of items) {
              box.appendChild(renderComponent(tmplID, item, nextVisiting));
            }
          });
          return box;
        }
        return box;
      }

      case "Tabs": {
        const tabs = Array.isArray(comp.tabItems) ? comp.tabItems : Array.isArray(comp.tabs) ? comp.tabs : [];
        if (tabs.length === 0) {
          return el("div", { className: "a2ui-empty", text: "No tabs" });
        }
        if (!activeTabs.has(id)) {
          activeTabs.set(id, 0);
        }
        const wrap = el("div", { className: "a2ui-tabs" });
        const bar = el("div", { className: "a2ui-tab-bar", role: "tablist" });
        const panel = el("div", { className: "a2ui-tab-panel", role: "tabpanel" });
        const renderTabsState = () => {
          const activeIdx = Math.min(Math.max(activeTabs.get(id) || 0, 0), tabs.length - 1);
          while (bar.firstChild) bar.removeChild(bar.firstChild);
          while (panel.firstChild) panel.removeChild(panel.firstChild);
          tabs.forEach((tab, idx) => {
            const tabTitle = scalarText(resolveA2UIValue(tab.title || tab.label || `Tab ${idx + 1}`, dataModel, scopeItem));
            const isSel = idx === activeIdx;
            bar.appendChild(
              el("button", {
                type: "button",
                role: "tab",
                "aria-selected": isSel ? "true" : "false",
                className: isSel ? "a2ui-tab-btn active" : "a2ui-tab-btn",
                text: tabTitle,
                onclick: () => {
                  activeTabs.set(id, idx);
                  renderTabsState();
                },
              }),
            );
          });
          const cur = tabs[activeIdx];
          if (cur && cur.child) {
            panel.appendChild(renderComponent(cur.child, scopeItem, nextVisiting));
          }
        };
        renderTabsState();
        wrap.append(bar, panel);
        return wrap;
      }

      case "Divider":
        return el("hr", { className: "a2ui-divider" });

      case "Modal": {
        const triggerWrap = el("div", { className: "a2ui-modal-trigger" });
        const modalTitle = scalarText(resolveA2UIValue(comp.title || "Details", dataModel, scopeItem)) || "Details";
        const open = () => {
          const body = comp.contentChild ? renderComponent(comp.contentChild, scopeItem, nextVisiting) : el("div");
          openModal(modalTitle, body);
        };
        if (comp.entryPointChild) {
          const triggerNode = renderComponent(comp.entryPointChild, scopeItem, nextVisiting);
          triggerNode.addEventListener("click", (ev) => {
            ev.stopPropagation();
            open();
          });
          triggerWrap.appendChild(triggerNode);
        } else {
          triggerWrap.appendChild(
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: modalTitle,
              onclick: open,
            }),
          );
        }
        return triggerWrap;
      }

      case "Text": {
        const variant = String(comp.variant || comp.usageHint || "body").toLowerCase();
        const useMarkdown = Boolean(comp.markdown);
        const node = el("div", { className: `a2ui-text a2ui-text-${variant}` });
        registerBinding(() => {
          const txt = scalarText(resolveA2UIValue(comp.text, dataModel, scopeItem));
          while (node.firstChild) node.removeChild(node.firstChild);
          if (variant === "code") {
            node.appendChild(el("pre", { className: "code-block small" }, el("code", { text: txt })));
          } else if (useMarkdown) {
            node.appendChild(renderMarkdownDOM(txt));
          } else {
            node.textContent = txt;
          }
        });
        return node;
      }

      case "Icon": {
        const name = scalarText(resolveA2UIValue(comp.name, dataModel, scopeItem)).trim().toLowerCase();
        const glyph = ICON_GLYPHS[name] || "•";
        return el("span", { className: "a2ui-icon", "aria-hidden": "true", text: glyph });
      }

      case "Image": {
        const rawSrc = scalarText(resolveA2UIValue(comp.url ?? comp.src, dataModel, scopeItem));
        const alt = scalarText(resolveA2UIValue(comp.alt || comp.description || "image", dataModel, scopeItem));
        if (!isSafeA2UIImageURL(rawSrc)) {
          return el("div", { className: "a2ui-empty", text: "[blocked image URL]" });
        }
        return el("img", { className: "a2ui-image", src: rawSrc, alt, loading: "lazy" });
      }

      case "Badge": {
        const wrap = el("span", { className: "a2ui-badge-wrap" });
        registerBinding(() => {
          while (wrap.firstChild) wrap.removeChild(wrap.firstChild);
          const txt = scalarText(resolveA2UIValue(comp.text ?? comp.label, dataModel, scopeItem));
          const tone = normalizeTone(resolveA2UIValue(comp.tone, dataModel, scopeItem));
          wrap.appendChild(badge(txt, tone));
        });
        return wrap;
      }

      case "Metric": {
        const tone = comp.tone ? normalizeTone(resolveA2UIValue(comp.tone, dataModel, scopeItem)) : "neutral";
        const box = el("div", { className: `a2ui-metric a2ui-metric-${tone}` });
        registerBinding(() => {
          while (box.firstChild) box.removeChild(box.firstChild);
          const label = scalarText(resolveA2UIValue(comp.label, dataModel, scopeItem));
          const value = scalarText(resolveA2UIValue(comp.value, dataModel, scopeItem));
          const delta = scalarText(resolveA2UIValue(comp.delta, dataModel, scopeItem));
          if (label) box.appendChild(el("div", { className: "a2ui-metric-label", text: label }));
          box.appendChild(el("div", { className: "a2ui-metric-value", text: value }));
          if (delta) box.appendChild(el("div", { className: "a2ui-metric-delta", text: delta }));
        });
        return box;
      }

      case "KeyValue": {
        const kv = el("div", { className: "kv-list" });
        const appendRow = (k, v) => {
          const kText = scalarText(k).trim();
          const vText = scalarText(v).trim();
          if (!kText && !vText) return;
          if (kText) {
            kv.appendChild(el("div", { className: "kv-label", text: kText }));
            kv.appendChild(el("div", { className: "kv-value", text: vText }));
          } else {
            kv.appendChild(el("div", { className: "kv-value kv-span-full", text: vText }));
          }
        };
        const appendScalar = (rawVal) => {
          const txt = scalarText(rawVal).trim();
          if (!txt) return;
          const sep = txt.indexOf(": ");
          if (sep > 0 && sep <= 48) {
            const k = txt.slice(0, sep).trim();
            const v = txt.slice(sep + 2).trim();
            if (k && v) {
              appendRow(k, v);
              return;
            }
          }
          appendRow("", txt);
        };
        registerBinding(() => {
          while (kv.firstChild) kv.removeChild(kv.firstChild);
          const resolvedItems = resolveA2UIValue(comp.items, dataModel, scopeItem);
          if (Array.isArray(resolvedItems)) {
            for (const rawItem of resolvedItems) {
              const item = resolveA2UIValue(rawItem, dataModel, scopeItem);
              if (item === null || item === undefined) continue;
              if (typeof item === "string" || typeof item === "number" || typeof item === "boolean") {
                appendScalar(item);
              } else if (Array.isArray(item)) {
                if (item.length >= 2) {
                  appendRow(
                    resolveA2UIValue(item[0], dataModel, scopeItem),
                    resolveA2UIValue(item[1], dataModel, scopeItem),
                  );
                } else if (item.length === 1) {
                  appendScalar(resolveA2UIValue(item[0], dataModel, scopeItem));
                }
              } else if (typeof item === "object") {
                if (
                  item.key !== undefined ||
                  item.label !== undefined ||
                  item.name !== undefined ||
                  item.value !== undefined
                ) {
                  appendRow(
                    resolveA2UIValue(item.key ?? item.label ?? item.name, dataModel, scopeItem),
                    resolveA2UIValue(item.value, dataModel, scopeItem),
                  );
                } else {
                  for (const [k, v] of Object.entries(item)) {
                    appendRow(k, resolveA2UIValue(v, dataModel, scopeItem));
                  }
                }
              }
            }
          } else if (resolvedItems && typeof resolvedItems === "object") {
            for (const [k, v] of Object.entries(resolvedItems)) {
              appendRow(k, resolveA2UIValue(v, dataModel, scopeItem));
            }
          } else if (resolvedItems !== undefined && resolvedItems !== null) {
            appendScalar(resolvedItems);
          }
          if (!kv.firstChild) {
            kv.appendChild(el("div", { className: "a2ui-empty", text: "No details" }));
          }
        });
        return kv;
      }

      case "Table": {
        const wrap = el("div", { className: "a2ui-table-wrap" });
        registerBinding(() => {
          while (wrap.firstChild) wrap.removeChild(wrap.firstChild);
          const rawCols = Array.isArray(comp.columns) ? comp.columns : [];
          const cols = rawCols.map((c) => (typeof c === "string" ? { key: c, label: c } : { key: c.key || c.label || "", label: c.label || c.key || "" }));
          const rowsVal = resolveA2UIValue(comp.rows, dataModel, scopeItem);
          const rows = Array.isArray(rowsVal) ? rowsVal : [];
          const tbl = el("table", { className: "a2ui-table" });
          if (cols.length > 0) {
            const thead = el("thead");
            const tr = el("tr");
            for (const col of cols) {
              tr.appendChild(el("th", { text: col.label }));
            }
            thead.appendChild(tr);
            tbl.appendChild(thead);
          }
          const tbody = el("tbody");
          if (rows.length === 0) {
            const colSpan = Math.max(cols.length, 1);
            tbody.appendChild(el("tr", null, el("td", { colspan: colSpan, className: "a2ui-table-empty", text: "No rows" })));
          }
          for (const row of rows) {
            const clickable = Boolean(comp.rowAction && sendPromptFn);
            const tr = el("tr", clickable ? { className: "a2ui-table-row-clickable", tabindex: "0", role: "button" } : {});
            if (Array.isArray(row)) {
              for (const cellVal of row) {
                tr.appendChild(el("td", { text: scalarText(resolveA2UIValue(cellVal, dataModel, scopeItem)) }));
              }
            } else if (row && typeof row === "object") {
              for (const col of cols) {
                tr.appendChild(el("td", { text: scalarText(resolveA2UIValue(row[col.key], dataModel, row)) }));
              }
            }
            if (clickable) {
              const triggerRow = () => {
                const prompt = formatA2UIActionPrompt(comp.rowAction, dataModel, row);
                if (prompt) sendPromptFn(prompt);
              };
              tr.addEventListener("click", triggerRow);
              tr.addEventListener("keydown", (ev) => {
                if (ev.key === "Enter" || ev.key === " ") {
                  ev.preventDefault();
                  triggerRow();
                }
              });
            }
            tbody.appendChild(tr);
          }
          tbl.appendChild(tbody);
          wrap.appendChild(tbl);
        });
        return wrap;
      }

      case "Button": {
        const cls = buttonClassForVariant(comp.variant);
        let resetTimer = null;
        const btn = el("button", {
          type: "button",
          className: cls,
          onclick: () => {
            if (!sendPromptFn) return;
            const prompt = formatA2UIActionPrompt(comp.action, dataModel, scopeItem) || scalarText(resolveA2UIValue(comp.label ?? comp.text, dataModel, scopeItem)).trim();
            if (prompt) {
              sendPromptFn(prompt);
              const hasEventAction = Boolean(comp.action && typeof comp.action === "object" && (comp.action.event || comp.action.context));
              if (hasEventAction && !comp.child) {
                const prevText = btn.textContent;
                btn.textContent = "Submitted ✓";
                if (resetTimer) clearTimeout(resetTimer);
                resetTimer = setTimeout(() => {
                  btn.textContent = prevText;
                  resetTimer = null;
                }, 1400);
              }
            }
          },
        });
        if (comp.child) {
          btn.appendChild(renderComponent(comp.child, scopeItem, nextVisiting));
        } else {
          registerBinding(() => {
            btn.textContent = scalarText(resolveA2UIValue(comp.label ?? comp.text ?? "Action", dataModel, scopeItem));
          });
        }
        return btn;
      }

      case "TextField": {
        const path = resolveBindingPath(comp.value);
        const label = scalarText(resolveA2UIValue(comp.label, dataModel, scopeItem));
        const variant = String(comp.variant || "shortText").toLowerCase();
        const initial = scalarText(resolveA2UIValue(comp.value, dataModel, scopeItem));
        const inputProps = {
          className: "a2ui-input",
          value: initial,
          placeholder: scalarText(resolveA2UIValue(comp.placeholder || "", dataModel, scopeItem)),
          oninput: (ev) => {
            if (path) {
              const nextVal = variant === "number" ? Number(ev.target.value) : ev.target.value;
              setA2UIPointer(dataModel, path, nextVal);
              notifyBindings();
            }
          },
        };
        const ctrl =
          variant === "longtext"
            ? el("textarea", { ...inputProps, rows: comp.rows || 3 })
            : el("input", {
                ...inputProps,
                type: variant === "number" ? "number" : variant === "obscured" ? "password" : "text",
              });
        return el(
          "label",
          { className: "a2ui-field" },
          label ? el("span", { className: "a2ui-field-label", text: label }) : null,
          ctrl,
        );
      }

      case "CheckBox": {
        const path = resolveBindingPath(comp.value);
        const label = scalarText(resolveA2UIValue(comp.label, dataModel, scopeItem));
        const checked = Boolean(resolveA2UIValue(comp.value, dataModel, scopeItem));
        const input = el("input", {
          type: "checkbox",
          checked,
          onchange: (ev) => {
            if (path) {
              setA2UIPointer(dataModel, path, Boolean(ev.target.checked));
              notifyBindings();
            }
          },
        });
        return el("label", { className: "a2ui-checkbox" }, input, el("span", { text: label }));
      }

      case "ChoicePicker": {
        const path = resolveBindingPath(comp.value);
        const label = scalarText(resolveA2UIValue(comp.label, dataModel, scopeItem));
        const multi = String(comp.variant || "").toLowerCase() === "multipleselection" || Boolean(comp.multiple);
        const opts = Array.isArray(comp.options) ? comp.options : [];
        const wrap = el("div", { className: "a2ui-field" });
        if (label) {
          wrap.appendChild(el("div", { className: "a2ui-field-label", text: label }));
        }
        const group = el("div", { className: "a2ui-choices" });
        const syncSelected = () => {
          const cur = resolveA2UIValue(comp.value, dataModel, scopeItem);
          const curArr = Array.isArray(cur) ? cur.map(String) : cur !== undefined && cur !== null ? [String(cur)] : [];
          while (group.firstChild) group.removeChild(group.firstChild);
          if (opts.length === 0) {
            group.appendChild(el("div", { className: "a2ui-empty", text: "No options" }));
            return;
          }
          for (const opt of opts) {
            const optVal = typeof opt === "string" ? opt : String(opt.value ?? opt.label ?? "");
            const optLbl = typeof opt === "string" ? opt : scalarText(resolveA2UIValue(opt.label ?? opt.value ?? "", dataModel, scopeItem));
            const selected = curArr.includes(optVal);
            group.appendChild(
              el("button", {
                type: "button",
                className: selected ? "btn btn-sm btn-primary" : "btn btn-sm",
                "aria-pressed": selected ? "true" : "false",
                text: optLbl,
                onclick: () => {
                  if (!path) return;
                  if (multi) {
                    const next = selected ? curArr.filter((v) => v !== optVal) : [...curArr, optVal];
                    setA2UIPointer(dataModel, path, next);
                  } else {
                    setA2UIPointer(dataModel, path, optVal);
                  }
                  notifyBindings();
                },
              }),
            );
          }
        };
        registerBinding(syncSelected);
        wrap.appendChild(group);
        return wrap;
      }

      case "Slider": {
        const path = resolveBindingPath(comp.value);
        const label = scalarText(resolveA2UIValue(comp.label, dataModel, scopeItem));
        const min = comp.min ?? 0;
        const max = comp.max ?? 100;
        const step = comp.step ?? 1;
        const init = resolveA2UIValue(comp.value, dataModel, scopeItem) ?? min;
        const readout = el("span", { className: "mono small", text: String(init) });
        const range = el("input", {
          type: "range",
          className: "a2ui-slider",
          min: String(min),
          max: String(max),
          step: String(step),
          value: String(init),
          oninput: (ev) => {
            const num = Number(ev.target.value);
            readout.textContent = String(num);
            if (path) {
              setA2UIPointer(dataModel, path, num);
              notifyBindings();
            }
          },
        });
        return el(
          "div",
          { className: "a2ui-field" },
          el("div", { className: "a2ui-row a2ui-justify-between" }, el("span", { className: "a2ui-field-label", text: label }), readout),
          range,
        );
      }

      case "DateTimeInput": {
        const path = resolveBindingPath(comp.value);
        const label = scalarText(resolveA2UIValue(comp.label, dataModel, scopeItem));
        const enableDate = comp.enableDate !== false;
        const enableTime = Boolean(comp.enableTime);
        const inputType = enableDate && enableTime ? "datetime-local" : enableTime ? "time" : "date";
        const initial = scalarText(resolveA2UIValue(comp.value, dataModel, scopeItem));
        const input = el("input", {
          type: inputType,
          className: "a2ui-input",
          value: initial,
          onchange: (ev) => {
            if (path) {
              setA2UIPointer(dataModel, path, ev.target.value);
              notifyBindings();
            }
          },
        });
        return el(
          "label",
          { className: "a2ui-field" },
          label ? el("span", { className: "a2ui-field-label", text: label }) : null,
          input,
        );
      }

      default:
        return el("div", { className: "small muted", text: `[Unsupported A2UI component: ${kind || "unknown"}]` });
    }
  };

  card.appendChild(renderComponent(rootID, undefined, new Set(), true));
  return card;
}
