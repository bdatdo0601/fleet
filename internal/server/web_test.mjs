import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";

import {
  buildReadReceiptPayload,
  closeModal,
  confirmDialog,
  createReceiptAckState,
  el,
  formatBytes,
  formatMessageTarget,
  isWorkerOnline,
  openModal,
  renderKanbanBoard,
  renderViewToggle,
  resolveRouteSection,
  shouldSkipAutoRefresh,
  state,
} from "./web/lib.js";
import {
  parseMarkdownBlocks,
  patchStreamingMarkdownDOM,
  renderMarkdownDOM,
  sanitizeLinkHref,
  stabilizeStreamingMarkdown,
  tokenizeInlineMarkdown,
} from "./web/chat_markdown.js";
import {
  classifyToolKind,
  loadDetailVisibility,
  renderToolStepItem,
  renderWorkTimeline,
  saveDetailVisibility,
  summarizeToolSteps,
} from "./web/chat_work.js";
import { buildMCPOAuthRedirectURI, parseMCPOAuthPaste, renderMCPOAuthCard, startMCPOAuth } from "./web/chat_oauth.js";
import {
  formatA2UIActionPrompt,
  isSafeA2UIImageURL,
  renderA2UISurface,
  resolveA2UIPointer,
  resolveA2UIValue,
  setA2UIPointer,
} from "./web/chat_a2ui.js";
import {
  channelModelStorageKey,
  classifyChatComposerKey,
  classifyStreamStatusDot,
  classifyWidgetAction,
  computeCenteredScrollTop,
  computeComposerHeight,
  formatActivityHeadline,
  formatChannelOptionLabel,
  formatElapsedSince,
  formatMessageTime,
  formatModelOverrideLabel,
  formatSandboxModeLabel,
  formatToolDuration,
  mergeChatMessages,
  nextSandboxMode,
  parseChatSub,
  reconcileMessageNodes,
  renderChat,
  renderSandboxRunCard,
  renderToolStepsDisclosure,
  renderWidgetNode,
  resolveInitialFocusedTopic,
  resolveSelectedModelForView,
  scrollMessageIntoContainer,
  setModelSelectValue,
  shouldHandleWidgetActionMessage,
} from "./web/chat.js";
import {
  formatStructuredWidgetSubmission,
  handleWidgetBridgeMessage,
  requestWidgetPromptConfirmation,
  shouldHandleWidgetBridgeMessage,
} from "./web/chat_widget_bridge.js";
import { createChatStreamController } from "./web/chat_stream.js";
import {
  SLASH_COMMANDS,
  createChatComposer,
  filterSlashCommands,
  findSlashTrigger,
  isSlashRevoke,
  parseSlashGrant,
} from "./web/chat_composer.js";
import { buildMessageBubble, messageDOMKey, messageRenderKey, renderApprovalCard } from "./web/chat_messages.js";
import { renderDevices } from "./web/devices.js";
import { renderOverview } from "./web/overview.js";
import { renderUsageCard } from "./web/usage.js";
import { renderSystem } from "./web/system.js";
import { renderSlacker } from "./web/slacker.js";
import {
  CHAT_DRAWER_OPEN_STORAGE_KEY,
  CHAT_DRAWER_TAB_STORAGE_KEY,
  TOPIC_COLOR_PALETTE,
  applyTopicTone,
  canMergeTopics,
  collectDrawerChannelChips,
  createTopicsDrawer,
  filterTopicsForAutocomplete,
  findTopicTrigger,
  formatTopicStatusText,
  loadChatDrawerPrefs,
  loadTopicToneOverride,
  mergeChannelTopicsSnapshot,
  parseSlashMerge,
  resolveTopicTone,
  saveChatDrawerOpen,
  saveChatDrawerTab,
  saveTopicToneOverride,
  sortTopicsForDrawer,
  topicToneIndex,
} from "./web/chat_topics.js";
import {
  QUICK_SPAWN_DEVICE_STORAGE_KEY,
  QUICK_SPAWN_REPO_MAP_STORAGE_KEY,
  buildQuickSpawnRepos,
  buildRexPocketHref,
  createSessionsDrawerPane,
  detectClientPlatform,
  filterDrawerSessions,
  formatAskInChatPrompt,
  formatFollowUpHint,
  resolveSessionDeepLink,
  sanitizeExternalHref,
  summarizeDrawerBadge,
} from "./web/chat_sessions.js";
import {
  classifyWorkspaceFile,
  collectWorkspaceTopics,
  filterWorkspaceItems,
  formatWorkspaceSourceLabel,
  groupWorkspaceByTopic,
  isTextPreviewableFile,
} from "./web/chat_workspace.js";
import {
  buildCronFromPreset,
  createSchedulesDrawerPane,
  describeCronExpr,
  filterScheduleItems,
  formatAskAboutJobPrompt,
  formatFutureRelTime,
  formatNextRun,
  normalizeScheduleItems,
  openTimerModal,
} from "./web/chat_schedules.js";
import {
  buildClientContextPayload,
  clearCachedLocation,
  formatLocationButtonState,
  isGeolocationAvailable,
  loadCachedLocation,
  loadLocationOptIn,
  quantizeClientLocation,
  roundCoord,
  saveCachedLocation,
  saveLocationOptIn,
  shortLocationLabel,
} from "./web/chat_location.js";
import { renderPermissionsContent } from "./web/chat_permissions.js";
import { openAssistantSettingsModal } from "./web/chat_settings.js";
import { bucketAgentSessions, formatLiveProgressSummary, sessionCaps } from "./web/agents.js";
import {
  buildApprovalCardActions,
  canRemoteApproveAgent,
  filterAttentionFeed,
  formatAttentionStateBadge,
  formatSessionLatestText,
  groupAttentionItems,
  openInboxModal,
  renderInbox,
} from "./web/inbox.js";
import {
  formatNotifyJobLifetime,
  formatNotifyJobMode,
  openCreateNotifyJobModal,
  partitionNotifyJobs,
  renderNotifyJobsSection,
} from "./web/notify_jobs.js";
import { bucketProposals } from "./web/memory.js";
import { renderSkills, renderVaultFileEditor } from "./web/skills.js";

function createMockDOM() {
  class FakeClassList {
    constructor(node) {
      this._node = node;
      this._set = new Set();
    }
    _syncFrom(cls) {
      this._set = new Set(String(cls || "").split(/\s+/).filter(Boolean));
    }
    add(...tokens) {
      for (const t of tokens) this._set.add(t);
    }
    remove(...tokens) {
      for (const t of tokens) this._set.delete(t);
    }
    toggle(t, force) {
      if (force === true) {
        this._set.add(t);
        return true;
      }
      if (force === false) {
        this._set.delete(t);
        return false;
      }
      if (this._set.has(t)) {
        this._set.delete(t);
        return false;
      }
      this._set.add(t);
      return true;
    }
    contains(t) {
      return this._set.has(t);
    }
    toString() {
      return [...this._set].join(" ");
    }
  }

  class FakeNode {
    constructor(nodeType, tagName = "") {
      this.nodeType = nodeType;
      this.tagName = tagName;
      this.children = [];
      this.parentNode = null;
      this.attributes = new Map();
      this.style = {};
      this.dataset = {};
      this.listeners = new Map();
      this.classList = new FakeClassList(this);
      this._text = "";
      this.value = "";
      this.checked = false;
      this.disabled = false;
      this.focusCalls = 0;
      this.isConnected = true;
    }
    set className(val) {
      this.classList._syncFrom(val);
    }
    get className() {
      return this.classList.toString();
    }
    set textContent(val) {
      this._text = String(val ?? "");
      this.children = [];
    }
    get textContent() {
      if (this.children.length === 0) return this._text;
      return this.children.map((c) => c.textContent).join("");
    }
    get firstChild() {
      return this.children[0] || null;
    }
    appendChild(child) {
      if (child.nodeType === 11) {
        for (const nested of [...child.children]) {
          this.appendChild(nested);
        }
        child.children = [];
        return child;
      }
      if (child.parentNode) {
        child.parentNode.removeChild(child);
      }
      child.parentNode = this;
      this.children.push(child);
      return child;
    }
    append(...nodes) {
      for (const n of nodes) this.appendChild(n);
    }
    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) {
        this.children.splice(idx, 1);
        child.parentNode = null;
      }
      return child;
    }
    insertBefore(child, refNode) {
      if (child.parentNode) {
        child.parentNode.removeChild(child);
      }
      child.parentNode = this;
      if (!refNode) {
        this.children.push(child);
      } else {
        const idx = this.children.indexOf(refNode);
        if (idx >= 0) {
          this.children.splice(idx, 0, child);
        } else {
          this.children.push(child);
        }
      }
      return child;
    }
    replaceChild(newChild, oldChild) {
      if (newChild === oldChild) {
        return oldChild;
      }
      if (newChild.parentNode) {
        newChild.parentNode.removeChild(newChild);
      }
      const idx = this.children.indexOf(oldChild);
      if (idx >= 0) {
        oldChild.parentNode = null;
        newChild.parentNode = this;
        this.children[idx] = newChild;
      }
      return oldChild;
    }
    remove() {
      if (this.parentNode) {
        this.parentNode.removeChild(this);
      }
    }
    setAttribute(k, v) {
      this.attributes.set(k, String(v));
      if (k === "id") {
        doc._byId.set(String(v), this);
      } else if (k === "checked") {
        this.checked = true;
      }
    }
    getAttribute(k) {
      return this.attributes.has(k) ? this.attributes.get(k) : null;
    }
    removeAttribute(k) {
      this.attributes.delete(k);
    }
    hasAttribute(k) {
      return this.attributes.has(k);
    }
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    click() {
      for (const fn of this.listeners.get("click") || []) {
        fn({ currentTarget: this, target: this, stopPropagation() {}, preventDefault() {} });
      }
    }
    focus() {
      this.focusCalls++;
      doc.activeElement = this;
    }
    _matches(part) {
      const p = String(part || "").trim();
      if (!p || this.nodeType !== 1) return false;
      let rest = p;
      const attrMatch = rest.match(/\[([^\]=]+)(?:="([^"]*)")?\]$/);
      let attrName = "";
      let attrVal = null;
      if (attrMatch) {
        attrName = attrMatch[1].trim();
        attrVal = attrMatch[2] !== undefined ? attrMatch[2] : null;
        rest = rest.slice(0, attrMatch.index);
      }
      const clsParts = rest.split(".");
      const tagPart = clsParts[0];
      if (tagPart && tagPart !== "*" && this.tagName !== tagPart.toUpperCase()) {
        return false;
      }
      for (let i = 1; i < clsParts.length; i++) {
        const cls = clsParts[i];
        if (cls && (!this.classList || !this.classList.contains(cls))) {
          return false;
        }
      }
      if (attrName) {
        const camel = attrName.replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        const has = this.attributes.has(attrName) || (attrName.startsWith("data-") && this.dataset && camel in this.dataset);
        if (!has) return false;
        if (attrVal !== null) {
          const cur = this.attributes.has(attrName) ? this.attributes.get(attrName) : String(this.dataset[camel]);
          if (cur !== attrVal) return false;
        }
      }
      return true;
    }
    querySelector(sel) {
      if (sel && !sel.includes(" ") && !sel.includes(":")) {
        return this.querySelectorAll(sel)[0] || null;
      }
      if (sel && sel.startsWith(".")) {
        const cls = sel.slice(1);
        const queue = [...this.children];
        while (queue.length > 0) {
          const cur = queue.shift();
          if (cur.classList && cur.classList.contains(cls)) {
            return cur;
          }
          queue.push(...cur.children);
        }
        return null;
      }
      // Minimal support for openModal focusTarget lookup.
      if (sel.includes("button")) {
        const queue = [...this.children];
        while (queue.length > 0) {
          const cur = queue.shift();
          if (cur.tagName && ["INPUT", "TEXTAREA", "SELECT", "BUTTON"].includes(cur.tagName) && !cur.disabled) {
            return cur;
          }
          queue.push(...cur.children);
        }
      }
      return null;
    }
    querySelectorAll(sel) {
      const parts = String(sel || "").split(",").map((s) => s.trim()).filter(Boolean);
      if (parts.length === 0) return [];
      const out = [];
      const queue = [...this.children];
      while (queue.length > 0) {
        const cur = queue.shift();
        if (parts.some((part) => cur._matches && cur._matches(part))) {
          out.push(cur);
        }
        if (cur.children && cur.children.length > 0) {
          queue.unshift(...cur.children);
        }
      }
      return out;
    }
  }

  const doc = {
    _byId: new Map(),
    activeElement: null,
    createElement(tag) {
      return new FakeNode(1, tag.toUpperCase());
    },
    createElementNS(_ns, tag) {
      return this.createElement(tag);
    },
    createTextNode(text) {
      const n = new FakeNode(3);
      n.textContent = text;
      return n;
    },
    createDocumentFragment() {
      return new FakeNode(11);
    },
    getElementById(id) {
      return this._byId.get(id) || null;
    },
  };

  return { doc, FakeNode };
}

async function withMockDOM(fn) {
  const prevDoc = globalThis.document;
  const prevNode = globalThis.Node;
  const prevHTMLElement = globalThis.HTMLElement;
  const prevRAF = globalThis.requestAnimationFrame;
  const { doc, FakeNode } = createMockDOM();
  globalThis.document = doc;
  globalThis.Node = FakeNode;
  globalThis.HTMLElement = FakeNode;
  globalThis.requestAnimationFrame = (cb) => cb();
  try {
    return await fn(doc, FakeNode);
  } finally {
    globalThis.document = prevDoc;
    globalThis.Node = prevNode;
    globalThis.HTMLElement = prevHTMLElement;
    globalThis.requestAnimationFrame = prevRAF;
  }
}

test("sanitizeLinkHref allows safe schemes and #fragments, blocks dangerous schemes", () => {
  assert.equal(sanitizeLinkHref("https://example.com/path?a=1#b"), "https://example.com/path?a=1#b");
  assert.equal(sanitizeLinkHref("http://127.0.0.1:8080/ok"), "http://127.0.0.1:8080/ok");
  assert.equal(sanitizeLinkHref("<https://example.com>"), "https://example.com");
  assert.equal(sanitizeLinkHref("#memory/proposals"), "#memory/proposals");
  assert.equal(sanitizeLinkHref("/v1/assistant/files/1"), "/v1/assistant/files/1");
  assert.equal(sanitizeLinkHref("mailto:ops@example.com"), "mailto:ops@example.com");

  assert.equal(sanitizeLinkHref("javascript:alert(1)"), "");
  assert.equal(sanitizeLinkHref("JAVASCRIPT:alert(1)"), "");
  assert.equal(sanitizeLinkHref("data:text/html,<script>alert(1)</script>"), "");
  assert.equal(sanitizeLinkHref("vbscript:msgbox(1)"), "");
  assert.equal(sanitizeLinkHref("//evil.example.com/path"), "");
  assert.equal(sanitizeLinkHref("/\\evil.example.com"), "");
  assert.equal(sanitizeLinkHref("https://"), "");
  assert.equal(sanitizeLinkHref(""), "");
});

function walkNodes(node, predicate, out = []) {
  if (predicate(node)) {
    out.push(node);
  }
  for (const c of node.children || []) {
    walkNodes(c, predicate, out);
  }
  return out;
}

test("tokenizeInlineMarkdown and parseMarkdownBlocks render safely", async () => {
  const tokens = tokenizeInlineMarkdown("See `code` and **bold** and [ok](https://example.com) and [bad](javascript:evil)");
  assert.deepEqual(tokens, [
    { type: "text", text: "See " },
    { type: "code", text: "code" },
    { type: "text", text: " and " },
    { type: "strong", children: [{ type: "text", text: "bold" }] },
    { type: "text", text: " and " },
    { type: "link", href: "https://example.com", title: "", children: [{ type: "text", text: "ok" }] },
    { type: "text", text: " and [bad](javascript:evil)" },
  ]);

  const blocks = parseMarkdownBlocks("# Title\n\n- one\n- two\n\n```js\nconst x = 1;\n```");
  assert.deepEqual(blocks, [
    { type: "heading", level: 1, children: [{ type: "text", text: "Title" }] },
    {
      type: "list",
      ordered: false,
      start: 1,
      items: [
        { checked: null, inline: [{ type: "text", text: "one" }], blocks: [] },
        { checked: null, inline: [{ type: "text", text: "two" }], blocks: [] },
      ],
    },
    { type: "code", lang: "js", code: "const x = 1;" },
  ]);

  await withMockDOM(() => {
    const dom = renderMarkdownDOM("Click [safe](#agents) or [xss](javascript:evil)");
    const links = walkNodes(dom, (n) => n.tagName === "A");
    assert.equal(links.length, 1);
    assert.equal(links[0].getAttribute("href"), "#agents");
    assert.equal(links[0].getAttribute("target"), null);
  });
});

test("bare URLs and angle-bracket autolinks highlight with punctuation trimming", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM(
      "Check https://example.com/docs?q=1, (also http://foo.bar/a_(b)), www.github.com/org/repo! And <https://fleet.dev/guide> or <ops@fleet.dev>.",
    );
    const links = walkNodes(dom, (n) => n.tagName === "A");
    assert.deepEqual(
      links.map((a) => ({ href: a.getAttribute("href"), text: a.textContent, cls: a.className })),
      [
        { href: "https://example.com/docs?q=1", text: "https://example.com/docs?q=1", cls: "chat-link" },
        { href: "http://foo.bar/a_(b)", text: "http://foo.bar/a_(b)", cls: "chat-link" },
        { href: "https://www.github.com/org/repo", text: "www.github.com/org/repo", cls: "chat-link" },
        { href: "https://fleet.dev/guide", text: "https://fleet.dev/guide", cls: "chat-link" },
        { href: "mailto:ops@fleet.dev", text: "ops@fleet.dev", cls: "chat-link" },
      ],
    );
    for (const a of links) {
      assert.equal(a.getAttribute("target"), "_blank");
      assert.equal(a.getAttribute("rel"), "noopener noreferrer");
    }
  });
});

test("URLs inside inline code and fenced code blocks are NOT autolinked", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM("Use `https://code.example.com`.\n\n```\nhttps://fenced.example.com\n```");
    assert.equal(walkNodes(dom, (n) => n.tagName === "A").length, 0);
    const codes = walkNodes(dom, (n) => n.tagName === "CODE");
    assert.equal(codes.length, 2);
    assert.equal(codes[0].textContent, "https://code.example.com");
    assert.equal(codes[1].textContent, "https://fenced.example.com");
  });
});

test("headings, lists, and paragraphs without blank lines render properly", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM(
      [
        "# Title One",
        "### Subheading ###",
        "Intro paragraph",
        "- first item",
        "- second item",
        "1. ordered one",
        "2. ordered two",
        "###### Tiny heading",
      ].join("\n"),
    );
    const headings = walkNodes(dom, (n) => /^H[1-6]$/.test(n.tagName || ""));
    assert.deepEqual(
      headings.map((h) => [h.tagName, h.textContent]),
      [
        ["H1", "Title One"],
        ["H3", "Subheading"],
        ["H6", "Tiny heading"],
      ],
    );
    const uls = walkNodes(dom, (n) => n.tagName === "UL");
    const ols = walkNodes(dom, (n) => n.tagName === "OL");
    assert.equal(uls.length, 1);
    assert.equal(ols.length, 1);
    assert.equal(uls[0].children.length, 2);
    assert.equal(ols[0].children.length, 2);
  });
});

test("ordered list start attribute, nested lists, and task lists render properly", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM(
      [
        "3. Start at three",
        "   - Nested bullet",
        "   - [x] Done subtask",
        "4) Paren delimiter",
        "- [ ] Pending task",
      ].join("\n"),
    );
    const ols = walkNodes(dom, (n) => n.tagName === "OL");
    assert.equal(ols.length, 2);
    assert.equal(ols[0].getAttribute("start"), "3");
    assert.equal(ols[1].getAttribute("start"), "4");
    const checks = walkNodes(dom, (n) => n.tagName === "INPUT");
    assert.equal(checks.length, 2);
    assert.equal(checks[0].checked, true);
    assert.equal(checks[1].checked, false);
  });
});

test("blockquotes, horizontal rules, and GFM tables with alignment classes render properly", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM(
      [
        "> Quoted **bold**",
        "> > Nested quote",
        "",
        "---",
        "",
        "| Name | Count | Note |",
        "| :--- | :---: | ---: |",
        "| `a\\|b` | 42 | https://example.com |",
      ].join("\n"),
    );
    assert.equal(walkNodes(dom, (n) => n.tagName === "BLOCKQUOTE").length, 2);
    assert.equal(walkNodes(dom, (n) => n.tagName === "HR").length, 1);
    const table = walkNodes(dom, (n) => n.tagName === "TABLE")[0];
    assert.ok(table);
    const ths = walkNodes(table, (n) => n.tagName === "TH");
    assert.deepEqual(
      ths.map((th) => th.className),
      ["chat-align-left", "chat-align-center", "chat-align-right"],
    );
    const tds = walkNodes(table, (n) => n.tagName === "TD");
    assert.equal(tds[0].textContent, "a|b");
    assert.equal(tds[1].textContent, "42");
    const tdLink = walkNodes(tds[2], (n) => n.tagName === "A")[0];
    assert.equal(tdLink.getAttribute("href"), "https://example.com");
  });
});

test("inline emphasis, intraword underscores, nested formatting, escapes, and multi-backtick code", async () => {
  await withMockDOM(() => {
    const input =
      "***both*** **bold** *italic* _under_ __strong__ ~~gone~~ snake_case_name foo__bar__baz 2 * 3 * 4 ``a `b` c`` **[go](https://x.test/a_(b))** \\*lit\\*";
    const dom = renderMarkdownDOM(input);
    assert.equal(walkNodes(dom, (n) => n.tagName === "STRONG").length, 4);
    assert.equal(walkNodes(dom, (n) => n.tagName === "EM").length, 3);
    const dels = walkNodes(dom, (n) => n.tagName === "DEL");
    assert.equal(dels.length, 1);
    assert.equal(dels[0].textContent, "gone");
    const codes = walkNodes(dom, (n) => n.tagName === "CODE");
    assert.equal(codes[0].textContent, "a `b` c");
    const links = walkNodes(dom, (n) => n.tagName === "A");
    assert.equal(links[0].getAttribute("href"), "https://x.test/a_(b)");
    assert.ok(dom.textContent.includes("snake_case_name foo__bar__baz 2 * 3 * 4"));
    assert.ok(dom.textContent.includes("*lit*"));
  });
});

test("fenced code blocks support tilde, 4-backtick, unclosed streaming fences, and copy header", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM("````markdown\n```js\nconst x = 1;\n```\n````\n\n~~~python\nprint('streaming')\n");
    const wraps = walkNodes(dom, (n) => n.className === "chat-code-wrap");
    assert.equal(wraps.length, 2);
    const langs = walkNodes(dom, (n) => n.className === "chat-code-lang");
    assert.deepEqual(
      langs.map((l) => l.textContent),
      ["markdown", "python"],
    );
    const blocks = walkNodes(dom, (n) => n.tagName === "PRE");
    assert.equal(blocks[0].textContent, "```js\nconst x = 1;\n```");
    assert.equal(blocks[1].textContent, "print('streaming')\n");
  });
});

test("CSP safety and CRLF handling in chat markdown", async () => {
  await withMockDOM(() => {
    const dom = renderMarkdownDOM(
      "[bad](javascript:alert(1)) ![ext](https://cdn.example.com/pic.png) ![local](/assets/icon-192.png)\r\nLine 2",
    );
    const styled = walkNodes(dom, (n) => n.tagName && n.getAttribute("style") !== null);
    assert.equal(styled.length, 0);

    const imgs = walkNodes(dom, (n) => n.tagName === "IMG");
    assert.equal(imgs.length, 1);
    assert.equal(imgs[0].getAttribute("src"), "/assets/icon-192.png");

    const links = walkNodes(dom, (n) => n.tagName === "A");
    assert.equal(links.length, 1);
    assert.equal(links[0].getAttribute("href"), "https://cdn.example.com/pic.png");
    assert.equal(links[0].textContent, "ext");
    assert.ok(dom.textContent.includes("[bad](javascript:alert(1))"));
    assert.equal(walkNodes(dom, (n) => n.tagName === "BR").length, 1);
  });
});

test("el() applies plain-object style via CSSOM and never sets inline style attribute", async () => {
  await withMockDOM(() => {
    const bar = el("div", { className: "usage-bar-fill", style: { width: "42%", opacity: "0.9" } });
    assert.equal(bar.style.width, "42%");
    assert.equal(bar.style.opacity, "0.9");
    assert.equal(bar.getAttribute("style"), null);

    const ignoredStrStyle = el("div", { style: "display:none" });
    assert.equal(ignoredStrStyle.getAttribute("style"), null);
  });
});

test("formatBytes, formatMessageTarget, and isWorkerOnline behave consistently", () => {
  assert.equal(formatBytes(0), "0 B");
  assert.equal(formatBytes(512), "512 B");
  assert.equal(formatBytes(1536), "1.5 KB");
  assert.equal(formatBytes(2 * 1024 * 1024), "2.00 MB");

  assert.equal(formatMessageTarget({ to_session: "s1" }), "s1");
  assert.equal(formatMessageTarget({ to_device: "lighthouse" }), "device:lighthouse");
  assert.equal(formatMessageTarget({ to_repo: "fleet" }), "repo:fleet");
  assert.equal(formatMessageTarget({}), "all");

  const now = Date.parse("2026-11-28T12:00:00Z");
  const runtimes = [
    { role: "worker:lighthouse", connected: true, last_poll_at: "2026-11-28T11:59:10Z" },
    { role: "worker:old", connected: true, last_poll_at: "2026-11-28T11:55:00Z" },
    { role: "worker:off", connected: false, last_poll_at: "2026-11-28T11:59:50Z" },
  ];
  assert.equal(isWorkerOnline(runtimes, "lighthouse", now), true);
  assert.equal(isWorkerOnline(runtimes, "old", now), false);
  assert.equal(isWorkerOnline(runtimes, "off", now), false);
  assert.equal(isWorkerOnline(runtimes, "missing", now), false);

  const workers = [
    { device: "laptop", online: true, connected: true, last_poll_at: "2026-11-28T11:59:20Z" },
    { device: "workstation2", online: false, connected: false, last_poll_at: "2026-11-28T11:50:00Z" },
  ];
  assert.equal(isWorkerOnline(workers, "laptop", now), true);
  assert.equal(isWorkerOnline(workers, "workstation2", now), false);
});

test("parseMCPOAuthPaste and buildMCPOAuthRedirectURI handle URLs, errors, and codes", () => {
  assert.deepEqual(parseMCPOAuthPaste(""), { code: "" });
  assert.deepEqual(parseMCPOAuthPaste("4/0AfJohX..."), { code: "4/0AfJohX..." });
  assert.deepEqual(
    parseMCPOAuthPaste("http://127.0.0.1:8765/oauth2callback?code=abc123&state=st9"),
    { code: "abc123", state: "st9" },
  );
  assert.deepEqual(
    parseMCPOAuthPaste("https://fleet.example.com/v1/assistant/mcp/oauth/callback?error=access_denied&error_description=User%20cancelled"),
    { error: "User cancelled" },
  );

  assert.equal(
    buildMCPOAuthRedirectURI({ protocol: "https:", hostname: "fleet.example.com", origin: "https://fleet.example.com" }),
    "https://fleet.example.com/v1/assistant/mcp/oauth/callback",
  );
  assert.equal(
    buildMCPOAuthRedirectURI({ protocol: "http:", hostname: "localhost", origin: "http://localhost:7443" }),
    "http://localhost:7443/v1/assistant/mcp/oauth/callback",
  );
  assert.equal(
    buildMCPOAuthRedirectURI({ protocol: "http:", hostname: "10.213.0.1", origin: "http://10.213.0.1:7443" }),
    "http://127.0.0.1:8765/oauth2callback",
  );
  assert.equal(
    buildMCPOAuthRedirectURI({ explicitRedirectURI: "https://custom.example/cb", protocol: "http:", hostname: "10.213.0.1" }),
    "https://custom.example/cb",
  );
  assert.equal(
    buildMCPOAuthRedirectURI({ mode: "loopback", protocol: "https:", hostname: "fleet.example.com", origin: "https://fleet.example.com" }),
    "http://127.0.0.1:8765/oauth2callback",
  );
  assert.equal(
    buildMCPOAuthRedirectURI({ mode: "web", protocol: "http:", hostname: "10.213.0.1", origin: "http://10.213.0.1:7443" }),
    "http://10.213.0.1:7443/v1/assistant/mcp/oauth/callback",
  );
});

test("startMCPOAuth opens popup synchronously, clears opener, and reports popupBlocked", async () => {
  const prevWin = globalThis.window;
  const prevFetch = globalThis.fetch;
  try {
    let openedPopup = null;
    globalThis.window = {
      location: { protocol: "https:", hostname: "fleet.example.com", origin: "https://fleet.example.com" },
      open(url, target) {
        assert.equal(url, "");
        assert.equal(target, "_blank");
        openedPopup = {
          closed: false,
          opener: globalThis.window,
          location: {
            href: "",
            replace(next) {
              this.href = next;
            },
          },
          close() {
            this.closed = true;
          },
        };
        return openedPopup;
      },
    };
    globalThis.fetch = async (path) => {
      assert.equal(path, "/v1/assistant/mcp/gcal/oauth/start");
      assert.ok(openedPopup, "popup should open synchronously before await fetch finishes");
      return {
        ok: true,
        status: 200,
        statusText: "OK",
        text: async () => JSON.stringify({ authorize_url: "https://accounts.google.com/o/oauth2/v2/auth?state=st1", state: "st1" }),
      };
    };

    const res = await startMCPOAuth("gcal");
    assert.equal(res.popupBlocked, false);
    assert.equal(res.redirectURI, "https://fleet.example.com/v1/assistant/mcp/oauth/callback");
    assert.equal(openedPopup.opener, null);
    assert.equal(openedPopup.location.href, "https://accounts.google.com/o/oauth2/v2/auth?state=st1");

    // When popup is blocked (window.open returns null), startMCPOAuth sets popupBlocked: true.
    globalThis.window.open = () => null;
    const blockedRes = await startMCPOAuth("gcal", { mode: "loopback" });
    assert.equal(blockedRes.popupBlocked, true);
    assert.equal(blockedRes.redirectURI, "http://127.0.0.1:8765/oauth2callback");

    // On API error, synchronously opened blank popup is closed.
    let closedPopup = null;
    globalThis.window.open = () => {
      closedPopup = { closed: false, location: { href: "" }, close() { this.closed = true; } };
      return closedPopup;
    };
    globalThis.fetch = async () => ({
      ok: false,
      status: 400,
      statusText: "Bad Request",
      text: async () => JSON.stringify({ error: "bad config" }),
    });
    await assert.rejects(() => startMCPOAuth("gcal"), /bad config/);
    assert.equal(closedPopup.closed, true);
  } finally {
    globalThis.window = prevWin;
    globalThis.fetch = prevFetch;
  }
});

test("renderMCPOAuthCard accepts data.name alias and updates redirect URI on mode switch", async () => {
  await withMockDOM(async () => {
    const prevWin = globalThis.window;
    const prevFetch = globalThis.fetch;
    try {
      globalThis.window = {
        location: { protocol: "https:", hostname: "fleet.example.com", origin: "https://fleet.example.com" },
      };
      globalThis.fetch = undefined;

      const card = el("div", { className: "gen-native-card" });
      renderMCPOAuthCard(card, { name: "gworkspace", provider: "google", scopes: ["https://www.googleapis.com/auth/gmail.readonly"] });
      assert.equal(card.dataset.mcpOauthServer, "gworkspace");
      assert.ok(card.textContent.includes("Redirect URI: https://fleet.example.com/v1/assistant/mcp/oauth/callback"));

      const findTag = (node, tag) => {
        if (node.tagName === tag) return node;
        for (const c of node.children || []) {
          const hit = findTag(c, tag);
          if (hit) return hit;
        }
        return null;
      };
      const sel = findTag(card, "SELECT");
      assert.ok(sel, "expected redirect mode select on HTTPS origin");
      sel.value = "loopback";
      for (const fn of sel.listeners.get("change") || []) {
        fn({ target: sel });
      }
      assert.ok(card.textContent.includes("Redirect URI: http://127.0.0.1:8765/oauth2callback"));
    } finally {
      globalThis.window = prevWin;
      globalThis.fetch = prevFetch;
    }
  });
});

test("classifyWidgetAction blocks privileged directives and flags slash commands for confirmation", () => {
  assert.deepEqual(classifyWidgetAction(""), { kind: "empty" });
  assert.deepEqual(classifyWidgetAction("Check calendar"), { kind: "allow", action: "Check calendar" });
  assert.equal(classifyWidgetAction("/autoapprove delete everything").kind, "block");
  assert.equal(classifyWidgetAction("/auto-approve delete everything").kind, "block");
  assert.equal(classifyWidgetAction("/sol /autoapprove run rm").kind, "block");
  assert.equal(classifyWidgetAction("/sol /auto-approve run rm").kind, "block");
  assert.equal(classifyWidgetAction("/YOLO do stuff").kind, "block");
  assert.deepEqual(classifyWidgetAction("/sol analyze repo"), { kind: "confirm", action: "/sol analyze repo" });
  assert.deepEqual(classifyWidgetAction("/new"), { kind: "confirm", action: "/new" });

  assert.equal(shouldHandleWidgetActionMessage({ origin: "null", data: { type: "fleet-widget-action", action: "hi" } }), true);
  assert.equal(shouldHandleWidgetActionMessage({ origin: "https://evil.example", data: { type: "fleet-widget-action", action: "hi" } }), false);
  assert.equal(shouldHandleWidgetActionMessage({ origin: "http://127.0.0.1:7443", data: { type: "fleet-widget-action", action: "hi" } }), false);
});

test("closeModal guards lastFocusedEl.focus() when stacked parent modal is restored", async () => {
  await withMockDOM(async (doc) => {
    state.modalOpen = false;

    const backdrop = el("div", { id: "modal-backdrop", className: "hidden" });
    const titleEl = el("h2", { id: "modal-title" });
    const bodyEl = el("div", { id: "modal-body" });
    const closeBtn = el("button", { id: "modal-close", type: "button", text: "Close" });
    doc._byId.set("modal-backdrop", backdrop);
    doc._byId.set("modal-title", titleEl);
    doc._byId.set("modal-body", bodyEl);
    doc._byId.set("modal-close", closeBtn);

    const triggerBtn = el("button", { type: "button", text: "Open Parent" });
    triggerBtn.focus();
    const initialFocusCalls = triggerBtn.focusCalls;

    const parentContent = el("div", null, el("input", { type: "text", value: "draft" }));
    openModal("Parent Modal", parentContent);
    assert.equal(state.modalOpen, true);

    // Open confirmDialog stacked on top of Parent Modal.
    const confirmPromise = confirmDialog("Confirm Action", "Proceed?", "Yes", true);
    assert.equal(state.modalOpen, true);
    assert.equal(titleEl.textContent, "Confirm Action");

    // Closing the modal while confirmDialog is stacked restores Parent Modal and keeps state.modalOpen === true.
    closeModal();
    const confirmed = await confirmPromise;
    assert.equal(confirmed, false);
    assert.equal(state.modalOpen, true);
    assert.equal(titleEl.textContent, "Parent Modal");
    // Must NOT have restored focus back to triggerBtn while parent modal is still open!
    assert.equal(triggerBtn.focusCalls, initialFocusCalls);

    // Now closing the parent modal should restore focus to triggerBtn once.
    closeModal();
    assert.equal(state.modalOpen, false);
    assert.equal(triggerBtn.focusCalls, initialFocusCalls + 1);
  });
});

test("openModal wide flag survives stacked confirmDialog and clears on final close", async () => {
  await withMockDOM(async (doc) => {
    state.modalOpen = false;
    const backdrop = el("div", { id: "modal-backdrop", className: "hidden" });
    const modalBox = el("div", { className: "modal" });
    const titleEl = el("h2", { id: "modal-title" });
    const bodyEl = el("div", { id: "modal-body" });
    const closeBtn = el("button", { id: "modal-close", type: "button", text: "Close" });
    modalBox.append(titleEl, bodyEl, closeBtn);
    backdrop.appendChild(modalBox);
    doc._byId.set("modal-backdrop", backdrop);
    doc._byId.set("modal-title", titleEl);
    doc._byId.set("modal-body", bodyEl);
    doc._byId.set("modal-close", closeBtn);

    openModal("Wide Settings", el("div", { text: "wide" }), { wide: true });
    assert.equal(modalBox.classList.contains("modal-wide"), true);

    const p = confirmDialog("Confirm", "Proceed?", "Yes", false);
    closeModal();
    assert.equal(await p, false);
    assert.equal(state.modalOpen, true);
    assert.equal(modalBox.classList.contains("modal-wide"), true);

    closeModal();
    assert.equal(state.modalOpen, false);
    assert.equal(modalBox.classList.contains("modal-wide"), false);
  });
});

test("renderKanbanBoard and renderViewToggle render columns, counts, empty states, and cards", async () => {
  await withMockDOM(() => {
    const board = renderKanbanBoard([
      {
        id: "waiting",
        title: "Needs Attention",
        variant: "warn",
        highlight: true,
        items: [{ name: "a1" }, { name: "a2" }],
        renderCard: (it) => el("div", { className: "kanban-card", text: it.name }),
      },
      {
        id: "idle",
        title: "Idle",
        variant: "ok",
        items: [],
        emptyText: "No idle sessions",
        renderCard: () => null,
      },
    ]);
    const cols = walkNodes(board, (n) => n.classList && n.classList.contains("kanban-col"));
    assert.equal(cols.length, 2);
    assert.equal(cols[0].classList.contains("kanban-col-highlight"), true);
    assert.equal(cols[0].dataset.column, "waiting");
    assert.ok(cols[0].textContent.includes("Needs Attention"));
    assert.ok(cols[0].textContent.includes("2"));
    assert.ok(cols[0].textContent.includes("a1"));
    assert.ok(cols[1].textContent.includes("No idle sessions"));

    let chosen = "";
    const toggle = renderViewToggle("board", (next) => {
      chosen = next;
    });
    const btns = walkNodes(toggle, (n) => n.tagName === "BUTTON");
    assert.equal(btns.length, 2);
    assert.equal(btns[0].getAttribute("aria-pressed"), "true");
    assert.equal(btns[1].getAttribute("aria-pressed"), "false");
    btns[1].click();
    assert.equal(chosen, "list");
  });
});

test("bucketAgentSessions and bucketProposals group items accurately", () => {
  const sessions = bucketAgentSessions([
    { session_id: "s1", live: true, state: "waiting_permission", waiting_seconds: 12 },
    { session_id: "s2", live: true, state: "waiting_question", waiting_seconds: 90 },
    { session_id: "s3", live: true, state: "working" },
    { session_id: "s3b", live: true, state: "waiting_process", waiting_seconds: 15 },
    { session_id: "s3c", live: true, state: "waiting_process", waiting_seconds: 60 },
    { session_id: "s4", live: true, state: "idle" },
    { session_id: "s5", live: false, state: "idle" },
    { session_id: "s6", live: true, state: "closed" },
  ]);
  assert.deepEqual(sessions.waiting.map((s) => s.session_id), ["s2", "s1"]);
  assert.deepEqual(sessions.working.map((s) => s.session_id), ["s3"]);
  assert.deepEqual(sessions.waitingProcess.map((s) => s.session_id), ["s3c", "s3b"]);
  assert.deepEqual(sessions.idle.map((s) => s.session_id), ["s4"]);
  assert.deepEqual(sessions.stale.map((s) => s.session_id), ["s5", "s6"]);

  const props = bucketProposals([
    { id: 1, status: "pending" },
    { id: 2, status: "approved" },
    { id: 3, status: "rejected" },
    { id: 4, status: "pending" },
  ]);
  assert.deepEqual(props.pending.map((p) => p.id), [1, 4]);
  assert.deepEqual(props.approved.map((p) => p.id), [2]);
  assert.deepEqual(props.rejected.map((p) => p.id), [3]);
});

test("openAssistantSettingsModal renders 6 tabs, collapses disabled features, dedupes base URL, validates JSON, and reloads timers in-place", async () => {
  await withMockDOM(async (doc) => {
    const prevFetch = globalThis.fetch;
    try {
      state.modalOpen = false;
      const backdrop = el("div", { id: "modal-backdrop", className: "hidden" });
      const modalBox = el("div", { className: "modal" });
      const titleEl = el("h2", { id: "modal-title" });
      const bodyEl = el("div", { id: "modal-body" });
      const closeBtn = el("button", { id: "modal-close", type: "button", text: "Close" });
      modalBox.append(titleEl, bodyEl, closeBtn);
      backdrop.appendChild(modalBox);
      doc._byId.set("modal-backdrop", backdrop);
      doc._byId.set("modal-title", titleEl);
      doc._byId.set("modal-body", bodyEl);
      doc._byId.set("modal-close", closeBtn);

      let timers = [
        { id: "t1", name: "existing-timer", channel_id: "general", next_run_at: "09:00" },
        { id: "t3", name: "topic-poll", channel_id: "general", topic_id: "top-1", max_runs: 5, run_count: 1, next_run_at: "09:05", enabled: true },
      ];
      const postConfigBodies = [];
      globalThis.fetch = async (url, opts = {}) => {
        const method = (opts.method || "GET").toUpperCase();
        if (url === "/v1/assistant/config" && method === "GET") {
          return {
            ok: true,
            status: 200,
            statusText: "OK",
            text: async () =>
              JSON.stringify({
                config: {
                  enabled: true,
                  effective_vault_path: "/vault",
                  models: { default_chat: "anthropic/claude-haiku-5.5" },
                  routing: { mode: "hybrid" },
                  local_llm: { enabled: false, base_url: "http://127.0.0.1:11434/v1" },
                  host_access: { enabled: false, allow_exec: false, exec_timeout_sec: 30, paths: [] },
                  discord: { enabled: false, fleet_base_url: "https://old.example" },
                  notifications: { enabled: false, fleet_base_url: "https://old.example" },
                  mcp_servers: [],
                  extra_vaults: [],
                },
              }),
          };
        }
        if (url === "/v1/assistant/timers" && method === "GET") {
          return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ timers }) };
        }
        if (url === "/v1/assistant/timers" && method === "POST") {
          timers = [...timers, { id: "t2", name: "morning-briefing", channel_id: "briefing", next_run_at: "08:00" }];
          return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ ok: true }) };
        }
        if (url === "/v1/assistant/timers/t1" && method === "DELETE") {
          timers = timers.filter((t) => t.id !== "t1");
          return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ ok: true }) };
        }
        if (url === "/v1/assistant/mcp" && method === "GET") {
          return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ servers: [], statuses: [] }) };
        }
        if (url === "/v1/assistant/config" && method === "POST") {
          postConfigBodies.push(JSON.parse(opts.body));
          return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ ok: true }) };
        }
        throw new Error(`Unexpected fetch: ${method} ${url}`);
      };

      await openAssistantSettingsModal();
      assert.equal(state.modalOpen, true);
      assert.equal(modalBox.classList.contains("modal-wide"), true);

      const navBtns = walkNodes(bodyEl, (n) => n.classList && n.classList.contains("settings-nav-btn"));
      assert.deepEqual(
        navBtns.map((b) => b.dataset.settingsTab),
        ["general", "models", "integrations", "sandbox", "alerts", "timers"],
      );
      const panels = walkNodes(bodyEl, (n) => n.classList && n.classList.contains("settings-panel"));
      assert.equal(panels.length, 6);
      assert.equal(panels[0].classList.contains("hidden"), false);
      assert.equal(panels[1].classList.contains("hidden"), true);

      // Switch to Models & AI and test collapsible Local LLM feature card.
      navBtns[1].click();
      assert.equal(panels[1].classList.contains("hidden"), false);
      const featureCards = walkNodes(panels[1], (n) => n.classList && n.classList.contains("settings-card"));
      const localCard = featureCards.find((c) => c.textContent.includes("Local LLM"));
      const localBody = walkNodes(localCard, (n) => n.classList && n.classList.contains("settings-card-body"))[0];
      const localChk = walkNodes(localCard, (n) => n.tagName === "INPUT" && n.getAttribute("type") === "checkbox")[0];
      assert.equal(localBody.classList.contains("hidden"), true);
      localChk.checked = true;
      for (const fn of localChk.listeners.get("change") || []) {
        fn({ target: localChk });
      }
      assert.equal(localBody.classList.contains("hidden"), false);

      // Switch to Alerts & Discord, edit shared Fleet Console Base URL and toggle Agent Transition Notifications.
      navBtns[4].click();
      const baseURLInput = walkNodes(panels[4], (n) => n.tagName === "INPUT" && n.value === "https://old.example")[0];
      assert.ok(baseURLInput);
      baseURLInput.value = "https://fleet.new.example";
      const notifyStateChks = walkNodes(panels[4], (n) => n.tagName === "INPUT" && n.getAttribute("type") === "checkbox" && n.dataset.agentNotifyState);
      assert.deepEqual(
        notifyStateChks.map((c) => [c.dataset.agentNotifyState, Boolean(c.checked)]),
        [
          ["idle", true],
          ["waiting_permission", true],
          ["waiting_question", true],
          ["working", false],
          ["waiting_process", false],
          ["closed", false],
        ],
      );
      const closedNotifyChk = notifyStateChks.find((c) => c.dataset.agentNotifyState === "closed");
      closedNotifyChk.checked = true;

      // Edit Location & Travel Defaults on General tab.
      const homeLabelInput = walkNodes(panels[0], (n) => n.tagName === "INPUT" && n.getAttribute("placeholder") === "e.g. Boston, MA")[0];
      const homeAirportsInput = walkNodes(panels[0], (n) => n.tagName === "INPUT" && n.getAttribute("placeholder") === "e.g. BOS or SFO, OAK, SJC")[0];
      assert.ok(homeLabelInput);
      assert.ok(homeAirportsInput);
      homeLabelInput.value = "Boston, MA";
      homeAirportsInput.value = "bos, pvd";

      // Switch to Timers & Health and test adding & deleting timers in-place without closing modal.
      navBtns[5].click();
      assert.ok(panels[5].textContent.includes("existing-timer"));
      assert.ok(panels[5].textContent.includes("topic-poll"));
      assert.ok(panels[5].textContent.includes("topic"));
      assert.ok(panels[5].textContent.includes("1/5"));
      const addBriefingBtn = walkNodes(panels[5], (n) => n.tagName === "BUTTON" && n.textContent.includes("Morning Briefing"))[0];
      addBriefingBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(state.modalOpen, true);
      assert.ok(panels[5].textContent.includes("morning-briefing"));

      const delBtn = walkNodes(panels[5], (n) => n.tagName === "BUTTON" && n.textContent === "Delete")[0];
      delBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(state.modalOpen, true);
      assert.equal(panels[5].textContent.includes("existing-timer"), false);

      // Test invalid JSON jumps back to Integrations tab and aborts POST.
      const mcpTextarea = walkNodes(panels[2], (n) => n.tagName === "TEXTAREA")[0];
      mcpTextarea.value = "{bad json";
      const saveBtn = walkNodes(bodyEl, (n) => n.tagName === "BUTTON" && n.textContent === "Save Settings")[0];
      saveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(postConfigBodies.length, 0);
      assert.equal(panels[2].classList.contains("hidden"), false);

      // Fix JSON and save -> writes shared baseURL to both notifications and discord.
      mcpTextarea.value = "[]";
      saveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(postConfigBodies.length, 1);
      assert.equal(postConfigBodies[0].local_llm.enabled, true);
      assert.equal(postConfigBodies[0].host_access.enabled, false);
      assert.equal(postConfigBodies[0].host_access.exec_timeout_sec, 30);
      assert.equal(postConfigBodies[0].notifications.fleet_base_url, "https://fleet.new.example");
      assert.equal(postConfigBodies[0].discord.fleet_base_url, "https://fleet.new.example");
      assert.equal(postConfigBodies[0].discord.ping_channel_name, "pings");
      assert.equal(postConfigBodies[0].discord.silent_web_mirrors, true);
      assert.equal(postConfigBodies[0].discord.async_ping_min_seconds, 30);
      assert.equal(postConfigBodies[0].location.precision, "coarse");
      assert.equal(postConfigBodies[0].location.reverse_geocode, true);
      assert.equal(postConfigBodies[0].location.home_label, "Boston, MA");
      assert.deepEqual(postConfigBodies[0].location.home_airports, ["BOS", "PVD"]);
      assert.deepEqual(postConfigBodies[0].events.proactive.agent_notify_states, ["idle", "waiting_permission", "waiting_question", "closed"]);
      assert.equal(state.modalOpen, false);
    } finally {
      globalThis.fetch = prevFetch;
    }
  });
});

test("openAssistantSettingsModal renders on_demand MCP status badge and dormant text", async () => {
  await withMockDOM(async (doc) => {
    const prevFetch = globalThis.fetch;
    try {
      state.modalOpen = false;
      const backdrop = el("div", { id: "modal-backdrop", className: "hidden" });
      const modalBox = el("div", { className: "modal" });
      const titleEl = el("h2", { id: "modal-title" });
      const bodyEl = el("div", { id: "modal-body" });
      const closeBtn = el("button", { id: "modal-close", type: "button", text: "Close" });
      modalBox.append(titleEl, bodyEl, closeBtn);
      backdrop.appendChild(modalBox);
      doc._byId.set("modal-backdrop", backdrop);
      doc._byId.set("modal-title", titleEl);
      doc._byId.set("modal-body", bodyEl);
      doc._byId.set("modal-close", closeBtn);

      const calls = [];
      globalThis.fetch = async (url, opts = {}) => {
        const method = (opts.method || "GET").toUpperCase();
        calls.push({ method, url });
        if (url === "/v1/assistant/config" && method === "GET") {
          return {
            ok: true,
            status: 200,
            statusText: "OK",
            text: async () =>
              JSON.stringify({
                config: {
                  enabled: true,
                  effective_vault_path: "/vault",
                  models: { default_chat: "anthropic/claude-haiku-5.5" },
                  routing: { mode: "hybrid" },
                  local_llm: { enabled: false },
                  host_access: { enabled: false, paths: [] },
                  discord: { enabled: false },
                  notifications: { enabled: false },
                  mcp_servers: [{ name: "stripe", transport: "http", url: "https://mcp.stripe.com", enabled: true, load_mode: "on_demand" }],
                  extra_vaults: [],
                },
              }),
          };
        }
        if (url === "/v1/assistant/timers" && method === "GET") {
          return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ timers: [] }) };
        }
        if (url === "/v1/assistant/mcp" && method === "GET") {
          return {
            ok: true,
            status: 200,
            statusText: "OK",
            text: async () =>
              JSON.stringify({
                servers: [{ name: "stripe", transport: "http", url: "https://mcp.stripe.com", enabled: true, load_mode: "on_demand" }],
                statuses: [{ name: "stripe", transport: "http", load_mode: "on_demand", enabled: true, connected: false, tool_count: 0 }],
              }),
          };
        }
        if (url === "/v1/assistant/mcp/stripe/restart" && method === "POST") {
          return {
            ok: true,
            status: 200,
            statusText: "OK",
            text: async () =>
              JSON.stringify({
                name: "stripe",
                status: "restarted",
                tool_count: 2,
                tools: ["list_invoices", "create_refund"],
                added_tools: ["create_refund"],
              }),
          };
        }
        throw new Error(`Unexpected fetch: ${method} ${url}`);
      };

      await openAssistantSettingsModal();
      await new Promise((r) => setTimeout(r, 0));
      const panels = walkNodes(bodyEl, (n) => n.classList && n.classList.contains("settings-panel"));
      assert.ok(panels[2].textContent.includes("on_demand"));
      assert.ok(panels[2].textContent.includes("On-demand (loads via skill)"));
      const restartBtn = walkNodes(panels[2], (n) => n.tagName === "BUTTON" && n.textContent === "Restart")[0];
      assert.ok(restartBtn, "expected Restart button for enabled MCP server");
      restartBtn.click();
      await new Promise((r) => setTimeout(r, 10));
      assert.ok(calls.some((c) => c.method === "POST" && c.url === "/v1/assistant/mcp/stripe/restart"));
      assert.ok(calls.filter((c) => c.method === "GET" && c.url === "/v1/assistant/mcp").length >= 2);
    } finally {
      closeModal();
      globalThis.fetch = prevFetch;
    }
  });
});

test("findTopicTrigger detects $slug triggers and ignores currency, env vars, and code spans", () => {
  assert.deepEqual(findTopicTrigger("$", 1), { start: 0, end: 1, query: "" });
  assert.deepEqual(findTopicTrigger("$tls-f", 6), { start: 0, end: 6, query: "tls-f" });
  assert.deepEqual(findTopicTrigger("check $flight", 13), { start: 6, end: 13, query: "flight" });

  // Currency, uppercase env vars, spaces, and inline/fenced code must return null.
  assert.equal(findTopicTrigger("costs $50", 9), null);
  assert.equal(findTopicTrigger("costs $0.25", 11), null);
  assert.equal(findTopicTrigger("echo $HOME", 10), null);
  assert.equal(findTopicTrigger("$ ", 2), null);
  assert.equal(findTopicTrigger("run `$tls`", 9), null);
  assert.equal(findTopicTrigger("```\n$tls\n```", 8), null);
});

test("filterTopicsForAutocomplete and sortTopicsForDrawer prioritize ongoing and attention states", () => {
  const topics = [
    { id: "t-open", slug: "misc-notes", title: "Misc Notes", status: "ongoing", attention_state: "open", updated_at: "2026-11-28T14:00:00Z" },
    { id: "t-arch", slug: "tls-old", title: "Old TLS Check", status: "archived", attention_state: "archived", updated_at: "2026-11-28T13:00:00Z" },
    { id: "t-need", slug: "tls-cert", title: "TLS Cert Renewal", status: "ongoing", attention_state: "needs_user", updated_at: "2026-11-28T12:00:00Z" },
    { id: "t-run", slug: "flights", title: "Flight Search", status: "ongoing", attention_state: "running", updated_at: "2026-11-28T14:05:00Z" },
  ];

  const sorted = sortTopicsForDrawer(topics);
  assert.deepEqual(
    sorted.ongoing.map((t) => t.id),
    ["t-need", "t-run", "t-open"],
  );
  assert.deepEqual(
    sorted.archived.map((t) => t.id),
    ["t-arch"],
  );

  const ac = filterTopicsForAutocomplete(topics, "tls");
  assert.deepEqual(
    ac.ongoing.map((t) => t.id),
    ["t-need"],
  );
  assert.deepEqual(
    ac.archived.map((t) => t.id),
    ["t-arch"],
  );
});

test("canMergeTopics and parseSlashMerge handle drag/picker/command validation", () => {
  const runningA = { id: "t1", attention_state: "running" };
  const runningB = { id: "t2", attention_state: "running" };
  const openC = { id: "t3", attention_state: "open" };
  assert.equal(canMergeTopics(runningA, runningA), false);
  assert.equal(canMergeTopics(runningA, runningB), false);
  assert.equal(canMergeTopics(runningA, openC), true);

  assert.deepEqual(parseSlashMerge("/merge $dns-fix $infra-ops"), { sourceSlug: "dns-fix", targetSlug: "infra-ops" });
  assert.deepEqual(parseSlashMerge("/merge flights"), { sourceSlug: "", targetSlug: "flights" });
  assert.equal(parseSlashMerge("/merge $same $same"), null);
  assert.equal(parseSlashMerge("/merge"), null);
});

test("formatToolDuration and formatElapsedSince format compact timings", () => {
  assert.equal(formatToolDuration(420), "420ms");
  assert.equal(formatToolDuration(1460), "1.5s");
  assert.equal(formatToolDuration(14200), "14s");
  assert.equal(formatToolDuration(72000), "1m 12s");

  const start = "2026-11-29T18:00:00Z";
  assert.equal(formatElapsedSince(start, Date.parse("2026-11-29T18:00:00.500Z")), "");
  assert.equal(formatElapsedSince(start, Date.parse("2026-11-29T18:00:04Z")), "4s");
  assert.equal(formatElapsedSince(start, Date.parse("2026-11-29T18:01:05Z")), "1m 5s");
});

test("formatActivityHeadline formats routing, thinking, active tools, streaming, stopping, and queued states", () => {
  const now = Date.parse("2026-11-29T18:00:05Z");
  assert.equal(formatActivityHeadline({ phase: "routing", model: "" }, 0, now), "Routing…");
  assert.equal(
    formatActivityHeadline({ phase: "thinking", model: "anthropic/claude-haiku-5.5", round: 1, started_at: "2026-11-29T18:00:01Z" }, 0, now),
    "Thinking (claude-haiku-5.5) · 4s",
  );
  assert.equal(
    formatActivityHeadline(
      {
        phase: "tool",
        model: "anthropic/claude-haiku-5.5",
        active_tools: [{ call_id: "c1", name: "opentable.search", summary: "Shoo Loong Kan", started_at: "2026-11-29T18:00:02Z" }],
      },
      0,
      now,
    ),
    "Calling opentable.search(Shoo Loong Kan) · 3s",
  );
  assert.equal(
    formatActivityHeadline(
      {
        phase: "tool",
        active_tools: [
          { call_id: "c1", name: "web_search", started_at: "2026-11-29T18:00:03Z" },
          { call_id: "c2", name: "host_exec", started_at: "2026-11-29T18:00:04Z" },
          { call_id: "c3", name: "read_file", started_at: "2026-11-29T18:00:04Z" },
        ],
      },
      2,
      now,
    ),
    "Running 3 tools: web_search, host_exec +1 · 2s · 2 queued",
  );
  assert.equal(
    formatActivityHeadline(
      {
        phase: "streaming",
        has_text: true,
        model: "anthropic/claude-haiku-5.5",
        steps: [{ name: "opentable.search", status: "ok" }],
      },
      0,
      now,
    ),
    "Writing (claude-haiku-5.5) · 1 tool used",
  );
  assert.equal(formatActivityHeadline({ stopping: true, model: "anthropic/claude-haiku-5.5" }, 0, now), "Stopping…");
});

test("renderToolStepsDisclosure builds collapsed <details> with statuses and errors", async () => {
  assert.equal(renderToolStepsDisclosure([], "0 tools used"), null);
  await withMockDOM(() => {
    const node = renderToolStepsDisclosure(
      [
        { name: "resy.search", summary: "Fort Lee", status: "ok", duration_ms: 820 },
        { name: "opentable.search", summary: "Shoo Loong Kan", status: "error", duration_ms: 1400, error: "CHALLENGE_REQUIRED" },
      ],
      "2 tools used",
    );
    assert.equal(node.tagName, "DETAILS");
    assert.ok(node.classList.contains("tool-steps-disclosure"));
    assert.ok(node.textContent.includes("2 tools used"));
    assert.ok(node.textContent.includes("1 failed"));
    assert.ok(node.textContent.includes("resy.search"));
    assert.ok(node.textContent.includes("CHALLENGE_REQUIRED"));
  });
});

test("formatTopicStatusText reflects active_tools and phase instead of generic Running", () => {
  assert.equal(
    formatTopicStatusText({ attention_state: "running", active_run: { phase: "tool", active_tools: [{ name: "opentable.search" }] } }),
    "Calling opentable.search",
  );
  assert.equal(
    formatTopicStatusText({ attention_state: "running", active_run: { phase: "thinking", model: "anthropic/claude-haiku-5.5", round: 1 } }),
    "Thinking",
  );
  assert.equal(
    formatTopicStatusText({ attention_state: "running", active_run: { phase: "routing" } }),
    "Routing",
  );
  assert.equal(
    formatTopicStatusText({ attention_state: "running", active_run: { phase: "streaming" } }),
    "Writing",
  );
});

test("app.js SSE_EVENT_TYPES registers topics_updated and message_updated", () => {
  const appSrc = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appSrc.includes('"topics_updated"'), "expected topics_updated in SSE_EVENT_TYPES");
  assert.ok(appSrc.includes('"message_updated"'), "expected message_updated in SSE_EVENT_TYPES");
  assert.ok(appSrc.includes('"messages_updated"'), "expected messages_updated in SSE_EVENT_TYPES");
  assert.ok(appSrc.includes('"location_updated"'), "expected location_updated in SSE_EVENT_TYPES");
});

test("chat_location helpers enforce coarse quantization, opt-in gating, and button formatting", () => {
  assert.equal(roundCoord(42.364789, "coarse"), 42.36);
  assert.equal(roundCoord(-71.054321, "exact"), -71.0543);

  const qCoarse = quantizeClientLocation({ lat: 42.364789, lng: -71.054321, accuracy_m: 15 }, "coarse");
  assert.deepEqual(qCoarse, {
    precision: "coarse",
    source: "web_gps",
    lat: 42.36,
    lng: -71.05,
    accuracy_m: 1100,
  });

  // Never sends location when optIn is false, while still preserving timezone.
  assert.deepEqual(
    buildClientContextPayload({ optIn: false, cached: qCoarse, precision: "coarse", timezone: "America/New_York" }),
    { timezone: "America/New_York" },
  );
  assert.deepEqual(
    buildClientContextPayload({ optIn: true, cached: { lat: 42.3647, lng: -71.0543, accuracy_m: 20 }, precision: "coarse", timezone: "America/New_York" }),
    {
      timezone: "America/New_York",
      location: {
        precision: "coarse",
        source: "web_gps",
        lat: 42.36,
        lng: -71.05,
        accuracy_m: 1100,
        timezone: "America/New_York",
      },
    },
  );

  assert.equal(shortLocationLabel("Cambridge, MA, US"), "Cambridge");
  assert.deepEqual(
    formatLocationButtonState({ optIn: false, supported: true }),
    {
      active: false,
      text: "📍",
      title: "Location sharing is off (tap to opt in with coarse ~1 km location)",
    },
  );
  assert.deepEqual(
    formatLocationButtonState({ optIn: true, cached: { label: "Boston, MA, US" }, supported: true }),
    {
      active: true,
      text: "📍 Boston",
      title: "Sharing approximate location: Boston, MA, US (tap to refresh or disable)",
    },
  );

  assert.equal(isGeolocationAvailable({ isSecureContext: false, navigator: { geolocation: { getCurrentPosition() {} } } }), false);
  assert.equal(isGeolocationAvailable({ isSecureContext: true, navigator: { geolocation: { getCurrentPosition() {} } } }), true);

  const mem = new Map();
  const fakeStorage = {
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => mem.set(k, String(v)),
    removeItem: (k) => mem.delete(k),
  };
  assert.equal(loadLocationOptIn(fakeStorage), false);
  saveLocationOptIn(fakeStorage, true);
  assert.equal(loadLocationOptIn(fakeStorage), true);
  saveCachedLocation(fakeStorage, { lat: 42.36, lng: -71.05, label: "Boston" }, 1000);
  assert.equal(loadCachedLocation(fakeStorage, 2000, 5000).label, "Boston");
  assert.equal(loadCachedLocation(fakeStorage, 10000, 5000), null);
  clearCachedLocation(fakeStorage);
  assert.equal(loadCachedLocation(fakeStorage, 2000, 5000), null);
});

test("formatMessageTime formats empty, same-day, and prior-day timestamps", () => {
  assert.equal(formatMessageTime(""), "");
  assert.equal(formatMessageTime("not-a-date"), "");

  const now = new Date(2026, 10, 29, 15, 30, 0).getTime();
  const sameDay = new Date(2026, 10, 29, 9, 5, 0);
  const sameDayExpected = sameDay.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  assert.equal(formatMessageTime(sameDay.toISOString(), now), sameDayExpected);

  const prevDay = new Date(2026, 10, 27, 18, 45, 0);
  const prevExpected = `${prevDay.toLocaleDateString([], { month: "short", day: "numeric" })}, ${prevDay.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}`;
  assert.equal(formatMessageTime(prevDay.toISOString(), now), prevExpected);
});

test("app.css applies Fleet console theme palette and 1-row chat header/composer rules", () => {
  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  for (const token of ["#292029", "#bd527b", "#c5cdde", "#e65239", "#8b2962"]) {
    assert.ok(css.includes(token), `expected Fleet console theme token ${token} in app.css`);
  }
  const topbarMatch = css.match(/\.chat-topbar\s*\{[^}]+\}/);
  assert.ok(topbarMatch && topbarMatch[0].includes("flex-wrap: nowrap"), "expected .chat-topbar to enforce flex-wrap: nowrap");
  const composerMatch = css.match(/\.chat-composer-row\s*\{[^}]+\}/);
  assert.ok(composerMatch && composerMatch[0].includes("flex-wrap: nowrap"), "expected .chat-composer-row to enforce flex-wrap: nowrap");
});

test("app.js and chat_stream.js handle run_silent SSE events", () => {
  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  const streamJS = fs.readFileSync(new URL("./web/chat_stream.js", import.meta.url), "utf8");
  assert.ok(appJS.includes('"run_silent"'), "expected app.js SSE list to include run_silent");
  assert.ok(appJS.includes("/v1/assistant/presence"), "expected app.js to report tab visibility presence");
  assert.ok(streamJS.includes('type === "run_silent"'), "expected chat_stream.js to handle run_silent");
});

test("parseChatSub extracts channel, topic, and message deep-link params", () => {
  assert.deepEqual(parseChatSub(""), { channel: "", topicId: "", msgId: "" });
  assert.deepEqual(parseChatSub("fleet-ops"), { channel: "fleet-ops", topicId: "", msgId: "" });
  assert.deepEqual(parseChatSub("general?topic=t-42&msg=99"), { channel: "general", topicId: "t-42", msgId: "99" });
  assert.deepEqual(parseChatSub("ops%20room?topic=t%2D1"), { channel: "ops room", topicId: "t-1", msgId: "" });
});

test("classifyChatComposerKey handles Enter, Shift+Enter, autocomplete, modifiers, and IME", () => {
  // Plain Enter inserts newline; Shift+Enter sends.
  assert.equal(classifyChatComposerKey({ key: "Enter", shiftKey: false }), "newline");
  assert.equal(classifyChatComposerKey({ key: "Enter", shiftKey: true }), "send");

  // Shift+Enter still sends even when topic autocomplete is open; plain Enter applies autocomplete.
  assert.equal(classifyChatComposerKey({ key: "Enter", shiftKey: true }, { autocompleteOpen: true }), "send");
  assert.equal(classifyChatComposerKey({ key: "Enter", shiftKey: false }, { autocompleteOpen: true }), "ac_apply");
  assert.equal(classifyChatComposerKey({ key: "Tab", shiftKey: false }, { autocompleteOpen: true }), "ac_apply");
  assert.equal(classifyChatComposerKey({ key: "ArrowDown" }, { autocompleteOpen: true }), "ac_next");
  assert.equal(classifyChatComposerKey({ key: "ArrowUp" }, { autocompleteOpen: true }), "ac_prev");
  assert.equal(classifyChatComposerKey({ key: "Escape" }, { autocompleteOpen: true }), "ac_close");

  // When autocomplete is closed, navigation/tab keys do not trigger autocomplete actions.
  assert.equal(classifyChatComposerKey({ key: "Tab" }, { autocompleteOpen: false }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "ArrowDown" }, { autocompleteOpen: false }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "ArrowUp" }, { autocompleteOpen: false }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "Escape" }, { autocompleteOpen: false }), "ignore");

  // IME composition and modifier edge cases.
  assert.equal(classifyChatComposerKey({ key: "Enter", isComposing: true }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "Enter", shiftKey: true, isComposing: true }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "Enter", keyCode: 229 }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "Enter", altKey: true }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "Enter", shiftKey: true, altKey: true }), "ignore");
  assert.equal(classifyChatComposerKey({ key: "Enter", ctrlKey: true }), "send");
  assert.equal(classifyChatComposerKey({ key: "Enter", metaKey: true }), "send");

  const composerJS = fs.readFileSync(new URL("./web/chat_composer.js", import.meta.url), "utf8");
  assert.ok(composerJS.includes("Shift+Enter to send · Enter for newline"), "expected composer tooltip to match swapped keybind");
});

test("mergeChatMessages preserves optimistic pending/failed messages and avoids duplicates", () => {
  const srv1 = { id: 10, role: "user", content: "earlier", topic_id: "t1" };
  const opt1 = { id: "opt-1", _clientID: "opt-1", _sendState: "pending", _afterMaxServerID: 10, role: "user", content: "hello", topic_id: "t1" };
  const opt2 = { id: "opt-2", _clientID: "opt-2", _sendState: "pending", _afterMaxServerID: 10, role: "user", content: "hello", topic_id: "t1" };

  // Both pending messages stay visible before server echoes them.
  assert.equal(mergeChatMessages([srv1], [opt1, opt2], null, "t1").length, 3);

  // If SSE reloads serverMsgs with one echoed "hello", only one pending duplicate is suppressed (1-to-1).
  const srvEcho1 = { id: 11, role: "user", content: "hello", topic_id: "t1" };
  const mergedMid = mergeChatMessages([srv1, srvEcho1], [opt1, opt2], null, "t1");
  assert.equal(mergedMid.length, 3);
  assert.equal(mergedMid[1].id, 11);
  assert.equal(mergedMid[2]._clientID, "opt-2");

  // Confirmed map restores a newly sent message if a stale GET resolves without it.
  const confirmed = new Map([[12, { msg: { id: 12, role: "user", content: "confirmed", topic_id: "t1" }, addedAtLoadSeq: 1 }]]);
  const staleMerged = mergeChatMessages([srv1], [], confirmed, "t1");
  assert.deepEqual(staleMerged.map((m) => m.id), [10, 12]);

  // Topic filtering excludes optimistic/confirmed messages from other topics.
  assert.deepEqual(mergeChatMessages([srv1], [opt1], confirmed, "t2").map((m) => m.id), [10]);
});

test("computeComposerHeight resets on empty, adds border-box offset, and clamps at maxHeight", () => {
  const emptyEl = { value: "", style: { height: "56px" }, scrollHeight: 36, offsetHeight: 38, clientHeight: 36 };
  assert.deepEqual(computeComposerHeight(emptyEl, 128), { height: "", overflowY: "hidden" });

  const multiLineEl = { value: "line 1\nline 2", style: { height: "38px" }, scrollHeight: 54, offsetHeight: 38, clientHeight: 36 };
  assert.deepEqual(computeComposerHeight(multiLineEl, 128), { height: "56px", overflowY: "hidden" });
  assert.equal(multiLineEl.style.height, "auto");

  const tallEl = { value: "a\nb\nc\nd\ne\nf", style: {}, scrollHeight: 160, offsetHeight: 130, clientHeight: 128 };
  assert.deepEqual(computeComposerHeight(tallEl, 128), { height: "128px", overflowY: "auto" });
});

test("reconcileMessageNodes preserves chronological order when switching from topic to all messages", () => {
  const { doc } = createMockDOM();
  const container = doc.createElement("div");
  const rendered = new Map();
  let builds = 0;
  const getId = (m) => `id:${m.id}`;
  const getKey = (m) => `${m.id}:${m.text}`;
  const buildNode = (m) => {
    builds += 1;
    const node = doc.createElement("div");
    node.dataset.msgId = String(m.id);
    node.textContent = m.text;
    return node;
  };

  // 1. Start focused on a topic subset [98, 99, 100].
  const topicMsgs = [
    { id: 98, text: "t-98" },
    { id: 99, text: "t-99" },
    { id: 100, text: "t-100" },
  ];
  reconcileMessageNodes(container, rendered, topicMsgs, getId, getKey, buildNode);
  assert.deepEqual(container.children.map((c) => Number(c.dataset.msgId)), [98, 99, 100]);
  const node98 = rendered.get("id:98").node;
  const node99 = rendered.get("id:99").node;
  const node100 = rendered.get("id:100").node;

  // 2. Switch to "All messages" [1, 2, 3, 98, 99, 100]: older messages must prepend before 98..100.
  const allMsgs = [
    { id: 1, text: "m-1" },
    { id: 2, text: "m-2" },
    { id: 3, text: "m-3" },
    ...topicMsgs,
  ];
  reconcileMessageNodes(container, rendered, allMsgs, getId, getKey, buildNode);
  assert.deepEqual(container.children.map((c) => Number(c.dataset.msgId)), [1, 2, 3, 98, 99, 100]);
  assert.equal(rendered.get("id:98").node, node98);
  assert.equal(rendered.get("id:99").node, node99);
  assert.equal(rendered.get("id:100").node, node100);
  assert.equal(builds, 6);

  // 3. Switch back to subset [98, 100]: stale nodes removed, order preserved without rebuilds.
  reconcileMessageNodes(container, rendered, [{ id: 98, text: "t-98" }, { id: 100, text: "t-100" }], getId, getKey, buildNode);
  assert.deepEqual(container.children.map((c) => Number(c.dataset.msgId)), [98, 100]);
  assert.equal(rendered.size, 2);
  assert.equal(builds, 6);

  // 4. Interleaved insertions and changed-key replacement preserve exact order.
  reconcileMessageNodes(
    container,
    rendered,
    [
      { id: 98, text: "t-98-edited" },
      { id: 99, text: "t-99-new" },
      { id: 100, text: "t-100" },
    ],
    getId,
    getKey,
    buildNode,
  );
  assert.deepEqual(container.children.map((c) => c.textContent), ["t-98-edited", "t-99-new", "t-100"]);
  assert.equal(builds, 8);
});

test("resolveInitialFocusedTopic prevents message deep links from popping up topic filter", () => {
  assert.equal(
    resolveInitialFocusedTopic({
      isEventsFeed: false,
      parsedSub: { channel: "general", topicId: "t-1", msgId: "99" },
      savedTopicID: "t-saved",
    }),
    "",
  );
  assert.equal(
    resolveInitialFocusedTopic({
      isEventsFeed: false,
      parsedSub: { channel: "general", topicId: "", msgId: "99" },
      savedTopicID: "t-saved",
    }),
    "",
  );
  assert.equal(
    resolveInitialFocusedTopic({
      isEventsFeed: false,
      parsedSub: { channel: "general", topicId: "t-explicit", msgId: "" },
      savedTopicID: "t-saved",
    }),
    "t-explicit",
  );
  assert.equal(
    resolveInitialFocusedTopic({
      isEventsFeed: false,
      parsedSub: { channel: "general", topicId: "", msgId: "" },
      savedTopicID: "t-saved",
    }),
    "t-saved",
  );
  assert.equal(
    resolveInitialFocusedTopic({
      isEventsFeed: true,
      parsedSub: { channel: "events", topicId: "t-explicit", msgId: "" },
      savedTopicID: "t-saved",
    }),
    "",
  );
});

test("sandbox mode helpers cycle and format labels", () => {
  assert.equal(nextSandboxMode("auto"), "force");
  assert.equal(nextSandboxMode("force"), "off");
  assert.equal(nextSandboxMode("off"), "auto");
  assert.equal(formatSandboxModeLabel("auto"), "Sandbox: Auto");
  assert.equal(formatSandboxModeLabel("force"), "Sandbox: Force");
  assert.equal(formatSandboxModeLabel("off"), "Sandbox: Off");
});

test("renderSandboxRunCard builds collapsible execution card with code, stdout, stderr, and files", async () => {
  await withMockDOM(() => {
    const card = renderSandboxRunCard({
      lang: "python",
      code: "print(1+1)",
      exit_code: 0,
      duration_ms: 420,
      stdout: "2",
      stderr: "",
      new_files: ["out/chart.png"],
      contacted_hosts: [],
      internet: false,
    });
    assert.equal(card.tagName, "DETAILS");
    assert.equal(card.className, "sandbox-run-card");
    const summary = card.children[0];
    assert.equal(summary.tagName, "SUMMARY");
    assert.ok(summary.textContent.includes("Python"));
    assert.ok(summary.textContent.includes("ok"));
    assert.ok(summary.textContent.includes("1 file"));
    const body = card.children[1];
    assert.ok(body.textContent.includes("print(1+1)"));
    assert.ok(body.textContent.includes("out/chart.png"));
  });
});

test("renderSandboxRunCard renders TypeScript label and bridged tool chips", async () => {
  await withMockDOM(() => {
    const card = renderSandboxRunCard({
      lang: "ts",
      code: "return await fleet.list_agents();",
      exit_code: 0,
      duration_ms: 150,
      stdout: "",
      stderr: "",
      tools_used: ["fleet_list_agents", "vault_search"],
      tool_calls: 2,
      new_files: [],
    });
    const summary = card.children[0];
    assert.ok(summary.textContent.includes("TypeScript"));
    assert.ok(summary.textContent.includes("2 tool calls"));
    const body = card.children[1];
    assert.ok(body.textContent.includes("fleet_list_agents"));
    assert.ok(body.textContent.includes("vault_search"));
  });
});

test("computeCenteredScrollTop and scrollMessageIntoContainer scroll only the message container", () => {
  const makeRectTarget = (topInDoc, height) => ({
    offsetTop: topInDoc,
    offsetHeight: height,
    getBoundingClientRect: () => ({ top: topInDoc, height }),
    scrollIntoView: () => {
      throw new Error("scrollIntoView must not be called");
    },
  });

  // Mid-stream message centers inside container using getBoundingClientRect().
  const midContainer = {
    scrollTop: 500,
    clientHeight: 600,
    scrollHeight: 3000,
    getBoundingClientRect: () => ({ top: 100, height: 600 }),
  };
  // Relative top = 500 + (900 - 100) = 1300; desired = 1300 - (600 - 80) / 2 = 1040.
  const midTarget = makeRectTarget(900, 80);
  assert.equal(computeCenteredScrollTop(midContainer, midTarget), 1040);

  // Bottom message (e.g. fresh Discord deep link) clamps to maxScroll without overflowing ancestors.
  const bottomContainer = {
    scrollTop: 0,
    clientHeight: 600,
    scrollHeight: 2000,
    getBoundingClientRect: () => ({ top: 0, height: 600 }),
  };
  const bottomTarget = makeRectTarget(1900, 80);
  assert.equal(computeCenteredScrollTop(bottomContainer, bottomTarget), 1400);
  scrollMessageIntoContainer(bottomContainer, bottomTarget, { behavior: "auto" });
  assert.equal(bottomContainer.scrollTop, 1400);

  // Top message clamps to 0.
  const topContainer = {
    scrollTop: 0,
    clientHeight: 600,
    scrollHeight: 2000,
    getBoundingClientRect: () => ({ top: 0, height: 600 }),
  };
  const topTarget = makeRectTarget(10, 60);
  assert.equal(computeCenteredScrollTop(topContainer, topTarget), 0);

  // Message taller than clientHeight aligns to its top edge.
  const tallTarget = makeRectTarget(750, 900);
  assert.equal(computeCenteredScrollTop(topContainer, tallTarget), 750);

  // Smooth scrolling uses container.scrollTo when available; auto sets scrollTop directly.
  const scrollToCalls = [];
  const smoothContainer = {
    scrollTop: 0,
    clientHeight: 600,
    scrollHeight: 2000,
    getBoundingClientRect: () => ({ top: 0, height: 600 }),
    scrollTo: (opts) => scrollToCalls.push(opts),
  };
  scrollMessageIntoContainer(smoothContainer, makeRectTarget(1000, 100), { behavior: "smooth" });
  assert.deepEqual(scrollToCalls, [{ top: 750, behavior: "smooth" }]);
  assert.equal(smoothContainer.scrollTop, 0);
});

test("createTopicsDrawer starts closed and inert and toggles aria-hidden/inert cleanly", async () => {
  await withMockDOM(() => {
    const drawerApi = createTopicsDrawer({});
    const el = drawerApi.drawerEl;
    assert.equal(drawerApi.isOpen(), false);
    assert.equal(el.classList.contains("open"), false);
    assert.equal(el.getAttribute("aria-hidden"), "true");
    assert.equal(el.hasAttribute("inert"), true);

    drawerApi.setOpen(true);
    assert.equal(drawerApi.isOpen(), true);
    assert.equal(el.classList.contains("open"), true);
    assert.equal(el.getAttribute("aria-hidden"), "false");
    assert.equal(el.hasAttribute("inert"), false);

    drawerApi.setOpen(false);
    assert.equal(drawerApi.isOpen(), false);
    assert.equal(el.classList.contains("open"), false);
    assert.equal(el.getAttribute("aria-hidden"), "true");
    assert.equal(el.hasAttribute("inert"), true);
  });
});

test("chat modules avoid scrollIntoView and app.css clips chat containers and hides closed drawer", () => {
  for (const name of ["chat.js", "chat_stream.js", "chat_composer.js", "chat_messages.js"]) {
    const src = fs.readFileSync(new URL(`./web/${name}`, import.meta.url), "utf8");
    assert.equal(src.includes("scrollIntoView("), false, `${name} must not call scrollIntoView()`);
  }

  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  assert.match(css, /html\.view-chat\s+\.app-shell\s*\{[^}]*overflow:\s*clip;/s);
  assert.match(css, /html\.view-chat\s+\.main-content\s*\{[^}]*overflow:\s*clip;/s);
  assert.match(css, /\.chat-shell\s*\{[^}]*overflow:\s*clip;/s);
  assert.match(css, /\.topics-drawer\s*\{[^}]*visibility:\s*hidden;/s);
  assert.match(css, /\.topics-drawer\.open\s*\{[^}]*visibility:\s*visible;/s);
});

test("A2UI pointer resolution, action formatting, and image URL safety", () => {
  const dm = { user: { name: "Dat" }, items: [{ title: "First" }, { title: "Second" }] };
  assert.equal(resolveA2UIPointer(dm, "/user/name"), "Dat");
  assert.equal(resolveA2UIPointer(dm, "@/items/1/title"), "Second");
  assert.equal(resolveA2UIPointer(dm, "title", dm.items[0]), "First");
  assert.equal(setA2UIPointer(dm, "/filters/repo", "fleet"), true);
  assert.equal(resolveA2UIPointer(dm, "/filters/repo"), "fleet");
  assert.equal(resolveA2UIValue("Hello {{ /user/name }}!", dm), "Hello Dat!");
  assert.equal(resolveA2UIValue({ path: "/filters/repo" }, dm), "fleet");

  assert.equal(
    formatA2UIActionPrompt({ event: { name: "apply", context: { repo: { path: "/filters/repo" }, limit: 10 } } }, dm),
    "[A2UI: apply] limit=10, repo=fleet",
  );
  assert.equal(
    formatA2UIActionPrompt({ event: { name: "go", context: { prompt: "Inspect {{ /filters/repo }}" } } }, dm),
    "Inspect fleet",
  );

  assert.equal(isSafeA2UIImageURL("data:image/png;base64,AAA"), true);
  assert.equal(isSafeA2UIImageURL("/v1/assistant/files/f-123"), true);
  assert.equal(isSafeA2UIImageURL("https://example.com/a.png"), false);
  assert.equal(isSafeA2UIImageURL("/v1/assistant/files/../secret"), false);
});

test("renderA2UISurface renders layout, metrics, tabs, dynamic lists, reactive inputs, and guards cycles", async () => {
  await withMockDOM(() => {
    const sent = [];
    const surface = {
      version: "v0.9",
      root: "root",
      dataModel: {
        repo: "fleet",
        strict: true,
        severity: "error",
        rows: [
          { name: "ci-main", status: "fail" },
          { name: "lint", status: "ok" },
        ],
      },
      components: [
        { id: "root", component: "Column", children: ["metrics", "tabs", "list", "form", "cycA"] },
        { id: "metrics", component: "Row", children: ["m1", "b1", "kv"] },
        { id: "m1", component: "Metric", label: "Target", value: "@ /repo", tone: "info" },
        { id: "b1", component: "Badge", text: "@ /severity", tone: "danger" },
        { id: "kv", component: "KeyValue", items: [{ key: "Mode", value: "v0.9" }] },
        {
          id: "tabs",
          component: "Tabs",
          tabItems: [
            { title: "Summary", child: "tab1" },
            { title: "Table", child: "tab2" },
          ],
        },
        { id: "tab1", component: "Text", text: "Repo: {{ /repo }}" },
        { id: "tab2", component: "Table", columns: ["name", "status"], rows: { path: "/rows" } },
        { id: "list", component: "List", children: { componentId: "listRow", path: "/rows" } },
        { id: "listRow", component: "Text", text: "Check {{ name }} -> {{ status }}" },
        { id: "form", component: "Column", children: ["tf", "cb", "cp", "submit"] },
        { id: "tf", component: "TextField", label: "Repo Filter", value: { path: "/repo" } },
        { id: "cb", component: "CheckBox", label: "Strict", value: { path: "/strict" } },
        { id: "cp", component: "ChoicePicker", label: "Severity", options: ["error", "warn"], value: { path: "/severity" } },
        { id: "submit", component: "Button", label: "Run Filter", variant: "primary", action: { event: { name: "filter", context: { repo: { path: "/repo" }, strict: { path: "/strict" }, sev: { path: "/severity" } } } } },
        { id: "cycA", component: "Column", children: ["cycB"] },
        { id: "cycB", component: "Column", children: ["cycA"] },
      ],
    };

    const node = renderA2UISurface(surface, "Fleet Ops Surface", (p) => sent.push(p));
    const txt = node.textContent;
    assert.match(txt, /Fleet Ops Surface/);
    assert.match(txt, /Repo: fleet/);
    assert.match(txt, /Check ci-main -> fail/);
    assert.match(txt, /\[cycle cycA\]/);

    // Find tab buttons and switch to Table tab.
    const findAll = (rootNode, pred, acc = []) => {
      if (pred(rootNode)) acc.push(rootNode);
      for (const c of rootNode.children || []) findAll(c, pred, acc);
      return acc;
    };
    const tabBtns = findAll(node, (n) => n.classList && n.classList.contains("a2ui-tab-btn"));
    assert.equal(tabBtns.length, 2);
    tabBtns[1].click();
    assert.match(node.textContent, /ci-main/);

    // Update TextField input and ChoicePicker, then click submit Button.
    const inputs = findAll(node, (n) => n.tagName === "INPUT" && n.classList.contains("a2ui-input"));
    assert.equal(inputs.length, 1);
    inputs[0].value = "acme-app";
    for (const fn of inputs[0].listeners.get("input") || []) {
      fn({ target: inputs[0] });
    }
    assert.match(node.textContent, /acme-app/);

    const warnBtn = findAll(node, (n) => n.tagName === "BUTTON" && n.textContent === "warn")[0];
    warnBtn.click();

    const submitBtn = findAll(node, (n) => n.tagName === "BUTTON" && n.textContent === "Run Filter")[0];
    submitBtn.click();
    assert.equal(sent.length, 1);
    assert.equal(sent[0], "[A2UI: filter] repo=acme-app, sev=warn, strict=true");
  });
});

test("needs_user badges, channel option labels, and one-tap Dismiss choice button", async () => {
  assert.equal(formatChannelOptionLabel({ id: "fleet-ops", title: "#fleet-ops", attention_count: 2 }), "#fleet-ops (2)");
  assert.equal(formatChannelOptionLabel({ id: "general", title: "#general", attention_count: 0 }), "#general");

  assert.equal(formatTopicStatusText({ attention_state: "needs_user", pending_approvals: 0 }), "Needs action");
  assert.equal(formatTopicStatusText({ attention_state: "needs_user", pending_approvals: 1 }), "Needs approval");
  assert.equal(formatTopicStatusText({ attention_state: "needs_user", pending_approvals: 3 }), "Needs approval (3)");
  assert.equal(formatTopicStatusText({ attention_state: "open", active_timers: 1 }), "Scheduled check");
  assert.equal(formatTopicStatusText({ attention_state: "open", active_timers: 2 }), "2 scheduled checks");

  await withMockDOM(() => {
    const sent = [];
    let dismissed = 0;
    const cardWithDismiss = renderWidgetNode(
      { kind: "choices", data: { choices: [{ label: "Draft reply", value: "Draft a reply" }] } },
      (p) => sent.push(p),
      null,
      42,
      null,
      null,
      () => {
        dismissed += 1;
      },
    );
    const findButtons = (rootNode, acc = []) => {
      if (rootNode.tagName === "BUTTON") acc.push(rootNode);
      for (const c of rootNode.children || []) findButtons(c, acc);
      return acc;
    };
    const btns = findButtons(cardWithDismiss);
    assert.deepEqual(
      btns.map((b) => b.textContent),
      ["Draft reply", "✓ Dismiss"],
    );
    btns[1].click();
    assert.equal(dismissed, 1);
    assert.equal(sent.length, 0);

    const cardNoDismiss = renderWidgetNode(
      { kind: "choices", data: { choices: [{ label: "Continue", value: "Continue" }] } },
      (p) => sent.push(p),
    );
    assert.deepEqual(
      findButtons(cardNoDismiss).map((b) => b.textContent),
      ["Continue"],
    );
  });

  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appJS.includes("needs_user_topics"), "expected app.js badge count to include needs_user_topics");
  assert.ok(appJS.includes("scheduleOverviewBadgeRefresh"), "expected app.js to refresh badges on topics_updated");
  const chatJS = fs.readFileSync(new URL("./web/chat.js", import.meta.url), "utf8");
  assert.ok(chatJS.includes("chat-attention-strip") && chatJS.includes("chat-attention-pill"), "expected chat.js to render attention pill strip");
});

test("sandbox workspace helpers classify, filter, and group files by topic", () => {
  const outPdf = {
    path: "out/reports/q4-summary.pdf",
    size_bytes: 20480,
    mime_type: "application/pdf",
    modified_at: "2026-12-01T14:00:00Z",
    topic_id: "top-1",
    topic_slug: "q4-audit",
    topic_title: "Q4 Audit",
    source: "published",
  };
  const inCsv = {
    path: "in/ledger.csv",
    size_bytes: 4096,
    mime_type: "text/csv; charset=utf-8",
    modified_at: "2026-12-01T13:00:00Z",
    topic_id: "top-1",
    topic_slug: "q4-audit",
    topic_title: "Q4 Audit",
    source: "upload",
  };
  const spillTxt = {
    path: "in/out-abcdef123456.txt",
    size_bytes: 12000,
    mime_type: "text/plain",
    modified_at: "2026-12-01T15:00:00Z",
    topic_id: "top-2",
    topic_slug: "inbox",
    topic_title: "Inbox Triage",
    source: "tool_output",
    label: "mcp__gmail__search",
  };
  const orphanTxt = {
    path: "in/notes.md",
    size_bytes: 512,
    mime_type: "text/markdown",
    modified_at: "2026-12-01T12:00:00Z",
  };

  const pdfCls = classifyWorkspaceFile(outPdf);
  assert.equal(pdfCls.direction, "out");
  assert.equal(pdfCls.filename, "q4-summary.pdf");
  assert.equal(pdfCls.folder, "reports/");
  assert.equal(pdfCls.kind, "pdf");
  assert.equal(pdfCls.kindLabel, "PDF");
  assert.equal(pdfCls.isPDF, true);
  assert.equal(pdfCls.isSpill, false);

  const spillCls = classifyWorkspaceFile(spillTxt);
  assert.equal(spillCls.isSpill, true);
  assert.equal(spillCls.kind, "spill");
  assert.equal(isTextPreviewableFile(inCsv), true);
  assert.equal(isTextPreviewableFile(outPdf), false);
  assert.equal(formatWorkspaceSourceLabel("tool_output"), "Tool spill");

  const { topics, unassignedCount } = collectWorkspaceTopics({ out: [outPdf], in: [inCsv, spillTxt, orphanTxt], root: [] });
  assert.equal(unassignedCount, 1);
  assert.equal(topics.length, 2);
  assert.equal(topics[0].id, "top-2");
  assert.equal(topics[1].outCount, 1);
  assert.equal(topics[1].inCount, 1);

  const all = [outPdf, inCsv, spillTxt, orphanTxt];
  // Spills hidden by default.
  assert.deepEqual(
    filterWorkspaceItems(all).map((x) => x.path),
    ["out/reports/q4-summary.pdf", "in/ledger.csv", "in/notes.md"],
  );
  // Spills shown when includeSpills=true and searchable by label.
  assert.deepEqual(
    filterWorkspaceItems(all, { includeSpills: true, query: "gmail" }).map((x) => x.path),
    ["in/out-abcdef123456.txt"],
  );
  // Unassigned filter.
  assert.deepEqual(
    filterWorkspaceItems(all, { topicFilter: "__unassigned__" }).map((x) => x.path),
    ["in/notes.md"],
  );

  // Grouping puts focused topic first, Unassigned last, and outputs before inputs inside each group.
  const groups = groupWorkspaceByTopic(all, { focusedTopicID: "top-1" });
  assert.deepEqual(
    groups.map((g) => g.key),
    ["top-1", "top-2", "__unassigned__"],
  );
  assert.equal(groups[0].outputs.length, 1);
  assert.equal(groups[0].inputs.length, 1);
});

test("renderSkills agent view and renderVaultFileEditor size, track dirty/lines, and save via button or Cmd/Ctrl+S", async () => {
  await withMockDOM(async () => {
    const prevFetch = globalThis.fetch;
    try {
      const files = new Map([
        ["_agent/SOUL.md", "Be helpful.\nStay concise."],
        ["_agent/HEARTBEAT.md", "- Check inbox"],
        ["_agent/STYLE.md", "Use plain verbs."],
      ]);
      const putCalls = [];
      globalThis.fetch = async (url, opts = {}) => {
        const method = (opts.method || "GET").toUpperCase();
        if (url.startsWith("/v1/assistant/vault/file?path=") && method === "GET") {
          const relPath = decodeURIComponent(url.split("path=")[1]);
          return {
            ok: true,
            status: 200,
            statusText: "OK",
            text: async () => JSON.stringify({ path: relPath, content: files.get(relPath) ?? "" }),
          };
        }
        if (url === "/v1/assistant/vault/file" && method === "PUT") {
          const body = JSON.parse(opts.body);
          putCalls.push(body);
          files.set(body.path, body.content);
          return {
            ok: true,
            status: 200,
            statusText: "OK",
            text: async () => JSON.stringify({ ok: true }),
          };
        }
        throw new Error(`unexpected fetch: ${method} ${url}`);
      };

      const findAll = (rootNode, pred, acc = []) => {
        if (pred(rootNode)) acc.push(rootNode);
        for (const c of rootNode.children || []) findAll(c, pred, acc);
        return acc;
      };

      const main = el("main");
      await renderSkills(main, { signal: null, refresh: () => {} }, "agent");

      const slots = findAll(main, (n) => n.classList && n.classList.contains("vault-editor-slot"));
      assert.equal(slots.length, 3);

      const cards = findAll(main, (n) => n.classList && n.classList.contains("vault-editor-card"));
      assert.equal(cards.length, 3);

      const textareas = findAll(main, (n) => n.tagName === "TEXTAREA" && n.classList.contains("vault-editor-textarea"));
      assert.equal(textareas.length, 3);
      assert.deepEqual(
        textareas.map((ta) => ta.getAttribute("aria-label")),
        ["SOUL.md (_agent/SOUL.md)", "HEARTBEAT.md (_agent/HEARTBEAT.md)", "STYLE.md (_agent/STYLE.md)"],
      );

      // Test renderVaultFileEditor directly for dirty state, line count, Cmd/Ctrl+S, and Save File button.
      const host = el("div");
      await renderVaultFileEditor(host, "_agent/HEARTBEAT.md", "HEARTBEAT.md", "Periodic checklist");
      const ta = host.querySelector(".vault-editor-textarea");
      const dirty = host.querySelector(".vault-editor-dirty");
      const meta = host.querySelector(".vault-editor-meta");
      const saveBtn = findAll(host, (n) => n.tagName === "BUTTON" && n.textContent === "Save File")[0];

      assert.ok(ta);
      assert.ok(dirty.classList.contains("hidden"), "dirty badge should be hidden initially");
      assert.match(meta.textContent, /1 line$/);

      ta.value = "- Check inbox\n- Review PRs\n- Check alerts";
      for (const fn of ta.listeners.get("input") || []) {
        fn({ target: ta });
      }
      assert.equal(dirty.classList.contains("hidden"), false, "dirty badge should appear after edit");
      assert.match(meta.textContent, /3 lines$/);

      // Save via Cmd/Ctrl+S shortcut.
      let prevented = false;
      for (const fn of ta.listeners.get("keydown") || []) {
        fn({
          metaKey: true,
          ctrlKey: false,
          key: "s",
          preventDefault() {
            prevented = true;
          },
        });
      }
      assert.equal(prevented, true, "Cmd+S should prevent browser save dialog");
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(putCalls.length, 1);
      assert.deepEqual(putCalls[0], { path: "_agent/HEARTBEAT.md", content: "- Check inbox\n- Review PRs\n- Check alerts" });
      assert.equal(dirty.classList.contains("hidden"), true, "dirty badge should hide after save");

      // Edit again and save via button click.
      ta.value = "- Check inbox";
      for (const fn of ta.listeners.get("input") || []) {
        fn({ target: ta });
      }
      assert.equal(dirty.classList.contains("hidden"), false);
      saveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(putCalls.length, 2);
      assert.deepEqual(putCalls[1], { path: "_agent/HEARTBEAT.md", content: "- Check inbox" });
      assert.equal(dirty.classList.contains("hidden"), true);
    } finally {
      globalThis.fetch = prevFetch;
    }
  });

  const appCSS = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  const baseBlock = appCSS.match(/\.vault-editor-textarea\s*\{[^}]*\}/);
  assert.ok(baseBlock, "expected .vault-editor-textarea rule in app.css");
  assert.match(baseBlock[0], /display:\s*block;/);
  assert.match(baseBlock[0], /width:\s*100%;/);
  const mediaMatch = appCSS.match(/@media\s*\(max-width:\s*768px\)\s*\{\s*\.vault-editor-textarea\s*\{[^}]*\}\s*\}/);
  assert.ok(mediaMatch, "expected @media (max-width: 768px) .vault-editor-textarea override in app.css");
  assert.match(mediaMatch[0], /font-size:\s*16px;/);
});

test("chat topbar helpers and CSS/JS enforce clean overflow menu, status bar, and mobile layout", () => {
  assert.equal(formatModelOverrideLabel(""), "");
  assert.equal(formatModelOverrideLabel("auto"), "Auto (Router)");
  assert.equal(formatModelOverrideLabel("openai/gpt-6.2-sol"), "gpt-6.2-sol");
  assert.equal(formatModelOverrideLabel("custom-model"), "custom-model");

  const liveDot = classifyStreamStatusDot("live");
  assert.equal(liveDot.dotClass, "chat-status-dot chat-status-dot-live");
  assert.equal(liveDot.bannerText, "");

  const connDot = classifyStreamStatusDot("connecting");
  assert.equal(connDot.dotClass, "chat-status-dot chat-status-dot-connecting");
  assert.equal(connDot.bannerText, "");

  const reconnDot = classifyStreamStatusDot("reconnecting");
  assert.equal(reconnDot.dotClass, "chat-status-dot chat-status-dot-reconnecting");
  assert.equal(reconnDot.bannerText, "Reconnecting…");
  assert.equal(reconnDot.bannerVariant, "warn");

  const offDot = classifyStreamStatusDot("offline");
  assert.equal(offDot.dotClass, "chat-status-dot chat-status-dot-offline");
  assert.equal(offDot.bannerText, "Offline");
  assert.equal(offDot.bannerVariant, "danger");

  const chatJS = fs.readFileSync(new URL("./web/chat.js", import.meta.url), "utf8");
  assert.ok(chatJS.includes("chat-status-bar"), "expected chat.js to render .chat-status-bar");
  assert.ok(chatJS.includes("chat-more-menu"), "expected chat.js to render .chat-more-menu");
  assert.ok(chatJS.includes("model-override-pill"), "expected chat.js to render .model-override-pill");

  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  const topbarMatch = css.match(/\.chat-topbar\s*\{[^}]+\}/);
  assert.ok(topbarMatch, "expected .chat-topbar rule in app.css");
  assert.match(topbarMatch[0], /flex-wrap:\s*nowrap;/);
  assert.match(topbarMatch[0], /overflow:\s*visible;/);
  assert.equal(topbarMatch[0].includes("overflow-x: auto"), false, ".chat-topbar must not clip overflow menus");

  assert.match(css, /\.chat-status-bar\s*\{[^}]+\}/);
  assert.match(css, /\.chat-shell\.topics-drawer-open\s+\.chat-status-bar/);
  assert.match(css, /\.chat-more-menu\s*\{[^}]+\}/);
  assert.match(css, /@media\s*\(min-width:\s*641px\)\s*\{[^}]*\.chat-more-mobile-only\s*\{\s*display:\s*none;\s*\}/s);
  assert.match(css, /@media\s*\(max-width:\s*640px\)\s*\{[\s\S]*\.chat-topbar\s+\.work-toggle-btn\s*\{\s*display:\s*none;\s*\}/);
  assert.match(css, /@media\s*\(max-width:\s*640px\)\s*\{[\s\S]*\.topic-focus-slug\s*\{\s*display:\s*none;\s*\}/);
});

test("inbox helpers group, filter, and format live attention items", () => {
  const feed = {
    agents: [
      { session_id: "s1", state: "waiting_permission", pending_action: { tool: "bash", detail: "git push" } },
      { session_id: "s2", state: "idle", last_assistant: "Tests passed." },
    ],
    topics: [{ topic_id: "t1", title: "Slack DM", source: "slack" }],
    approvals: [{ id: "a1", tool_name: "write_file" }],
    mutes: [{ id: "m1", subject: "slack:work:C1*" }],
  };
  const grouped = groupAttentionItems(feed);
  assert.equal(grouped.waitingAgents.length, 1);
  assert.equal(grouped.idleAgents.length, 1);
  assert.equal(grouped.counts.total, 4);

  const sessOnly = filterAttentionFeed(feed, "sessions");
  assert.equal(sessOnly.waitingAgents.length, 1);
  assert.equal(sessOnly.idleAgents.length, 1);
  assert.equal(sessOnly.topics.length, 0);
  assert.equal(sessOnly.approvals.length, 0);

  const topicsOnly = filterAttentionFeed(feed, "topics");
  assert.equal(topicsOnly.topics.length, 1);
  assert.equal(topicsOnly.waitingAgents.length, 0);

  assert.deepEqual(formatAttentionStateBadge("waiting_permission"), { label: "Needs Approval", variant: "warn" });
  assert.deepEqual(formatAttentionStateBadge("idle"), { label: "Idle · Ready", variant: "info" });
  assert.equal(formatSessionLatestText(feed.agents[0]), "bash: git push");
  assert.equal(formatSessionLatestText(feed.agents[1]), "Tests passed.");

  const swJS = fs.readFileSync(new URL("./web/sw.js", import.meta.url), "utf8");
  assert.ok(swJS.includes('"/assets/inbox.js"'), "expected sw.js APP_SHELL to include /assets/inbox.js");

  const inboxJS = fs.readFileSync(new URL("./web/inbox.js", import.meta.url), "utf8");
  assert.ok(inboxJS.includes("parsed.slice(0, 4)"), "expected inbox.js to support up to 4 question options");
  assert.ok(inboxJS.includes('text: "Answer"'), "expected inbox.js to offer Answer button for free-text waiting_question");
});

test("live_progress and remote_approve capability helpers", () => {
  const agCodex = {
    session_id: "laptop:codex:t1",
    state: "waiting_permission",
    effective_capabilities: {
      live_stream: { ok: true, via: "codex_app_server" },
      remote_approve: { ok: true, via: "codex_app_server", parallel_safe: true },
    },
    live_progress: {
      phase: "Running tests",
      steps: [
        { title: "Edit handler", status: "done" },
        { title: "Run suite", status: "in_progress" },
      ],
      files_touched: ["internal/node/driver.go", "internal/core/spawn.go"],
    },
  };
  assert.equal(canRemoteApproveAgent(agCodex), true);
  assert.equal(sessionCaps(agCodex).remote_approve.via, "codex_app_server");
  assert.equal(formatLiveProgressSummary(agCodex.live_progress), "Running tests · 1/2 steps · 2 files");
  assert.equal(formatSessionLatestText({ live_progress: { phase: "Applying patch" } }), "Applying patch");

  const agAgyApp = {
    session_id: "laptop:agy:a1",
    state: "waiting_permission",
    effective_capabilities: {
      remote_ui: "antigravity_app_web",
      remote_approve: { ok: false, code: "capability_unsupported" },
    },
  };
  assert.equal(canRemoteApproveAgent(agAgyApp), false);

  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appJS.includes('"session_progress"'), "expected app.js SSE_EVENTS to include session_progress");
});

test("inbox approval actions, waiting-session buttons, and SSE/badge sync", () => {
  assert.deepEqual(buildApprovalCardActions({ tool_name: "write_file" }), [
    { label: "Approve", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Allow for 30 minutes", className: "btn btn-sm", decision: "approve", scope: "ttl_30m" },
    { label: "Allow for session", className: "btn btn-sm", decision: "approve", scope: "session" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "vault_write", topic_id: "top_1" }), [
    { label: "Approve", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Allow for 30 minutes", className: "btn btn-sm", decision: "approve", scope: "ttl_30m" },
    { label: "Allow for topic", className: "btn btn-sm", decision: "approve", scope: "topic" },
    { label: "Allow for session", className: "btn btn-sm", decision: "approve", scope: "session" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "assistant_hitl_policy", risk_level: "hitl_policy" }), [
    { label: "Confirm", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "frontier_escalation" }), [
    { label: "Approve (topic)", className: "btn btn-sm btn-primary", decision: "approve", scope: "topic" },
    { label: "Once", className: "btn btn-sm", decision: "approve", scope: "once" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "host_exec" }), [
    { label: "Approve once", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "host_request_path_access", risk_level: "host_acl_grant", web_only: true }), [
    { label: "Approve once", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "vault_write", domain: "vault", topic_id: "top_2" }), [
    { label: "Approve", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Allow vault (30m)", className: "btn btn-sm", decision: "approve", scope: "ttl_30m" },
    { label: "Allow vault (topic)", className: "btn btn-sm", decision: "approve", scope: "topic" },
    { label: "Allow vault (session)", className: "btn btn-sm", decision: "approve", scope: "session" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(buildApprovalCardActions({ tool_name: "vault_write", domain: "vault", untrusted_turn: true, topic_id: "top_2" }), [
    { label: "Approve once", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  ]);

  assert.deepEqual(
    buildApprovalCardActions({
      tool_name: "mcp_elicitation",
      args_json: JSON.stringify({
        options: [
          { value: "ALLOW_ONCE", label: "Allow once" },
          { value: "ALLOW_TOOL_ALWAYS", label: "Always allow" },
          { value: "DENY_ONCE", label: "Deny" },
        ],
      }),
    }),
    [
      { label: "Allow once", className: "btn btn-sm btn-primary", decision: "approve", scope: "ALLOW_ONCE" },
      { label: "Always allow", className: "btn btn-sm", decision: "approve", scope: "ALLOW_TOOL_ALWAYS" },
      { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "DENY_ONCE" },
    ],
  );

  const inboxJS = fs.readFileSync(new URL("./web/inbox.js", import.meta.url), "utf8");
  assert.ok(inboxJS.includes("{ decision, scope }"), "expected inbox.js approval decide to send { decision, scope }");
  assert.ok(!inboxJS.includes("{ approve }"), "expected inbox.js not to send invalid { approve } payload");
  assert.ok(inboxJS.includes("err.status === 409"), "expected inbox.js approval decide to handle 409 conflict");
  assert.ok(inboxJS.includes("if (!isWaiting)"), "expected inbox.js to omit Reply follow-up button on waiting sessions");
  assert.ok(inboxJS.includes('"channel_reset"') && inboxJS.includes("visibilitychange"), "expected inbox.js to refresh on channel_reset and visibilitychange");
  assert.ok(inboxJS.includes('payload.status === "live"'), "expected inbox.js to refresh on SSE reconnect");

  const agentsJS = fs.readFileSync(new URL("./web/agents.js", import.meta.url), "utf8");
  assert.ok(agentsJS.includes("ev.detail.payload && ev.detail.payload.data"), "expected agents.js to read session_progress from ev.detail.payload.data");

  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appJS.includes("fleet-overview-refresh"), "expected app.js to listen for fleet-overview-refresh");
  assert.ok(appJS.includes("shouldSkipAutoRefresh"), "expected app.js setAutoRefresh to use shouldSkipAutoRefresh");
  const libJS = fs.readFileSync(new URL("./web/lib.js", import.meta.url), "utf8");
  assert.ok(libJS.includes('section === "inbox"'), "expected lib.js shouldSkipAutoRefresh to skip tearing down inbox");
});

test("notify jobs helpers, UI rendering, service worker cache, and opt-in settings", async () => {
  assert.equal(formatNotifyJobMode({ mode: "event" }), "Events");
  assert.equal(formatNotifyJobMode({ mode: "schedule", interval_seconds: 1800, always_notify: true }), "Every 30m (summary)");
  assert.equal(formatNotifyJobMode({ mode: "hybrid", interval_seconds: 600 }), "Events + Every 10m");

  const nowMs = Date.UTC(2026, 11, 4, 12, 0, 0);
  assert.equal(formatNotifyJobLifetime({ status: "active", indefinite: true }, nowMs), "Indefinite");
  assert.equal(
    formatNotifyJobLifetime({ status: "active", expires_at: "2026-12-04T14:30:00Z" }, nowMs),
    "Expires in 2h30m",
  );
  assert.equal(formatNotifyJobLifetime({ status: "active", expires_at: "2026-12-04T11:59:00Z" }, nowMs), "Expired");
  assert.equal(formatNotifyJobLifetime({ status: "active", auto_expire: true }, nowMs), "Auto-retires when done");
  assert.equal(formatNotifyJobLifetime({ status: "completed" }, nowMs), "Completed");

  const part = partitionNotifyJobs([
    { id: "nj-1", status: "active" },
    { id: "nj-2", status: "expired" },
  ]);
  assert.equal(part.active.length, 1);
  assert.equal(part.retired.length, 1);

  const notifyTabFeed = filterAttentionFeed(
    {
      agents: [{ session_id: "s1", state: "idle" }],
      notify_jobs: [{ id: "nj-1", title: "Slack deploy", status: "active" }],
      retired_notify_jobs: [{ id: "nj-2", title: "Old job", status: "expired" }],
    },
    "notify",
  );
  assert.equal(notifyTabFeed.notifyJobs.length, 1);
  assert.equal(notifyTabFeed.retiredNotifyJobs.length, 1);
  assert.equal(notifyTabFeed.idleAgents.length, 0);

  await withMockDOM((doc) => {
    state.modalOpen = false;
    const backdrop = el("div", { id: "modal-backdrop", className: "hidden" });
    const modalBox = el("div", { className: "modal" });
    const titleEl = el("h2", { id: "modal-title" });
    const bodyEl = el("div", { id: "modal-body" });
    const closeBtn = el("button", { id: "modal-close", type: "button", text: "Close" });
    modalBox.append(titleEl, bodyEl, closeBtn);
    backdrop.appendChild(modalBox);
    doc._byId.set("modal-backdrop", backdrop);
    doc._byId.set("modal-title", titleEl);
    doc._byId.set("modal-body", bodyEl);
    doc._byId.set("modal-close", closeBtn);

    const sec = renderNotifyJobsSection(
      [{
        id: "nj-1",
        title: "Slack deploy",
        description: "Notify on failure",
        mode: "event",
        routing_action: "attach_context",
        topic_id: "auto",
        sources: ["slack"],
        indefinite: true,
        trigger_count: 2,
      }],
      [{ id: "nj-2", title: "Old job", status: "expired", status_reason: "Time limit reached", updated_at: "2026-12-04T11:00:00Z" }],
      () => {},
    );
    assert.ok(sec.textContent.includes("Notification Jobs (1)"));
    assert.ok(sec.textContent.includes("Slack deploy"));
    assert.ok(sec.textContent.includes("Context"));
    assert.ok(sec.textContent.includes("Auto-topic"));
    assert.ok(sec.textContent.includes("Recently Auto-Retired (1)"));

    openCreateNotifyJobModal(() => {});
    assert.ok(bodyEl.textContent.includes("Create Notify Job"));
    assert.ok(bodyEl.textContent.includes("Routing Action"));
    assert.ok(bodyEl.textContent.includes("Topic (optional)"));
    assert.ok(bodyEl.textContent.includes("Priority"));
    closeModal();
  });

  const swJS = fs.readFileSync(new URL("./web/sw.js", import.meta.url), "utf8");
  assert.ok(swJS.includes('"/assets/notify_jobs.js"'), "expected sw.js APP_SHELL to include /assets/notify_jobs.js");

  const settingsJS = fs.readFileSync(new URL("./web/chat_settings.js", import.meta.url), "utf8");
  assert.ok(settingsJS.includes('"opt_in"'), "expected chat_settings.js to expose opt_in policy");
  assert.ok(settingsJS.includes("#inbox/notify"), "expected chat_settings.js to link to #inbox/notify");
});

test("auto-refresh route resolution skips root chat view and online reconnect preserves chat", () => {
  assert.equal(resolveRouteSection("", "", true), "chat");
  assert.equal(resolveRouteSection("", "", false), "overview");
  assert.equal(resolveRouteSection("", "chat", false), "chat");
  assert.equal(resolveRouteSection("overview", "chat", true), "overview");

  assert.equal(shouldSkipAutoRefresh("chat"), true);
  assert.equal(shouldSkipAutoRefresh("inbox"), true);
  assert.equal(shouldSkipAutoRefresh("skills"), true);
  assert.equal(shouldSkipAutoRefresh("system"), true);
  assert.equal(shouldSkipAutoRefresh("slacker"), true);
  assert.equal(shouldSkipAutoRefresh("memory", "curator"), true);
  assert.equal(shouldSkipAutoRefresh("agents", "messages"), true);
  assert.equal(shouldSkipAutoRefresh("agents", "routing"), true);
  assert.equal(shouldSkipAutoRefresh("overview"), false);
  assert.equal(shouldSkipAutoRefresh("devices"), false);
  assert.equal(shouldSkipAutoRefresh("agents", ""), false);

  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appJS.includes("resolveRouteSection(hashSection, state.route, state.isAdmin)"), "expected app.js to resolve empty hash to effective route");
  assert.ok(appJS.includes("fleet-online"), "expected app.js online listener to dispatch fleet-online instead of tearing down chat");
});

test("per-topic model persistence helpers, custom select options, and drawer badge", async () => {
  const storeMap = new Map();
  const fakeStorage = {
    getItem: (k) => (storeMap.has(k) ? storeMap.get(k) : null),
    setItem: (k, v) => storeMap.set(k, String(v)),
  };
  fakeStorage.setItem(channelModelStorageKey("general"), "anthropic/claude-sonnet-5.5");

  const topicMap = new Map([
    ["top-1", { id: "top-1", model: "google/gemini-4-neon" }],
    ["top-2", { id: "top-2", model: "" }],
  ]);

  assert.equal(
    resolveSelectedModelForView({ focusedTopicID: "top-1", topicByID: topicMap, channelId: "general", storage: fakeStorage }),
    "google/gemini-4-neon",
  );
  assert.equal(
    resolveSelectedModelForView({ focusedTopicID: "top-2", topicByID: topicMap, channelId: "general", storage: fakeStorage }),
    "",
  );
  assert.equal(
    resolveSelectedModelForView({ focusedTopicID: "top-missing", topicByID: topicMap, channelId: "general", storage: fakeStorage }),
    "",
  );
  assert.equal(
    resolveSelectedModelForView({ focusedTopicID: "", topicByID: topicMap, channelId: "general", storage: fakeStorage }),
    "anthropic/claude-sonnet-5.5",
  );

  await withMockDOM(() => {
    const sel = el(
      "select",
      null,
      el("option", { value: "", text: "Default" }),
      el("option", { value: "auto", text: "Auto" }),
      el("option", { value: "google/gemini-4-neon", text: "Gemini 4 Neon" }),
    );
    setModelSelectValue(sel, "google/gemini-4-neon");
    assert.equal(sel.value, "google/gemini-4-neon");
    assert.equal(sel.children.length, 3);

    // Custom slug not in built-in list adds a temporary option.
    setModelSelectValue(sel, "xai/grok-5-custom");
    assert.equal(sel.value, "xai/grok-5-custom");
    assert.equal(sel.children.length, 4);
    assert.equal(sel.children[3].dataset.customModel, "1");
    assert.equal(sel.children[3].textContent, "grok-5-custom");

    // Switching back to built-in or empty cleans up the temporary option.
    setModelSelectValue(sel, "auto");
    assert.equal(sel.value, "auto");
    assert.equal(sel.children.length, 3);

    setModelSelectValue(sel, "xai/grok-5-custom");
    assert.equal(sel.children.length, 4);
    setModelSelectValue(sel, "");
    assert.equal(sel.value, "");
    assert.equal(sel.children.length, 3);

    const drawer = createTopicsDrawer({});
    drawer.update({
      channel: "general",
      topics: [{ id: "top-1", slug: "dns-fix", title: "DNS Fix", status: "ongoing", model: "google/gemini-4-neon", updated_at: new Date().toISOString() }],
      focusedTopicID: "top-1",
    });
    assert.ok(drawer.drawerEl.textContent.includes("gemini-4-neon"), "expected topic card meta to show saved topic model");
  });
});

test("widget bridge validates origin, formats submissions, preserves slash guards, and handles MCP Apps RPC", async () => {
  assert.equal(shouldHandleWidgetBridgeMessage({ origin: "null", data: { type: "fleet-widget-submit" } }), true);
  assert.equal(shouldHandleWidgetBridgeMessage({ origin: "https://evil.example", data: { type: "fleet-widget-submit" } }), false);

  const submitted = formatStructuredWidgetSubmission("deploy_submit", { env: "prod", replicas: 3 }, "Deploy", { topic: "ops" });
  assert.ok(submitted.includes("[Widget: Deploy]") && submitted.includes('"env":"prod"') && submitted.includes('"topic":"ops"'));

  // Leading-slash safety: /auto-approve stays blocked and /status stays confirm-gated.
  const blockedSlash = formatStructuredWidgetSubmission("/auto-approve", { force: true });
  assert.equal(classifyWidgetAction(blockedSlash).kind, "block");
  const confirmSlash = formatStructuredWidgetSubmission("/status");
  assert.equal(classifyWidgetAction(confirmSlash).kind, "confirm");

  const posted = [];
  const actions = [];
  const fakeFrame = {
    style: {},
    _fleetMeta: { mcpApp: true, channelID: "general", msgID: 42, widgetIndex: 0 },
    contentWindow: {
      postMessage: (msg) => posted.push(msg),
    },
  };
  let resizedHeight = 0;
  let confirmResult = true;
  const confirmCalls = [];
  const deps = {
    confirmPrompt: async (text, info) => {
      confirmCalls.push({ text, source: info && info.source });
      return confirmResult;
    },
    handleWidgetAction: async (text) => {
      actions.push(text);
    },
    getTheme: () => "dark",
    onResize: (h) => {
      resizedHeight = h;
    },
    callWidgetMCPTool: async (_meta, name, args) => ({ tool: name, args, ok: true }),
  };

  // ui/initialize
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", id: 1, method: "ui/initialize" } }, fakeFrame, deps);
  assert.equal(posted[0].id, 1);
  assert.equal(posted[0].result.hostContext.theme, "dark");

  // ui/update-model-context + fleet-widget-submit
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", id: 2, method: "ui/update-model-context", params: { filter: "open" } } }, fakeFrame, deps);
  await handleWidgetBridgeMessage({ origin: "null", data: { type: "fleet-widget-submit", action: "apply", payload: { env: "staging" }, label: "Apply" } }, fakeFrame, deps);
  assert.equal(actions.length, 1);
  assert.ok(actions[0].includes('"filter":"open"') && actions[0].includes('"env":"staging"'));

  // ui/message
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", id: 3, method: "ui/message", params: { content: [{ type: "text", text: "Check logs" }] } } }, fakeFrame, deps);
  assert.equal(actions[1], "Check logs");
  assert.equal(confirmCalls.length, 2);

  // ui/notifications/size-changed clamps to [48, 640]
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", method: "ui/notifications/size-changed", params: { height: 999 } } }, fakeFrame, deps);
  assert.equal(fakeFrame.style.height, "640px");
  assert.equal(resizedHeight, 640);

  // tools/call allowed on mcpApp frame and denied on plain frame
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", id: 4, method: "tools/call", params: { name: "ping_ro", arguments: { a: 1 } } } }, fakeFrame, deps);
  assert.deepEqual(posted[3], { jsonrpc: "2.0", id: 4, result: { tool: "ping_ro", args: { a: 1 }, ok: true } });

  const plainFrame = { style: {}, _fleetMeta: { mcpApp: false }, contentWindow: { postMessage: (msg) => posted.push(msg) } };
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", id: 5, method: "tools/call", params: { name: "ping_ro" } } }, plainFrame, deps);
  assert.equal(posted[4].error.code, -32601);

  // Without confirmPrompt or when confirmPrompt returns false, autonomous prompts are blocked.
  confirmResult = false;
  await handleWidgetBridgeMessage({ origin: "null", data: { type: "fleet-widget-action", action: "autonomous" } }, fakeFrame, deps);
  await handleWidgetBridgeMessage({ origin: "null", data: { jsonrpc: "2.0", id: 30, method: "ui/message", params: { text: "auto-send" } } }, fakeFrame, deps);
  assert.equal(actions.length, 2);
  assert.equal(posted[posted.length - 1].error.code, -32001);

  await handleWidgetBridgeMessage(
    { origin: "null", data: { type: "fleet-widget-submit", action: "unconfirmed" } },
    fakeFrame,
    { handleWidgetAction: deps.handleWidgetAction },
  );
  assert.equal(actions.length, 2);
});

test("stabilizeStreamingMarkdown closes unclosed fences, inline code, and bold markers", () => {
  assert.equal(stabilizeStreamingMarkdown("```js\nconst x = 1;"), "```js\nconst x = 1;\n```");
  assert.equal(stabilizeStreamingMarkdown("~~~python\nprint(1)\n"), "~~~python\nprint(1)\n~~~");
  assert.equal(stabilizeStreamingMarkdown("Run `fleet status"), "Run `fleet status`");
  assert.equal(stabilizeStreamingMarkdown("This is **important"), "This is **important**");
  assert.equal(stabilizeStreamingMarkdown("Already **closed** and `ok`.\n\n```sh\nls\n```"), "Already **closed** and `ok`.\n\n```sh\nls\n```");
});

test("patchStreamingMarkdownDOM preserves unchanged leading blocks and toggles stream caret", async () => {
  await withMockDOM(() => {
    const container = el("div");
    patchStreamingMarkdownDOM(container, "First paragraph.\n\nSecond", { streaming: true });
    const root = container.firstChild;
    assert.ok(root.classList.contains("chat-md"));
    const firstParaNode = root.children[0];
    assert.equal(firstParaNode.tagName, "P");
    assert.equal(firstParaNode.textContent, "First paragraph.");
    assert.ok(root.querySelector(".chat-stream-caret"), "expected active stream caret");

    // Append more tokens to second paragraph; first paragraph DOM node must be reused verbatim.
    patchStreamingMarkdownDOM(container, "First paragraph.\n\nSecond **updated", { streaming: true });
    assert.equal(root.children[0], firstParaNode, "expected leading block node identity preserved");
    assert.ok(root.children[1].textContent.includes("Second updated"));
    assert.ok(root.querySelector(".chat-stream-caret"), "expected caret after patch");

    // Finalizing with streaming:false removes the caret.
    patchStreamingMarkdownDOM(container, "First paragraph.\n\nSecond **updated**", { streaming: false });
    assert.equal(root.children[0], firstParaNode);
    assert.equal(root.querySelector(".chat-stream-caret"), null, "expected caret removed when streaming finishes");
  });
});

test("chat_work semantic grouping, detail visibility storage, and two-level tool drawers", async () => {
  assert.equal(classifyToolKind("vault_search"), "search");
  assert.equal(classifyToolKind("host_read_file"), "read");
  assert.equal(classifyToolKind("vault_write"), "write");
  assert.equal(classifyToolKind("vault_delete"), "write");
  assert.equal(classifyToolKind("host_exec"), "command");
  assert.equal(classifyToolKind("web_fetch"), "fetch");
  assert.equal(classifyToolKind("fleet_spawn_agent"), "agent");

  assert.equal(
    summarizeToolSteps([
      { name: "vault_search" },
      { name: "web_search" },
      { name: "read_file" },
    ]),
    "Searched 2, read 1",
  );
  assert.equal(summarizeToolSteps([{ name: "host_exec" }, { name: "sandbox_exec" }]), "Ran 2 commands");
  assert.equal(summarizeToolSteps([], [{ name: "web_search" }]), "Calling web_search");

  const mem = new Map();
  const store = {
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => mem.set(k, String(v)),
  };
  assert.equal(loadDetailVisibility(store), "all");
  saveDetailVisibility("tools", store);
  assert.equal(loadDetailVisibility(store), "tools");
  saveDetailVisibility("bogus", store);
  assert.equal(loadDetailVisibility(store), "all");

  await withMockDOM(() => {
    const toggleCalls = [];
    const richStep = renderToolStepItem({
      name: "vault_read",
      summary: "Projects/Plan.md",
      args_preview: '{\n  "path": "Projects/Plan.md"\n}',
      output_preview: "# Plan\nReady",
      status: "ok",
      duration_ms: 42,
    });
    assert.ok(richStep.querySelector(".tool-step-card"), "expected nested <details> drawer for step with previews");
    assert.ok(richStep.textContent.includes("Input"));
    assert.ok(richStep.textContent.includes("Output"));
    assert.ok(richStep.textContent.includes("Projects/Plan.md"));

    const legacyStep = renderToolStepItem({
      name: "legacy_tool",
      summary: "old step",
      status: "error",
      error: "boom",
    });
    assert.equal(legacyStep.querySelector(".tool-step-card"), null, "expected flat row for legacy step without previews");
    assert.ok(legacyStep.textContent.includes("boom"));

    const timeline = renderWorkTimeline({
      steps: [
        {
          call_id: "c1",
          name: "vault_search",
          summary: "plan",
          args_preview: '{"q":"plan"}',
          output_preview: '{"hits":2}',
          status: "ok",
          duration_ms: 120,
        },
      ],
      reasoning: "Checking vault first.",
      notes: ["Let me look that up."],
      visibility: "all",
      open: true,
      onToggle: (v) => toggleCalls.push(v),
    });
    assert.equal(timeline.tagName, "DETAILS");
    assert.ok(timeline.hasAttribute("open"));
    assert.ok(timeline.textContent.includes("Checking vault first."));
    assert.ok(timeline.textContent.includes("Let me look that up."));
    assert.ok(timeline.textContent.includes("Searched 1 · 1 tool"));

    // Spurious toggle matching initial state is ignored; real state flip fires onToggle.
    const toggleHandlers = timeline.listeners.get("toggle") || [];
    assert.equal(toggleHandlers.length, 1);
    toggleHandlers[0]();
    assert.deepEqual(toggleCalls, []);
    timeline.open = false;
    timeline.removeAttribute("open");
    toggleHandlers[0]();
    assert.deepEqual(toggleCalls, [false]);

    const toolsOnly = renderWorkTimeline({
      steps: [{ name: "vault_search", status: "ok" }],
      reasoning: "Secret thought",
      visibility: "tools",
    });
    assert.ok(toolsOnly.textContent.includes("vault_search"));
    assert.ok(!toolsOnly.textContent.includes("Secret thought"));

    const thoughtOnly = renderWorkTimeline({
      steps: [{ name: "vault_search", status: "ok" }],
      reasoning: "Visible thought",
      visibility: "thought",
    });
    assert.ok(thoughtOnly.textContent.includes("Visible thought"));
    assert.ok(!thoughtOnly.textContent.includes("vault_search"));

    assert.equal(
      renderWorkTimeline({
        steps: [{ name: "vault_search", status: "ok" }],
        reasoning: "Hidden thought",
        visibility: "none",
      }),
      null,
    );
  });
});

test("app.js registers reasoning_delta and turn_round SSE events and sw.js caches chat_work.js", () => {
  const appSrc = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appSrc.includes('"reasoning_delta"'), "expected reasoning_delta in SSE_EVENT_TYPES");
  assert.ok(appSrc.includes('"turn_round"'), "expected turn_round in SSE_EVENT_TYPES");
  const swSrc = fs.readFileSync(new URL("./web/sw.js", import.meta.url), "utf8");
  assert.ok(swSrc.includes('"/assets/chat_work.js"'), "expected sw.js APP_SHELL to include /assets/chat_work.js");
});

test("renderWorkTimeline collapses multiple sandboxRuns into one closed disclosure", async () => {
  await withMockDOM(() => {
    const runs = [
      { data: { lang: "python", exit_code: 0, duration_ms: 262, code: "print(1)", tool_calls: 1 } },
      { data: { lang: "python", exit_code: 1, duration_ms: 260, code: "bad()", stderr: "err" } },
      { data: { lang: "python", exit_code: 0, duration_ms: 1200, code: "print(3)", tool_calls: 2 } },
    ];
    const timeline = renderWorkTimeline({
      sandboxRuns: runs,
      renderSandboxRun: renderSandboxRunCard,
      visibility: "all",
      open: false,
    });
    assert.equal(timeline.tagName, "DETAILS");
    assert.equal(timeline.hasAttribute("open"), false);
    const summary = timeline.children[0];
    assert.ok(summary.textContent.includes("3 Python runs"), `expected '3 Python runs', got ${summary.textContent}`);
    assert.ok(summary.textContent.includes("1 failed"), `expected '1 failed' badge, got ${summary.textContent}`);
    const body = timeline.children[1];
    assert.equal(body.children.length, 1);
    assert.equal(body.children[0].className, "work-sandbox-runs");
    assert.equal(body.children[0].children.length, 3);
    assert.ok(body.children[0].children.every((c) => c.className === "sandbox-run-card"));

    assert.equal(
      renderWorkTimeline({ sandboxRuns: runs, renderSandboxRun: renderSandboxRunCard, visibility: "none" }),
      null,
    );
    assert.equal(
      renderWorkTimeline({ sandboxRuns: runs, renderSandboxRun: renderSandboxRunCard, visibility: "thought" }),
      null,
    );
  });
});

test("app.css renders assistant messages flat/borderless and widens chat column to 960px", () => {
  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  const assistantBlock = css.slice(css.indexOf(".chat-msg-assistant {"), css.indexOf(".chat-msg-assistant.chat-msg-first"));
  assert.ok(assistantBlock.includes("background: transparent;"), "expected borderless transparent assistant message");
  assert.ok(assistantBlock.includes("border: none;"), "expected no outer card border on assistant message");
  const innerBlock = css.slice(css.indexOf(".chat-messages-inner {"), css.indexOf(".chat-msg-group {"));
  assert.ok(innerBlock.includes("max-width: 960px;"), "expected wider 960px chat column");
});

test("A2UI surface deduplicates root card title, classifies metric/action rows, and renders empty states", async () => {
  await withMockDOM(() => {
    const sent = [];
    const surface = {
      version: "v0.9",
      root: "cardRoot",
      components: [
        { id: "cardRoot", component: "Card", child: "col" },
        { id: "col", component: "Column", children: ["dupTitle", "metricsRow", "tbl", "actsRow"] },
        { id: "dupTitle", component: "Text", text: "Deploy Summary", variant: "h4" },
        { id: "metricsRow", component: "Row", children: ["m1", "m2"] },
        { id: "m1", component: "Metric", label: "Latency", value: "120ms" },
        { id: "m2", component: "Metric", label: "Errors", value: "0", tone: "ok" },
        { id: "tbl", component: "Table", columns: ["Name", "State"], rows: [], rowAction: { prompt: "Inspect {{ Name }}" } },
        { id: "actsRow", component: "Row", children: ["b1", "b2"] },
        { id: "b1", component: "Button", label: "Retry", action: { prompt: "Retry" } },
        { id: "b2", component: "Button", label: "Details", action: { prompt: "Details" } },
      ],
    };

    const node = renderA2UISurface(surface, "Deploy Summary", (p) => sent.push(p));
    const findByClass = (rootNode, cls, acc = []) => {
      if (rootNode.classList && rootNode.classList.contains(cls)) acc.push(rootNode);
      for (const c of rootNode.children || []) findByClass(c, cls, acc);
      return acc;
    };
    const titles = findByClass(node, "gen-widget-title");
    assert.equal(titles.length, 1);
    const h4s = findByClass(node, "a2ui-text-h4");
    assert.equal(h4s.length, 0, "expected duplicate leading card heading to be omitted");

    const flatCard = node.querySelector(".a2ui-card-flat");
    assert.ok(flatCard, "expected un-toned root Card to receive a2ui-card-flat");
    assert.ok(node.querySelector(".a2ui-metrics-row"), "expected metric Row to receive a2ui-metrics-row");
    assert.ok(node.querySelector(".a2ui-actions-row"), "expected button Row to receive a2ui-actions-row");
    assert.ok(node.querySelector(".a2ui-table-empty"), "expected empty Table to render .a2ui-table-empty");
    assert.match(node.textContent, /No rows/);

    // Clickable row supports keyboard activation via Enter.
    const clickableSurface = {
      root: "t",
      components: [
        { id: "t", component: "Table", columns: ["service"], rows: [{ service: "api" }], rowAction: { prompt: "Check {{ service }}" } },
      ],
    };
    const tblNode = renderA2UISurface(clickableSurface, "", (p) => sent.push(p));
    const rowEl = tblNode.querySelector(".a2ui-table-row-clickable");
    assert.ok(rowEl);
    assert.equal(rowEl.getAttribute("role"), "button");
    assert.equal(rowEl.getAttribute("tabindex"), "0");
    for (const fn of rowEl.listeners.get("keydown") || []) {
      fn({ key: "Enter", preventDefault() {} });
    }
    assert.deepEqual(sent, ["Check api"]);
  });
});

test("renderWidgetNode renders loading/empty states and app.css enforces mobile generative UI polish", async () => {
  await withMockDOM(() => {
    const htmlCard = renderWidgetNode({ kind: "html", title: "Live Chart", html: "<div>hi</div>" }, () => {});
    assert.ok(htmlCard.classList.contains("is-loading"));
    assert.ok(htmlCard.querySelector(".gen-widget-loading"));
    const frame = htmlCard.querySelector(".gen-widget-frame");
    frame._fleetAck();
    assert.equal(htmlCard.classList.contains("is-loading"), false);
    assert.equal(htmlCard.querySelector(".gen-widget-loading"), null);

    const emptyHtml = renderWidgetNode({ kind: "html", title: "Empty Chart", html: "" }, () => {});
    assert.ok(emptyHtml.querySelector(".a2ui-empty"));

    for (const w of [
      { kind: "markdown", data: "" },
      { kind: "choices", data: { choices: [] } },
      { kind: "key_value", data: {} },
      { kind: "agents", data: { agents: [] } },
      { kind: "agenda", data: { items: [] } },
      { kind: "files", data: { files: [] } },
    ]) {
      const node = renderWidgetNode(w, () => {});
      assert.ok(node.querySelector(".a2ui-empty"), `expected empty state for widget kind ${w.kind}`);
    }
  });

  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  assert.match(css, /\.a2ui-table-wrap\s*\{[^}]*overflow-x:\s*auto;/);
  assert.match(css, /\.chat-table-wrap\s*\{[^}]*overflow-x:\s*auto;/);
  assert.match(css, /\.a2ui-metrics-row\s*\{[^}]*display:\s*grid;/);
  assert.match(css, /@media\s*\(max-width:\s*768px\)\s*\{[\s\S]*\.a2ui-tab-btn\s*\{[^}]*min-height:\s*40px;/);
  assert.match(css, /@media\s*\(max-width:\s*768px\)\s*\{[\s\S]*\.a2ui-input\s*\{[^}]*min-height:\s*42px;[^}]*font-size:\s*16px;/);
});

test("topic title badges clip overflowing text and wrap labels in .topic-pill-title", () => {
  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  const streamJS = fs.readFileSync(new URL("./web/chat_stream.js", import.meta.url), "utf8");
  const msgJS = fs.readFileSync(new URL("./web/chat_messages.js", import.meta.url), "utf8");

  assert.match(css, /\.chat-msg-head\s*\{[^}]*min-width:\s*0;/);
  assert.match(css, /\.topic-pill\s*\{[^}]*max-width:\s*min\(240px,\s*100%\);[^}]*min-width:\s*0;[^}]*overflow:\s*hidden;/);
  assert.match(css, /\.topic-pill-title\s*\{[^}]*min-width:\s*0;[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.chat-stream-topic\s*\{[^}]*overflow:\s*hidden;/);
  assert.match(css, /\.ws-topic-pill\s*\{[^}]*overflow:\s*hidden;/);

  assert.match(streamJS, /className:\s*"topic-pill small chat-activity-topic"[\s\S]*?className:\s*"topic-pill-title"/);
  assert.match(streamJS, /topicBadgeLabel\s*=\s*el\("span",\s*\{\s*className:\s*"topic-pill-title"\s*\}\)/);
  assert.match(msgJS, /className:\s*"topic-split-chip"[\s\S]*?className:\s*"topic-pill-title"/);
  assert.match(msgJS, /title:\s*`\$\{top\.title \|\| top\.slug\} \(\$\$\{top\.slug\}\) — click for topic actions`/);
});

test("app.css defines design tokens and polishes shared console and generative UI components", () => {
  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  for (const token of ["--border-subtle", "--shadow-sm", "--shadow-md", "--shadow-btn", "--focus-ring", "--surface-glass"]) {
    assert.ok(css.includes(token), `expected design token ${token} in app.css`);
  }
  assert.match(css, /\.btn\s*\{[^}]*box-shadow:\s*var\(--shadow-btn\);/);
  assert.match(css, /\.card\s*\{[^}]*border-radius:\s*12px;[^}]*box-shadow:\s*var\(--shadow-sm\);/s);
  assert.match(css, /\.a2ui-tab-bar\s*\{[^}]*border-radius:\s*10px;[^}]*background:\s*var\(--surface-alt\);/s);
  assert.match(css, /\.a2ui-metric-ok\s*\{[^}]*background:\s*color-mix\(/s);
  assert.match(css, /\.a2ui-slider::-webkit-slider-thumb\s*\{[^}]*background:\s*var\(--accent\);/s);
});

test("renderChat displays optimistic pending user bubble immediately, reconciles on server confirm, and supports retry/remove on failure", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;

    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    const winListeners = new Map();
    globalThis.window = {
      innerWidth: 420,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        const list = winListeners.get(t) || [];
        winListeners.set(t, list.filter((f) => f !== fn));
      },
      scrollTo: () => {},
      navigator: {},
    };

    const serverMessages = [];
    let nextMsgID = 100;
    let deferredPost = null;
    let postBehavior = "defer";

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? "OK" : "Error",
        text: async () => JSON.stringify(body),
      });
      if (method === "GET" && url === "/v1/assistant/channels") {
        return jsonResp(200, { channels: [{ id: "general", title: "General" }] });
      }
      if (method === "GET" && url === "/v1/assistant/status") {
        return jsonResp(200, { config: { configured: true, default_model: "haiku" } });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/topics")) {
        return jsonResp(200, { channel: "all", topics: [] });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/messages")) {
        return jsonResp(200, { channel: "general", messages: serverMessages.slice(), topics: [], active_runs: [], queued_count: 0 });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/approvals")) {
        return jsonResp(200, { approvals: [] });
      }
      if (method === "GET" && url === "/v1/assistant/location") {
        return jsonResp(200, { available: false });
      }
      if (method === "POST" && url === "/v1/assistant/messages") {
        const body = JSON.parse(init.body || "{}");
        if (postBehavior === "fail") {
          return jsonResp(502, { error: "upstream timeout" });
        }
        const confirm = () => {
          const saved = {
            id: ++nextMsgID,
            channel_id: body.channel || "general",
            topic_id: body.topic_id || "",
            role: "user",
            content: body.content,
            source: "web",
            created_at: "2026-12-07T05:00:00Z",
          };
          serverMessages.push(saved);
          return jsonResp(202, { message: saved, event: { id: 1 } });
        };
        if (postBehavior === "defer") {
          return new Promise((resolve) => {
            deferredPost = () => resolve(confirm());
          });
        }
        return confirm();
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const main = doc.createElement("main");
      const ac = new AbortController();
      await renderChat(main, { signal: ac.signal }, "general");

      const textarea = main.querySelector(".chat-input");
      const msgItems = main.querySelector(".chat-msg-group");
      assert.ok(textarea && msgItems, "expected chat composer and message container");

      // Plain Enter does NOT submit.
      textarea.value = "hello line 1";
      let enterPrevented = false;
      for (const fn of textarea.listeners.get("keydown") || []) {
        fn({ key: "Enter", shiftKey: false, preventDefault() { enterPrevented = true; } });
      }
      assert.equal(enterPrevented, false, "plain Enter must not prevent newline");
      assert.equal(msgItems.children.length, 0);

      // Shift+Enter sends and appends optimistic pending bubble BEFORE POST resolves.
      textarea.value = "hello optimistic";
      let shiftPrevented = false;
      for (const fn of textarea.listeners.get("keydown") || []) {
        fn({ key: "Enter", shiftKey: true, preventDefault() { shiftPrevented = true; } });
      }
      assert.equal(shiftPrevented, true, "Shift+Enter must prevent default and send");
      assert.equal(textarea.value, "");

      // Allow microtasks up to fetch start so deferredPost is registered, while POST is still pending.
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(msgItems.children.length, 1, "expected optimistic message to appear immediately while POST is pending");
      assert.ok(msgItems.children[0].classList.contains("chat-msg-pending"));
      assert.match(msgItems.children[0].textContent, /hello optimistic/);
      assert.match(msgItems.children[0].textContent, /Sending…/);

      // Resolve POST and verify optimistic bubble transitions to confirmed without duplicate.
      deferredPost();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(msgItems.children.length, 1, "expected no duplicate after server confirm");
      assert.equal(msgItems.children[0].classList.contains("chat-msg-pending"), false);
      assert.equal(msgItems.children[0].dataset.msgId, "101");

      // Failing send shows failed state with Retry and Remove; Retry succeeds cleanly.
      postBehavior = "fail";
      textarea.value = "retry me";
      for (const fn of textarea.listeners.get("keydown") || []) {
        fn({ key: "Enter", shiftKey: true, preventDefault() {} });
      }
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(msgItems.children.length, 2);
      const failedNode = msgItems.children[1];
      assert.ok(failedNode.classList.contains("chat-msg-failed"));
      assert.match(failedNode.textContent, /upstream timeout/);

      // Click Retry now with immediate success.
      postBehavior = "ok";
      const failBtns = walkNodes(failedNode, (n) => n.tagName === "BUTTON" && n.classList.contains("chat-msg-fail-btn"));
      assert.equal(failBtns.length, 2);
      failBtns[0].click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(msgItems.children.length, 2, "expected retried message to confirm without duplicate");
      assert.equal(msgItems.children[1].classList.contains("chat-msg-failed"), false);
      assert.equal(msgItems.children[1].dataset.msgId, "102");

      // Failing send can also be removed cleanly.
      postBehavior = "fail";
      textarea.value = "drop me";
      for (const fn of textarea.listeners.get("keydown") || []) {
        fn({ key: "Enter", shiftKey: true, preventDefault() {} });
      }
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(msgItems.children.length, 3);
      const removeBtn = walkNodes(msgItems.children[2], (n) => n.tagName === "BUTTON" && n.textContent === "Remove")[0];
      assert.ok(removeBtn);
      removeBtn.click();
      assert.equal(msgItems.children.length, 2);

      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
    } finally {
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
      globalThis.fetch = prevFetch;
    }
  });
});

test("buildReadReceiptPayload deduplicates watermarks, topic message IDs, approvals, and outbox IDs", () => {
  const ack = createReceiptAckState();

  // Unfocused channel view sends monotonic channel watermark and approvals.
  const first = buildReadReceiptPayload(
    { channelID: "general", upToMessageID: 15, approvalIDs: ["apr-1", "apr-1"] },
    ack,
  );
  assert.deepEqual(first.payload, {
    source: "web",
    channel_id: "general",
    up_to_message_id: 15,
    approval_ids: ["apr-1"],
  });
  ack.channelWatermark.set("general", first.newWatermark);
  for (const id of first.newAprs) ack.approvalIDs.add(id);

  // Repeating same watermark and approval produces null (no duplicate POST).
  assert.equal(buildReadReceiptPayload({ channelID: "general", upToMessageID: 12, approvalIDs: ["apr-1"] }, ack), null);

  // Topic-focused view sends explicit message_ids above watermark without advancing channel watermark.
  const topicView = buildReadReceiptPayload(
    { channelID: "general", topicID: "t-1", messageIDs: [10, 15, 22, 25], approvalIDs: ["apr-2"] },
    ack,
  );
  assert.deepEqual(topicView.payload, {
    source: "web",
    channel_id: "general",
    topic_id: "t-1",
    message_ids: [22, 25],
    approval_ids: ["apr-2"],
  });
  for (const id of topicView.newMsgs) ack.messageIDs.add(id);
  for (const id of topicView.newAprs) ack.approvalIDs.add(id);

  // Outbox IDs deduplicate independently.
  const outboxReq = buildReadReceiptPayload({ channelID: "briefing", outboxIDs: [9, 9, 0] }, ack);
  assert.deepEqual(outboxReq.payload, {
    source: "web",
    channel_id: "briefing",
    outbox_ids: [9],
  });
  for (const id of outboxReq.newOutbox) ack.outboxIDs.add(id);
  assert.equal(buildReadReceiptPayload({ channelID: "briefing", outboxIDs: [9] }, ack), null);
});

test("web UI modules wire read receipts and activity-gated presence", () => {
  const libJS = fs.readFileSync(new URL("./web/lib.js", import.meta.url), "utf8");
  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  const chatJS = fs.readFileSync(new URL("./web/chat.js", import.meta.url), "utf8");
  const inboxJS = fs.readFileSync(new URL("./web/inbox.js", import.meta.url), "utf8");

  assert.ok(libJS.includes("/v1/assistant/receipts"), "expected lib.js to post receipts");
  assert.ok(appJS.includes("/v1/assistant/presence") && appJS.includes("initUserActivityTracking"), "expected app.js to wire presence and activity tracking");
  assert.ok(appJS.includes("sendReadReceipt"), "expected app.js to emit outbox read receipts");
  assert.ok(chatJS.includes("emitVisibleChatReceipts") && chatJS.includes("sendReadReceipt"), "expected chat.js to emit message and approval receipts");
  assert.ok(inboxJS.includes("emitVisibleInboxReceipts") && inboxJS.includes("sendReadReceipt"), "expected inbox.js to emit approval receipts");
});

test("topic color helpers hash deterministically, persist user overrides, and apply data-topic-tone", async () => {
  assert.equal(TOPIC_COLOR_PALETTE.length, 10);
  assert.equal(topicToneIndex(""), -1);
  assert.equal(topicToneIndex("   "), -1);

  const t1 = topicToneIndex("top-alpha");
  const t2 = topicToneIndex("top-alpha");
  assert.equal(t1, t2);
  assert.ok(t1 >= 0 && t1 < TOPIC_COLOR_PALETTE.length);

  const store = new Map();
  const fakeStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  };

  assert.equal(loadTopicToneOverride("top-alpha", fakeStorage), -1);
  assert.equal(resolveTopicTone("top-alpha", fakeStorage), t1);

  const picked = (t1 + 3) % TOPIC_COLOR_PALETTE.length;
  assert.equal(saveTopicToneOverride("top-alpha", picked, fakeStorage), picked);
  assert.equal(loadTopicToneOverride("top-alpha", fakeStorage), picked);
  assert.equal(resolveTopicTone("top-alpha", fakeStorage), picked);

  // Invalid stored values fall back to deterministic hash.
  store.set("fleet_topic_color:top-alpha", "999");
  assert.equal(loadTopicToneOverride("top-alpha", fakeStorage), -1);
  assert.equal(resolveTopicTone("top-alpha", fakeStorage), t1);

  // Clearing override restores deterministic hash.
  assert.equal(saveTopicToneOverride("top-alpha", null, fakeStorage), -1);
  assert.equal(resolveTopicTone("top-alpha", fakeStorage), t1);

  await withMockDOM(() => {
    const node = el("div", { className: "chat-msg-assistant" });
    assert.equal(applyTopicTone(node, "top-alpha", fakeStorage), t1);
    assert.equal(node.dataset.topicTone, String(t1));
    assert.equal(applyTopicTone(node, "", fakeStorage), -1);
    assert.equal(node.dataset.topicTone, undefined);

    const drawer = createTopicsDrawer({});
    drawer.update({
      channel: "general",
      topics: [
        { id: "top-alpha", slug: "alpha", title: "Alpha", status: "ongoing", updated_at: new Date().toISOString() },
        { id: "top-beta", slug: "beta", title: "Beta", status: "ongoing", updated_at: new Date().toISOString() },
      ],
      focusedTopicID: "",
    });
    const cards = [];
    const walk = (n) => {
      if (n.classList && n.classList.contains("topic-card")) cards.push(n);
      for (const c of n.children || []) walk(c);
    };
    walk(drawer.drawerEl);
    assert.equal(cards.length, 2);
    assert.equal(cards[0].dataset.topicTone, String(topicToneIndex("top-alpha")));
    assert.equal(cards[1].dataset.topicTone, String(topicToneIndex("top-beta")));
  });
});

test("renderChat applies deterministic topic tones across responses, pills, and focus bar, and updates on color override", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;

    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    globalThis.window = {
      innerWidth: 1280,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: () => {},
      removeEventListener: () => {},
      scrollTo: () => {},
      navigator: {},
    };

    const topics = [
      { id: "topic-a", slug: "deploy", title: "Deploy", status: "ongoing", attention_state: "open", updated_at: "2026-12-07T10:00:00Z" },
      { id: "topic-b", slug: "billing", title: "Billing", status: "ongoing", attention_state: "open", updated_at: "2026-12-07T09:59:00Z" },
    ];
    const messages = [
      { id: 1, channel_id: "general", topic_id: "topic-a", role: "user", content: "Deploy status?", created_at: "2026-12-07T10:00:00Z" },
      { id: 2, channel_id: "general", topic_id: "topic-a", role: "assistant", content: "Green.", model: "haiku", created_at: "2026-12-07T10:00:02Z" },
      { id: 3, channel_id: "general", topic_id: "topic-b", role: "assistant", content: "Invoice paid.", model: "haiku", created_at: "2026-12-07T10:00:05Z" },
      { id: 4, channel_id: "general", topic_id: "", role: "assistant", content: "Unassigned note.", model: "haiku", created_at: "2026-12-07T10:00:06Z" },
    ];

    globalThis.fetch = async (url) => {
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? "OK" : "Error",
        text: async () => JSON.stringify(body),
      });
      if (url === "/v1/assistant/channels") {
        return jsonResp(200, { channels: [{ id: "general", title: "General" }] });
      }
      if (url === "/v1/assistant/status") {
        return jsonResp(200, { config: { configured: true, default_model: "haiku" } });
      }
      if (url.startsWith("/v1/assistant/topics")) {
        return jsonResp(200, { channel: "all", topics });
      }
      if (url.startsWith("/v1/assistant/messages")) {
        return jsonResp(200, { channel: "general", messages, topics, active_runs: [], queued_count: 0 });
      }
      if (url.startsWith("/v1/assistant/approvals")) {
        return jsonResp(200, { approvals: [] });
      }
      if (url === "/v1/assistant/location") {
        return jsonResp(200, { available: false });
      }
      throw new Error(`unexpected fetch: ${url}`);
    };

    try {
      const root = doc.createElement("div");
      renderChat(root, { sub: "general", navigate: () => {} });
      await new Promise((r) => setTimeout(r, 0));
      await new Promise((r) => setTimeout(r, 0));

      const walkNodes = (n, pred, acc = []) => {
        if (pred(n)) acc.push(n);
        for (const c of n.children || []) walkNodes(c, pred, acc);
        return acc;
      };
      const msgItems = walkNodes(root, (n) => n.classList.contains("chat-msg-group"))[0];
      assert.equal(msgItems.children.length, 4);

      const expectedA = String(topicToneIndex("topic-a"));
      const expectedB = String(topicToneIndex("topic-b"));

      // User message bubble stays user-styled, while its topic pill receives topic tone.
      const userMsg = msgItems.children[0];
      assert.equal(userMsg.dataset.topicTone, undefined);
      const userPill = walkNodes(userMsg, (n) => n.classList.contains("topic-pill"))[0];
      assert.equal(userPill.dataset.topicTone, expectedA);

      // Assistant messages receive topic tone matching their topic_id; unassigned has none.
      const asstA = msgItems.children[1];
      const asstB = msgItems.children[2];
      const asstUnassigned = msgItems.children[3];
      assert.equal(asstA.dataset.topicTone, expectedA);
      assert.equal(asstB.dataset.topicTone, expectedB);
      assert.equal(asstUnassigned.dataset.topicTone, undefined);
      assert.equal(walkNodes(asstA, (n) => n.classList.contains("topic-pill"))[0].dataset.topicTone, expectedA);

      // Open topic popover and pick an explicit color override for topic-a.
      const asstAPill = walkNodes(asstA, (n) => n.classList.contains("topic-pill"))[0];
      asstAPill.click();
      const newTone = (Number(expectedA) + 4) % TOPIC_COLOR_PALETTE.length;
      const swatch = walkNodes(
        asstA,
        (n) => n.classList.contains("topic-color-swatch") && n.dataset.topicTone === String(newTone),
      )[0];
      assert.ok(swatch, "expected color swatch button inside topic popover");
      swatch.click();

      // Re-rendered user pill and assistant bubble both reflect the new tone immediately.
      assert.equal(msgItems.children[1].dataset.topicTone, String(newTone));
      assert.equal(walkNodes(msgItems.children[0], (n) => n.classList.contains("topic-pill"))[0].dataset.topicTone, String(newTone));

      // Focus topic-a and verify focusBar inherits the active topic tone.
      const updatedPill = walkNodes(msgItems.children[1], (n) => n.classList.contains("topic-pill"))[0];
      updatedPill.click();
      const focusItem = walkNodes(msgItems.children[1], (n) => n.classList.contains("topic-popover-item") && n.textContent === "Focus this topic")[0];
      assert.ok(focusItem);
      focusItem.click();
      await new Promise((r) => setTimeout(r, 0));
      const focusBar = walkNodes(root, (n) => n.classList.contains("topic-focus-bar"))[0];
      assert.equal(focusBar.dataset.topicTone, String(newTone));

      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
    } finally {
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
      globalThis.fetch = prevFetch;
    }
  });
});

test("app.css defines 10 light/dark topic accent tokens and touch-friendly popover swatches", () => {
  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  for (let i = 0; i < 10; i++) {
    assert.ok(css.includes(`[data-topic-tone="${i}"]`), `expected [data-topic-tone="${i}"] in app.css`);
    assert.ok(css.includes(`:root[data-theme="dark"] [data-topic-tone="${i}"]`), `expected dark theme token ${i} in app.css`);
  }
  assert.match(css, /\.chat-msg-assistant\[data-topic-tone\]\s*\{[^}]*border-left:\s*3px solid var\(--topic-accent\);/);
  assert.match(css, /\.topic-pill\[data-topic-tone\]\s*\{[^}]*color:\s*var\(--topic-text\);/);
  assert.match(css, /\.topic-focus-bar\[data-topic-tone\]\s*\{[^}]*border-left:\s*4px solid var\(--topic-accent\);/);
  assert.match(css, /@media\s*\(max-width:\s*768px\)\s*\{[\s\S]*\.topic-color-swatch\s*\{[^}]*width:\s*40px;[^}]*height:\s*40px;/);
});

test("renderChat dismisses HITL approval prompt on Approve, 409 conflict, and SSE approval_decided, and keeps on error", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;

    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    const winListeners = new Map();
    let overviewRefreshCount = 0;
    globalThis.window = {
      innerWidth: 1280,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        const list = winListeners.get(t) || [];
        winListeners.set(t, list.filter((f) => f !== fn));
      },
      dispatchEvent: (ev) => {
        if (ev && ev.type === "fleet-overview-refresh") {
          overviewRefreshCount += 1;
        }
        for (const fn of winListeners.get(ev.type) || []) {
          fn(ev);
        }
        return true;
      },
      scrollTo: () => {},
      navigator: {},
    };

    let serverApprovals = [
      { id: "apr-1", channel_id: "general", tool_name: "vault_write", summary: "Write note 1", risk_level: "vault_write", status: "pending", args_json: "{}" },
      { id: "apr-2", channel_id: "general", tool_name: "vault_write", summary: "Write note 2", risk_level: "vault_write", status: "pending", args_json: "{}" },
      { id: "apr-3", channel_id: "general", tool_name: "vault_write", summary: "Write note 3", risk_level: "vault_write", status: "pending", args_json: "{}" },
    ];
    let decideMode = "ok_even_if_reload_fails";
    let failReload = false;

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? "OK" : "Error",
        text: async () => JSON.stringify(body),
      });
      if (method === "GET" && url === "/v1/assistant/channels") {
        return jsonResp(200, { channels: [{ id: "general", title: "General" }] });
      }
      if (method === "GET" && url === "/v1/assistant/status") {
        return jsonResp(200, { config: { configured: true, default_model: "haiku" } });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/topics")) {
        return jsonResp(200, { channel: "all", topics: [] });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/messages")) {
        if (failReload) {
          return jsonResp(503, { error: "temporary reload failure" });
        }
        return jsonResp(200, { channel: "general", messages: [], topics: [], active_runs: [], queued_count: 0 });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/approvals")) {
        // Deliberately keep returning stale apr-1 when decideMode is ok_even_if_reload_fails to verify local dismissal sticks.
        return jsonResp(200, { approvals: serverApprovals.slice() });
      }
      if (method === "GET" && url === "/v1/assistant/location") {
        return jsonResp(200, { available: false });
      }
      if (method === "POST" && url.startsWith("/v1/assistant/approvals/") && url.endsWith("/decide")) {
        if (decideMode === "error_500") {
          return jsonResp(500, { error: "backend unavailable" });
        }
        if (decideMode === "conflict_409") {
          return jsonResp(409, { error: "approval not found or already decided" });
        }
        failReload = true;
        return jsonResp(200, { approval: { id: "apr-1", status: "approved" } });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const root = doc.createElement("div");
      const ac = new AbortController();
      await renderChat(root, { signal: ac.signal, navigate: () => {} }, "general");

      const walkNodes = (n, pred, acc = []) => {
        if (pred(n)) acc.push(n);
        for (const c of n.children || []) walkNodes(c, pred, acc);
        return acc;
      };
      const cards = () => walkNodes(root, (n) => n.classList.contains("approval-card"));
      assert.equal(cards().length, 3);

      // 1. Approve apr-1: card must dismiss immediately even when subsequent reload fails.
      const apr1ApproveBtn = walkNodes(cards()[0], (n) => n.tagName === "BUTTON" && n.textContent === "Approve")[0];
      apr1ApproveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(cards().length, 2, "expected apr-1 card to dismiss immediately even if reload fails");
      assert.ok(!cards().some((c) => c.textContent.includes("Write note 1")));
      assert.ok(overviewRefreshCount >= 1, "expected fleet-overview-refresh dispatched");

      // 2. Genuine 500 error keeps apr-2 visible and re-enables buttons.
      failReload = false;
      decideMode = "error_500";
      const apr2ApproveBtn = walkNodes(cards()[0], (n) => n.tagName === "BUTTON" && n.textContent === "Approve")[0];
      apr2ApproveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(cards().length, 2, "expected card to remain on 500 error");
      assert.equal(apr2ApproveBtn.disabled, false, "expected Approve button re-enabled after 500 error");

      // 3. 409 Conflict ("already decided") dismisses apr-2 immediately.
      decideMode = "conflict_409";
      serverApprovals = serverApprovals.filter((a) => a.id !== "apr-2");
      apr2ApproveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(cards().length, 1, "expected apr-2 card to dismiss on 409 already decided");

      // 4. SSE approval_decided dismisses apr-3 immediately for other connected clients/tabs.
      serverApprovals = [];
      for (const fn of winListeners.get("fleet-sse") || []) {
        fn({ detail: { type: "approval_decided", payload: { channel_id: "general", data: { id: "apr-3", status: "approved" } } } });
      }
      assert.equal(cards().length, 0, "expected apr-3 card to dismiss immediately on SSE approval_decided");
      ac.abort();
      await new Promise((r) => setTimeout(r, 0));

      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
    } finally {
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
      globalThis.fetch = prevFetch;
    }
  });
});

test("renderInbox dismisses approval card immediately on Approve and SSE approval_decided", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.body = doc.createElement("body");
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevFetch = globalThis.fetch;
    const winListeners = new Map();
    globalThis.window = {
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        const list = winListeners.get(t) || [];
        winListeners.set(t, list.filter((f) => f !== fn));
      },
      dispatchEvent: () => true,
      navigator: {},
    };

    let failAttentionRefresh = false;
    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? "OK" : "Error",
        text: async () => JSON.stringify(body),
      });
      if (method === "GET" && url === "/v1/assistant/attention") {
        if (failAttentionRefresh) {
          return jsonResp(503, { error: "attention refresh failed" });
        }
        return jsonResp(200, {
          agents: [],
          topics: [],
          approvals: [
            { id: "inb-1", channel_id: "general", tool_name: "vault_write", summary: "Inbox approval 1", created_at: "2026-12-07T10:00:00Z" },
            { id: "inb-2", channel_id: "general", tool_name: "vault_write", summary: "Inbox approval 2", created_at: "2026-12-07T10:00:01Z" },
          ],
          mutes: [],
          notify_jobs: [],
          counts: { total: 2, waiting_agents: 0, idle_agents: 0, topics: 0, approvals: 2 },
        });
      }
      if (method === "POST" && url === "/v1/assistant/approvals/inb-1/decide") {
        failAttentionRefresh = true;
        return jsonResp(200, { approval: { id: "inb-1", status: "approved" } });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const root = doc.createElement("div");
      const ac = new AbortController();
      await renderInbox(root, { signal: ac.signal, navigate: () => {} }, "approvals");

      const walkNodes = (n, pred, acc = []) => {
        if (pred(n)) acc.push(n);
        for (const c of n.children || []) walkNodes(c, pred, acc);
        return acc;
      };
      const cards = () => walkNodes(root, (n) => n.classList.contains("inbox-card"));
      assert.equal(cards().length, 2);

      const approveBtn = walkNodes(cards()[0], (n) => n.tagName === "BUTTON" && n.textContent === "Approve")[0];
      approveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(cards().length, 1, "expected inb-1 to dismiss immediately even if /attention fails");
      assert.ok(!cards()[0].textContent.includes("Inbox approval 1"));

      for (const fn of winListeners.get("fleet-sse") || []) {
        fn({ detail: { type: "approval_decided", payload: { data: { id: "inb-2", status: "approved" } } } });
      }
      assert.equal(cards().length, 0, "expected inb-2 to dismiss immediately on SSE approval_decided");
      ac.abort();
      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
      await new Promise((r) => setTimeout(r, 0));
    } finally {
      globalThis.window = prevWin;
      globalThis.fetch = prevFetch;
    }
  });
});

test("loadChatDrawerPrefs persists open state on desktop and starts tucked away on mobile", () => {
  const mem = new Map();
  const storage = {
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => mem.set(k, String(v)),
  };

  assert.deepEqual(loadChatDrawerPrefs(storage, 1280), { open: false, tab: "topics" });
  saveChatDrawerOpen(true, storage);
  saveChatDrawerTab("sessions", storage);
  assert.equal(mem.get(CHAT_DRAWER_OPEN_STORAGE_KEY), "1");
  assert.equal(mem.get(CHAT_DRAWER_TAB_STORAGE_KEY), "sessions");

  // Desktop (>= 1100px) restores both open and tab; Pixel 10 (412px) starts closed while keeping tab.
  assert.deepEqual(loadChatDrawerPrefs(storage, 1280), { open: true, tab: "sessions" });
  assert.deepEqual(loadChatDrawerPrefs(storage, 412), { open: false, tab: "sessions" });
});

test("unified createTopicsDrawer switches between Topics and Sessions tabs cleanly", async () => {
  await withMockDOM((doc) => {
    const sessRoot = doc.createElement("div");
    sessRoot.className = "sessions-drawer-pane hidden";
    let activations = 0;
    let spawnClicks = 0;
    let tabEvents = [];
    const drawer = createTopicsDrawer({
      sessionsPane: {
        rootEl: sessRoot,
        onActivate: () => {
          activations++;
        },
        onToggleSpawn: () => {
          spawnClicks++;
        },
        isSpawnOpen: () => false,
      },
      initialTab: "topics",
      onTabChange: (t) => tabEvents.push(t),
    });

    assert.equal(drawer.getActiveTab(), "topics");
    assert.equal(sessRoot.classList.contains("hidden"), true);
    drawer.setOpen(true);
    assert.equal(activations, 0);

    drawer.setActiveTab("sessions");
    assert.equal(drawer.getActiveTab(), "sessions");
    assert.equal(sessRoot.classList.contains("hidden"), false);
    assert.equal(activations, 1);
    assert.deepEqual(tabEvents, ["sessions"]);

    const spawnBtn = walkNodes(drawer.drawerEl, (n) => n.tagName === "BUTTON" && n.textContent === "+ Spawn")[0];
    assert.ok(spawnBtn);
    assert.equal(spawnBtn.classList.contains("hidden"), false);
    spawnBtn.click();
    assert.equal(spawnClicks, 1);

    drawer.setSessionsBadge({ count: 2, tone: "needs" });
    const tabBtns = walkNodes(drawer.drawerEl, (n) => n.classList && n.classList.contains("drawer-tab"));
    assert.equal(tabBtns.length, 2);
    assert.match(tabBtns[1].textContent, /Sessions2/);
  });
});

test("deep-link resolver, ask-in-chat prompt, badge summary, follow-up hints, and filters", () => {
  assert.equal(detectClientPlatform({ userAgent: "Mozilla/5.0 (Linux; Android 15; Pixel 10)", platform: "Linux aarch64", maxTouchPoints: 5 }), "android");
  assert.equal(detectClientPlatform({ userAgent: "Mozilla/5.0 (iPad; CPU OS 18_2 like Mac OS X)", platform: "iPad", maxTouchPoints: 5 }), "ios");
  assert.equal(detectClientPlatform({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 5 }), "ios");
  assert.equal(detectClientPlatform({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 0 }), "macos");
  assert.equal(detectClientPlatform({ userAgent: "Mozilla/5.0 (X11; Linux x86_64)", platform: "Linux x86_64", maxTouchPoints: 0 }), "other");

  assert.equal(sanitizeExternalHref("https://claude.ai/code/session_1"), "https://claude.ai/code/session_1");
  assert.equal(sanitizeExternalHref("ssh://10.213.0.2"), "ssh://10.213.0.2");
  assert.equal(sanitizeExternalHref("rex://"), "rex://");
  assert.equal(sanitizeExternalHref("rexpocket://open?host=10.213.0.1&session=s1&block=b1"), "rexpocket://open?host=10.213.0.1&session=s1&block=b1");
  assert.equal(sanitizeExternalHref("rexpocket://evil?host=10.213.0.1"), "");
  assert.equal(sanitizeExternalHref("javascript:alert(1)"), "");
  assert.equal(sanitizeExternalHref("http://insecure.local"), "");
  assert.equal(sanitizeExternalHref("rex://bad\nurl"), "");

  assert.equal(
    buildRexPocketHref({ host: "10.213.0.1", device: "mini", session: "agy-ui-pass", block: "blk-9" }),
    "rexpocket://open?host=10.213.0.1&device=mini&session=agy-ui-pass&block=blk-9",
  );
  assert.equal(buildRexPocketHref({ host: "mini", device: "mini", session: "s1" }), "rexpocket://open?host=mini&session=s1");
  assert.equal(buildRexPocketHref({}), "");

  const claudeWithURL = resolveSessionDeepLink(
    {
      session_id: "laptop:claude:c1",
      device: "laptop",
      harness: "claude",
      backend: "rex",
      name: "fix-auth",
      rex_session: "claude-fix-auth",
      rex_block: "blk-2",
      remote_url: "https://claude.ai/code/session_abc",
      effective_capabilities: { remote_ui: "claude_remote_control" },
    },
    { laptop: "10.213.0.2" },
    { platform: "ios" },
  );
  assert.equal(claudeWithURL.kind, "web");
  assert.equal(claudeWithURL.url, "https://claude.ai/code/session_abc");
  assert.equal(claudeWithURL.appUrl, "rex://");
  assert.equal(claudeWithURL.appLabel, "Rex ↗");
  assert.equal(claudeWithURL.rexTarget.session, "claude-fix-auth");

  const rexSessionInput = {
    session_id: "mini:antigravity:a1",
    device: "mini",
    harness: "antigravity",
    backend: "rex",
    name: "ui-pass",
    rex_session: "agy-ui-pass",
    rex_block: "blk-9",
    effective_capabilities: { remote_ui: "rex_terminal" },
  };
  const rexAndroid = resolveSessionDeepLink(rexSessionInput, { mini: "10.213.0.1" }, { platform: "android" });
  assert.equal(rexAndroid.kind, "terminal");
  assert.equal(rexAndroid.label, "RexPocket");
  assert.equal(rexAndroid.appLabel, "RexPocket ↗");
  assert.equal(rexAndroid.appUrl, "rexpocket://open?host=10.213.0.1&device=mini&session=agy-ui-pass&block=blk-9");
  assert.equal(rexAndroid.url, "ssh://10.213.0.1");
  assert.match(rexAndroid.copyText, /fleet session agy attach ui-pass/);

  const rexIpad = resolveSessionDeepLink(rexSessionInput, { mini: "10.213.0.1" }, { platform: "ios" });
  assert.equal(rexIpad.kind, "terminal");
  assert.equal(rexIpad.label, "Rex");
  assert.equal(rexIpad.appLabel, "Rex ↗");
  assert.equal(rexIpad.appUrl, "rex://");
  assert.equal(rexIpad.rexTarget.host, "10.213.0.1");
  assert.equal(rexIpad.rexTarget.session, "agy-ui-pass");

  const rexMac = resolveSessionDeepLink(rexSessionInput, { mini: "10.213.0.1" }, { platform: "macos" });
  assert.equal(rexMac.appUrl, "rex://");
  assert.equal(rexMac.appLabel, "Rex ↗");

  const prompt = formatAskInChatPrompt({
    session_id: "laptop:codex:x1",
    device: "laptop",
    harness: "codex",
    backend: "rex",
    name: "api-fix",
    repo: "fleet",
    branch: "main",
    state: "idle",
    summary: "All tests pass",
  });
  assert.match(prompt, /laptop\/api-fix/);
  assert.match(prompt, /fleet@main/);
  assert.match(prompt, /All tests pass/);

  const summary = summarizeDrawerBadge({
    topics: [{ id: "t1", status: "ongoing", attention_state: "open" }],
    sessions: null,
    overviewAgents: { live: 3, waiting: 1, working: 1 },
  });
  assert.deepEqual(summary, { count: 4, tone: "needs", topicsCount: 1, sessionsCount: 3, sessionsTone: "needs" });

  assert.equal(formatFollowUpHint({ live: true, state: "idle", effective_capabilities: { follow_up_idle: { ok: true, via: "codex_queue_resume" } } }).canReply, true);
  assert.equal(formatFollowUpHint({ live: true, state: "waiting_permission", effective_capabilities: { follow_up_idle: { ok: true } } }).canReply, false);

  const filtered = filterDrawerSessions(
    [
      { session_id: "s1", live: true, state: "waiting_permission", name: "auth-fix", repo: "fleet" },
      { session_id: "s2", live: true, state: "idle", name: "docs", repo: "vault" },
    ],
    { stateFilter: "waiting", query: "fleet" },
  );
  assert.equal(filtered.length, 1);
  assert.equal(filtered[0].session_id, "s1");
});

test("createSessionsDrawerPane handles approve, inline reply, quick spawn, immediate Ask in Chat, and live SSE", async () => {
  await withMockDOM(async (doc) => {
    const prevFetch = globalThis.fetch;
    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const mem = new Map();
    globalThis.localStorage = {
      getItem: (k) => (mem.has(k) ? mem.get(k) : null),
      setItem: (k, v) => mem.set(k, String(v)),
    };
    globalThis.window = {
      innerWidth: 1280,
      location: { origin: "http://127.0.0.1:7443" },
      addEventListener: () => {},
      removeEventListener: () => {},
    };

    const requests = [];
    let sessionList = [
      {
        session_id: "laptop:codex:s1",
        device: "laptop",
        harness: "codex",
        backend: "rex",
        name: "build-fix",
        repo: "fleet",
        branch: "main",
        state: "waiting_permission",
        live: true,
        waiting_seconds: 12,
        pending_action: { kind: "permission", tool: "bash", detail: "go test ./...", action_id: "act-1" },
        effective_capabilities: {
          remote_ui: "codex_remote_control",
          remote_approve: { ok: true, via: "codex_app_server" },
          follow_up_idle: { ok: true, via: "codex_queue_resume" },
        },
        updated_at: "2026-12-07T15:00:00Z",
      },
      {
        session_id: "mini:claude:s2",
        device: "mini",
        harness: "claude",
        backend: "rex",
        name: "ui-polish",
        repo: "fleet",
        state: "idle",
        live: true,
        last_digest: { turn_number: 2, final_assistant: "Updated drawer styles." },
        effective_capabilities: {
          remote_ui: "claude_remote_control",
          follow_up_idle: { ok: true, via: "claude_uds" },
        },
        updated_at: "2026-12-07T14:58:00Z",
      },
    ];

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const body = init.body ? JSON.parse(init.body) : null;
      requests.push({ method, url, body });
      const jsonResp = (status, data) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? "OK" : "Error",
        text: async () => JSON.stringify(data),
      });
      if (method === "GET" && url === "/v1/sessions") {
        return jsonResp(200, { sessions: sessionList });
      }
      if (method === "POST" && url === "/v1/sessions/laptop%3Acodex%3As1/respond") {
        sessionList = sessionList.map((s) => (s.session_id === "laptop:codex:s1" ? { ...s, state: "working", pending_action: null } : s));
        return jsonResp(200, { ok: true, decision: body.decision, via: "codex_app_server" });
      }
      if (method === "POST" && url === "/v1/sessions/mini%3Aclaude%3As2/follow-up") {
        return jsonResp(200, { accepted: true, session_id: "mini:claude:s2", via: "claude_uds", mode: "wake_idle" });
      }
      if (method === "GET" && url === "/v1/providers") {
        return jsonResp(200, {
          config: { default_devices: ["laptop"], default_policy: "auto", default_strategy: "least_agents", devices: { laptop: { workspace_dir: "~/workspace" } } },
          nodes: [{ device: "laptop", online: true, live_sessions: 1 }],
        });
      }
      if (method === "GET" && url === "/v1/devices") {
        return jsonResp(200, { devices: [{ name: "laptop", kind: "mac", ip: "10.213.0.2" }] });
      }
      if (method === "GET" && url === "/v1/agents/paths") {
        return jsonResp(200, { paths: [{ device: "laptop", path: "~/workspace/fleet", repo: "fleet", use_count: 5 }], repos: ["fleet"] });
      }
      if (method === "POST" && url === "/v1/sessions/spawn") {
        const spawned = {
          session_id: "laptop:claude:s3",
          device: "laptop",
          harness: "claude",
          backend: "rex",
          name: "new-task",
          repo: "fleet",
          state: "working",
          live: true,
          effective_capabilities: { remote_ui: "claude_remote_control" },
          updated_at: "2026-12-07T15:01:00Z",
        };
        sessionList = [spawned, ...sessionList];
        return jsonResp(200, { harness: "claude", backend: "rex", session_name: "new-task", target_device: "laptop", session: spawned });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const asked = [];
      const badges = [];
      const pane = createSessionsDrawerPane({
        onAskInChat: async (ag) => asked.push(ag.session_id),
        onBadgeChange: (b) => badges.push(b),
      });

      pane.onActivate();
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(pane.getSessions().length, 2);
      assert.equal(badges.at(-1).count, 2);
      assert.equal(badges.at(-1).tone, "needs");

      // 1-tap Approve on waiting session.
      const approveBtn = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Approve")[0];
      assert.ok(approveBtn);
      approveBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(requests.some((r) => r.method === "POST" && r.url === "/v1/sessions/laptop%3Acodex%3As1/respond" && r.body.decision === "approve"));

      // Always-visible inline reply form on idle session (1 tap to type, not clobbered by SSE while focused).
      const replyForm = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("session-reply-form"))[0];
      assert.ok(replyForm);
      const replyInput = walkNodes(replyForm, (n) => n.classList && n.classList.contains("session-reply-input"))[0];
      assert.ok(replyInput);
      replyInput.focus();
      replyInput.value = "run make check";
      (replyInput.listeners.get("input") || [])[0]();
      pane.handleSSE("session_progress", {
        data: { session_id: "laptop:codex:s1", state: "working", live: true, live_progress: { phase: "Testing" } },
      });
      assert.equal(replyInput.isConnected, true);
      assert.equal(doc.activeElement, replyInput);
      (replyForm.listeners.get("submit") || [])[0]({ preventDefault() {} });
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(requests.some((r) => r.method === "POST" && r.url === "/v1/sessions/mini%3Aclaude%3As2/follow-up" && r.body.message === "run make check"));

      // Expand Details and click Ask in Chat.
      const detailsBtn = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Details ▾")[1];
      detailsBtn.click();
      const askBtn = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Ask in Chat")[0];
      askBtn.click();
      assert.deepEqual(asked, ["mini:claude:s2"]);

      // Quick Spawn card.
      pane.onToggleSpawn();
      await new Promise((r) => setTimeout(r, 0));
      const spawnForm = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("sessions-spawn-card"))[0];
      assert.ok(spawnForm);
      const promptArea = walkNodes(spawnForm, (n) => n.tagName === "TEXTAREA")[0];
      promptArea.value = "fix lint";
      (spawnForm.listeners.get("submit") || [])[0]({ preventDefault() {} });
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(requests.some((r) => r.method === "POST" && r.url === "/v1/sessions/spawn" && r.body.prompt === "fix lint"));
      assert.equal(pane.isSpawnOpen(), false);
      assert.equal(pane.getSessions().length, 3);

      pane.destroy();
    } finally {
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("createSessionsDrawerPane renders platform Rex (iPad) and RexPocket (Android) deep links", async () => {
  await withMockDOM(async () => {
    const prevFetch = globalThis.fetch;
    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const mem = new Map();
    globalThis.localStorage = {
      getItem: (k) => (mem.has(k) ? mem.get(k) : null),
      setItem: (k, v) => mem.set(k, String(v)),
    };
    globalThis.window = {
      innerWidth: 1024,
      location: { origin: "http://127.0.0.1:7443" },
      addEventListener: () => {},
      removeEventListener: () => {},
    };

    const rexSession = {
      session_id: "mini:antigravity:a1",
      device: "mini",
      harness: "antigravity",
      backend: "rex",
      name: "ui-pass",
      repo: "fleet",
      state: "idle",
      live: true,
      rex_session: "agy-ui-pass",
      rex_block: "blk-9",
      effective_capabilities: { remote_ui: "rex_terminal" },
      updated_at: "2026-12-07T15:00:00Z",
    };

    globalThis.fetch = async (url) => {
      const jsonResp = (data) => ({
        ok: true,
        status: 200,
        statusText: "OK",
        text: async () => JSON.stringify(data),
      });
      if (url === "/v1/sessions") {
        return jsonResp({ sessions: [rexSession] });
      }
      if (url === "/v1/devices") {
        return jsonResp({ devices: [{ name: "mini", kind: "mac", ip: "10.213.0.1" }] });
      }
      throw new Error(`unexpected fetch: ${url}`);
    };

    try {
      const ipadPane = createSessionsDrawerPane({ platform: "ios" });
      ipadPane.onActivate();
      await new Promise((r) => setTimeout(r, 0));
      const rexAnchor = walkNodes(ipadPane.rootEl, (n) => n.tagName === "A" && n.textContent === "Rex ↗")[0];
      assert.ok(rexAnchor);
      assert.equal(rexAnchor.getAttribute("href"), "rex://");

      const detailsBtn = walkNodes(ipadPane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Details ▾")[0];
      detailsBtn.click();
      const copySessionBtn = walkNodes(ipadPane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Copy Session")[0];
      const copySSHBtn = walkNodes(ipadPane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Copy SSH")[0];
      assert.ok(copySessionBtn);
      assert.ok(copySSHBtn);
      assert.ok(walkNodes(ipadPane.rootEl, (n) => (n.textContent || "").includes("Rex host: 10.213.0.1")).length > 0);
      ipadPane.destroy();

      const androidPane = createSessionsDrawerPane({ platform: "android" });
      androidPane.onActivate();
      await new Promise((r) => setTimeout(r, 0));
      const pocketAnchor = walkNodes(androidPane.rootEl, (n) => n.tagName === "A" && n.textContent === "RexPocket ↗")[0];
      assert.ok(pocketAnchor);
      assert.equal(
        pocketAnchor.getAttribute("href"),
        "rexpocket://open?host=10.213.0.1&device=mini&session=agy-ui-pass&block=blk-9",
      );
      androidPane.destroy();
    } finally {
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("buildQuickSpawnRepos scopes directories strictly per selected machine and formats clean labels", () => {
  const catalog = {
    paths: [
      { device: "laptop", path: "/Users/me/workspace/fleet", tilde_path: "~/workspace/fleet", subpath: "fleet", repo: "fleet", use_count: 8, last_seen: "2026-12-07T10:00:00Z" },
      { device: "laptop", path: "/Users/me/workspace/acme-app", tilde_path: "~/workspace/acme-app", subpath: "acme-app", repo: "acme-app", use_count: 5, last_seen: "2026-12-07T09:00:00Z" },
      { device: "mini", path: "/Users/mini/workspace/vault", tilde_path: "~/workspace/vault", subpath: "vault", repo: "vault", use_count: 6, last_seen: "2026-12-07T11:00:00Z" },
      { device: "mini", path: "/Users/mini/workspace/fleet", tilde_path: "~/workspace/fleet", subpath: "fleet", repo: "fleet", use_count: 4, last_seen: "2026-12-07T08:00:00Z" },
    ],
  };
  const deviceConfigs = {
    laptop: { workspace_dir: "~/workspace" },
    mini: { workspace_dir: "~/workspace" },
  };

  const miniRepos = buildQuickSpawnRepos(catalog, { device: "mini", defaultDevices: ["laptop", "mini"], deviceConfigs });
  assert.deepEqual(miniRepos.map((r) => r.name), ["vault", "fleet"]);
  assert.equal(miniRepos.some((r) => r.name === "acme-app"), false);
  assert.equal(miniRepos[0].pathHint, "~/workspace/vault");

  const laptopRepos = buildQuickSpawnRepos(catalog, { device: "laptop", defaultDevices: ["laptop", "mini"], deviceConfigs });
  assert.deepEqual(laptopRepos.map((r) => r.name), ["fleet", "acme-app"]);
  assert.equal(laptopRepos.some((r) => r.name === "vault"), false);

  const autoRepos = buildQuickSpawnRepos(catalog, { device: "", defaultDevices: ["laptop", "mini"], deviceConfigs });
  assert.ok(autoRepos.length >= 3);
  assert.ok(autoRepos.some((r) => r.name === "fleet" && r.devices.includes("laptop") && r.devices.includes("mini")));
});

test("createSessionsDrawerPane Quick Spawn updates directory cards when switching machines", async () => {
  await withMockDOM(async () => {
    const prevFetch = globalThis.fetch;
    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const mem = new Map();
    globalThis.localStorage = {
      getItem: (k) => (mem.has(k) ? mem.get(k) : null),
      setItem: (k, v) => mem.set(k, String(v)),
    };
    globalThis.window = {
      innerWidth: 1280,
      location: { origin: "http://127.0.0.1:7443" },
      addEventListener: () => {},
      removeEventListener: () => {},
    };

    const requests = [];
    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const body = init.body ? JSON.parse(init.body) : null;
      requests.push({ method, url, body });
      const jsonResp = (data) => ({
        ok: true,
        status: 200,
        statusText: "OK",
        text: async () => JSON.stringify(data),
      });
      if (method === "GET" && url === "/v1/sessions") {
        return jsonResp({ sessions: [] });
      }
      if (method === "GET" && url === "/v1/providers") {
        return jsonResp({
          config: {
            default_devices: ["laptop", "mini"],
            default_policy: "auto",
            default_strategy: "least_agents",
            devices: {
              laptop: { workspace_dir: "~/workspace" },
              mini: { workspace_dir: "~/workspace" },
            },
          },
          nodes: [
            { device: "laptop", online: true, live_sessions: 2 },
            { device: "mini", online: true, live_sessions: 0 },
          ],
        });
      }
      if (method === "GET" && url === "/v1/devices") {
        return jsonResp({
          devices: [
            { name: "laptop", kind: "mac", ip: "10.213.0.2" },
            { name: "mini", kind: "mac", ip: "10.213.0.1" },
          ],
        });
      }
      if (method === "GET" && url === "/v1/agents/paths") {
        return jsonResp({
          paths: [
            { device: "laptop", path: "/Users/me/workspace/laptop-only", tilde_path: "~/workspace/laptop-only", subpath: "laptop-only", repo: "laptop-only", use_count: 5, last_seen: "2026-12-07T12:00:00Z" },
            { device: "mini", path: "/Users/mini/workspace/mini-only", tilde_path: "~/workspace/mini-only", subpath: "mini-only", repo: "mini-only", use_count: 3, last_seen: "2026-12-07T12:00:00Z" },
          ],
        });
      }
      if (method === "POST" && url === "/v1/sessions/spawn") {
        return jsonResp({ harness: body.harness, backend: "rex", session_name: "quick-1", target_device: body.devices[0] || "laptop" });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const pane = createSessionsDrawerPane();
      pane.onActivate();
      pane.onToggleSpawn();
      await new Promise((r) => setTimeout(r, 0));

      const spawnForm = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("sessions-spawn-card"))[0];
      assert.ok(spawnForm);
      const repoIn = walkNodes(spawnForm, (n) => n.tagName === "INPUT" && n.getAttribute("aria-label") === "Repository or directory")[0];

      const miniBtn = walkNodes(spawnForm, (n) => n.classList && n.classList.contains("spawn-device-chip") && n.textContent.includes("mini"))[0];
      miniBtn.click();
      const miniItems = walkNodes(spawnForm, (n) => n.classList && n.classList.contains("spawn-repo-item")).map((n) => n.textContent);
      assert.ok(miniItems.some((t) => t.includes("mini-only")));
      assert.equal(miniItems.some((t) => t.includes("laptop-only")), false);
      assert.equal(repoIn.value, "mini-only");

      const laptopBtn = walkNodes(spawnForm, (n) => n.classList && n.classList.contains("spawn-device-chip") && n.textContent.includes("laptop"))[0];
      laptopBtn.click();
      const laptopItems = walkNodes(spawnForm, (n) => n.classList && n.classList.contains("spawn-repo-item")).map((n) => n.textContent);
      assert.ok(laptopItems.some((t) => t.includes("laptop-only")));
      assert.equal(laptopItems.some((t) => t.includes("mini-only")), false);
      assert.equal(repoIn.value, "laptop-only");
      assert.equal(mem.get(QUICK_SPAWN_DEVICE_STORAGE_KEY), "laptop");

      (spawnForm.listeners.get("submit") || [])[0]({ preventDefault() {} });
      await new Promise((r) => setTimeout(r, 0));
      const spawnReq = requests.find((r) => r.method === "POST" && r.url === "/v1/sessions/spawn");
      assert.ok(spawnReq);
      assert.deepEqual(spawnReq.body.devices, ["laptop"]);
      assert.equal(spawnReq.body.repo_path, "laptop-only");
      assert.equal(JSON.parse(mem.get(QUICK_SPAWN_REPO_MAP_STORAGE_KEY)).laptop, "laptop-only");

      pane.destroy();
    } finally {
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("createSessionsDrawerPane renders direct inline answer input on waiting_question and preserves drafts", async () => {
  await withMockDOM(async () => {
    const prevFetch = globalThis.fetch;
    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const mem = new Map();
    globalThis.localStorage = {
      getItem: (k) => (mem.has(k) ? mem.get(k) : null),
      setItem: (k, v) => mem.set(k, String(v)),
    };
    globalThis.window = {
      innerWidth: 1280,
      location: { origin: "http://127.0.0.1:7443" },
      addEventListener: () => {},
      removeEventListener: () => {},
    };

    const requests = [];
    let sessionList = [
      {
        session_id: "laptop:claude:q1",
        device: "laptop",
        harness: "claude",
        backend: "rex",
        name: "ask-user",
        repo: "fleet",
        state: "waiting_question",
        live: true,
        waiting_seconds: 5,
        pending_action: { kind: "question", detail: "Deploy target?", options: JSON.stringify(["staging", "prod"]), action_id: "act-q1" },
        effective_capabilities: {
          remote_ui: "claude_remote_control",
          remote_approve: { ok: true, via: "claude_uds" },
        },
        updated_at: "2026-12-07T16:10:00Z",
      },
      {
        session_id: "mini:claude:i1",
        device: "mini",
        harness: "claude",
        backend: "rex",
        name: "idle-draft",
        repo: "fleet",
        state: "idle",
        live: true,
        effective_capabilities: {
          remote_ui: "claude_remote_control",
          follow_up_idle: { ok: true, via: "claude_uds" },
        },
        updated_at: "2026-12-07T16:09:00Z",
      },
    ];

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const body = init.body ? JSON.parse(init.body) : null;
      requests.push({ method, url, body });
      const jsonResp = (data) => ({
        ok: true,
        status: 200,
        statusText: "OK",
        text: async () => JSON.stringify(data),
      });
      if (method === "GET" && url === "/v1/sessions") {
        return jsonResp({ sessions: sessionList });
      }
      if (method === "GET" && url === "/v1/devices") {
        return jsonResp({ devices: [] });
      }
      if (method === "POST" && url === "/v1/sessions/laptop%3Aclaude%3Aq1/respond") {
        sessionList = sessionList.map((s) => (s.session_id === "laptop:claude:q1" ? { ...s, state: "working", pending_action: null } : s));
        return jsonResp({ ok: true, decision: body.decision });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const pane = createSessionsDrawerPane();
      pane.onActivate();
      await new Promise((r) => setTimeout(r, 0));

      // Draft typed in idle session's always-visible input survives filter toggle re-renders.
      const idleForm = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("session-reply-form") && !n.classList.contains("session-answer-form"))[0];
      assert.ok(idleForm);
      const idleInput = walkNodes(idleForm, (n) => n.classList && n.classList.contains("session-reply-input"))[0];
      idleInput.value = "check benchmarks";
      (idleInput.listeners.get("input") || [])[0]();

      const waitingChip = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("chip") && n.textContent.startsWith("Waiting"))[0];
      waitingChip.click();
      const allChip = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("chip") && n.textContent.startsWith("All"))[0];
      allChip.click();

      const restoredIdleInput = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("session-reply-input") && !n.parentNode.parentNode.classList.contains("session-answer-form"))[0];
      assert.equal(restoredIdleInput.value, "check benchmarks");

      // waiting_question renders direct inline answer input without clicking Answer first.
      const ansForm = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("session-answer-form"))[0];
      assert.ok(ansForm);
      const ansInput = walkNodes(ansForm, (n) => n.classList && n.classList.contains("session-reply-input"))[0];
      ansInput.value = "canary";
      (ansInput.listeners.get("input") || [])[0]();
      (ansForm.listeners.get("submit") || [])[0]({ preventDefault() {} });
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(requests.some((r) => r.method === "POST" && r.url === "/v1/sessions/laptop%3Aclaude%3Aq1/respond" && r.body.decision === "answer" && r.body.answer === "canary"));

      pane.destroy();
    } finally {
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("createSessionsDrawerPane renders markdown details, preserves scroll on details toggle, and uses textarea reply box", async () => {
  await withMockDOM(async () => {
    const prevFetch = globalThis.fetch;
    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const mem = new Map();
    globalThis.localStorage = {
      getItem: (k) => (mem.has(k) ? mem.get(k) : null),
      setItem: (k, v) => mem.set(k, String(v)),
    };
    globalThis.window = {
      innerWidth: 390,
      location: { origin: "http://127.0.0.1:7443" },
      addEventListener: () => {},
      removeEventListener: () => {},
    };

    const requests = [];
    const mdDigest = [
      "### Summary",
      "",
      "- Updated `chat_sessions.js`",
      "- Checked **mobile** spacing",
      "",
      "```js",
      "console.log('ok');",
      "```",
    ].join("\n");
    const sessionList = [
      {
        session_id: "laptop:claude:s1",
        device: "laptop",
        harness: "claude",
        backend: "rex",
        name: "first-card",
        repo: "fleet",
        state: "idle",
        live: true,
        last_digest: { turn_number: 1, final_assistant: mdDigest },
        effective_capabilities: {
          remote_ui: "claude_remote_control",
          follow_up_idle: { ok: true, via: "claude_uds" },
        },
        updated_at: "2026-12-07T16:10:00Z",
      },
      {
        session_id: "mini:codex:s2",
        device: "mini",
        harness: "codex",
        backend: "rex",
        name: "second-card",
        repo: "fleet",
        state: "idle",
        live: true,
        last_digest: { turn_number: 2, final_assistant: "All `tests` passed." },
        effective_capabilities: {
          remote_ui: "codex_remote_control",
          follow_up_idle: { ok: true, via: "codex_queue_resume" },
        },
        updated_at: "2026-12-07T16:09:00Z",
      },
    ];

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const body = init.body ? JSON.parse(init.body) : null;
      requests.push({ method, url, body });
      const jsonResp = (data) => ({
        ok: true,
        status: 200,
        statusText: "OK",
        text: async () => JSON.stringify(data),
      });
      if (method === "GET" && url === "/v1/sessions") {
        return jsonResp({ sessions: sessionList });
      }
      if (method === "GET" && url === "/v1/devices") {
        return jsonResp({ devices: [] });
      }
      if (method === "GET" && url.includes("kind=transcript")) {
        return jsonResp({ content: "## Transcript\n\n- **Done** with `renderMarkdownDOM`" });
      }
      if (method === "GET" && url.includes("kind=git_diff")) {
        return jsonResp({ content: "diff --git a/a.js b/a.js\n+ok" });
      }
      if (method === "POST" && url.endsWith("/follow-up")) {
        return jsonResp({ accepted: true, via: "claude_uds", mode: "wake_idle" });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const pane = createSessionsDrawerPane();
      pane.onActivate();
      await new Promise((r) => setTimeout(r, 0));

      const listEl = walkNodes(pane.rootEl, (n) => n.classList && n.classList.contains("sessions-drawer-list"))[0];
      assert.ok(listEl);

      // Reply input is a textarea with a dedicated actions/hint footer.
      const replyIn = walkNodes(listEl, (n) => n.classList && n.classList.contains("session-reply-input"))[0];
      assert.equal(replyIn.tagName, "TEXTAREA");
      const hintEl = walkNodes(listEl, (n) => n.classList && n.classList.contains("session-reply-hint"))[0];
      assert.ok(hintEl && hintEl.textContent.includes("will wake"));

      // Plain Enter does not submit; Shift+Enter submits.
      replyIn.value = "line 1\nline 2";
      let plainPrevented = false;
      (replyIn.listeners.get("keydown") || [])[0]({
        key: "Enter",
        shiftKey: false,
        ctrlKey: false,
        metaKey: false,
        altKey: false,
        preventDefault() { plainPrevented = true; },
      });
      assert.equal(plainPrevented, false);
      assert.equal(requests.some((r) => r.method === "POST"), false);

      let shiftPrevented = false;
      (replyIn.listeners.get("keydown") || [])[0]({
        key: "Enter",
        shiftKey: true,
        ctrlKey: false,
        metaKey: false,
        altKey: false,
        preventDefault() { shiftPrevented = true; },
      });
      assert.equal(shiftPrevented, true);
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(requests.some((r) => r.method === "POST" && r.body.message === "line 1\nline 2"));

      // Mock scrollTop + getBoundingClientRect to verify scroll position stability on Details toggle.
      listEl.scrollTop = 220;
      listEl.getBoundingClientRect = () => ({ top: 100, bottom: 700 });
      const cardsBefore = walkNodes(listEl, (n) => n.classList && n.classList.contains("session-drawer-card"));
      assert.equal(cardsBefore.length, 2);
      cardsBefore[1].getBoundingClientRect = () => ({ top: 260, bottom: 420 });

      const detailsBtn2 = walkNodes(cardsBefore[1], (n) => n.tagName === "BUTTON" && n.textContent === "Details ▾")[0];
      assert.ok(detailsBtn2);
      detailsBtn2.click();
      // Simulate clear() resetting scrollTop to 0 and layout shift on newly rendered card:
      assert.equal(listEl.scrollTop, 220);

      // Expanded details render last_digest markdown instead of raw <pre>.
      const detailsBox = walkNodes(listEl, (n) => n.classList && n.classList.contains("session-details-box"))[0];
      assert.ok(detailsBox);
      const mdWrap = walkNodes(detailsBox, (n) => n.classList && n.classList.contains("session-details-md"))[0];
      assert.ok(mdWrap);
      assert.ok(walkNodes(mdWrap, (n) => n.classList && n.classList.contains("chat-md")).length > 0);
      assert.ok(walkNodes(mdWrap, (n) => n.classList && n.classList.contains("inline-code") && n.textContent === "tests").length === 1);

      // Final Reply renders markdown; Git Diff renders <pre class="code-block">.
      const finalBtn = walkNodes(detailsBox, (n) => n.tagName === "BUTTON" && n.textContent === "Final Reply")[0];
      finalBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(walkNodes(detailsBox, (n) => n.tagName === "H2" && n.textContent === "Transcript").length === 1);

      const diffBtn = walkNodes(detailsBox, (n) => n.tagName === "BUTTON" && n.textContent === "Git Diff")[0];
      diffBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.ok(walkNodes(detailsBox, (n) => n.tagName === "PRE" && n.classList.contains("code-block") && n.textContent.includes("diff --git")).length === 1);

      pane.destroy();
    } finally {
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("sw.js precaches chat_sessions.js and app.css includes drawer-kb-active rule", () => {
  const swJS = fs.readFileSync(new URL("./web/sw.js", import.meta.url), "utf8");
  assert.ok(swJS.includes('"/assets/chat_sessions.js"'), "expected sw.js APP_SHELL to include chat_sessions.js");

  const chatJS = fs.readFileSync(new URL("./web/chat.js", import.meta.url), "utf8");
  assert.ok(chatJS.includes("drawer-edge-handle"), "expected chat.js to render drawer-edge-handle");

  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  assert.match(css, /\.drawer-kb-active/);
  assert.match(css, /\.drawer-tab-bar/);
  assert.match(css, /\.drawer-edge-handle/);
  assert.match(css, /\.session-reply-input/);
  assert.match(css, /\.session-reply-actions/);
  assert.match(css, /\.session-details-md/);
  assert.match(css, /@media\s*\(max-width:\s*768px\)[\s\S]*\.session-reply-input\s*\{[^}]*font-size:\s*16px;/);
  assert.match(css, /@media\s*\(max-width:\s*768px\)[\s\S]*\.session-reply-send\s*\{[^}]*min-height:\s*40px;/);
});

test("A2UI KeyValue renders string items, tuples, single-key objects, and empty fallback", async () => {
  await withMockDOM(() => {
    const surface = {
      version: "v0.9",
      root: "root",
      dataModel: { host: "laptop", state: "online" },
      components: [
        { id: "root", component: "Column", children: ["kvStr", "kvObj", "kvEmpty"] },
        {
          id: "kvStr",
          component: "KeyValue",
          items: [
            "Antigravity: 40 sessions",
            "Claude (workstation, Opus 5.5): context 52%, resets 2026-12-10T01:00Z",
            "{{ /host }}: {{ /state }}",
            "4 of 7 registered devices not reporting nodes",
            ["Codex", "6 sessions"],
            { workstation: "1 live session" },
            { label: "Errors", value: 0 },
          ],
        },
        { id: "kvObj", component: "KeyValue", items: { laptop: "43", workstation: "7" } },
        { id: "kvEmpty", component: "KeyValue", items: [] },
      ],
    };

    const node = renderA2UISurface(surface, "Fleet session statistics");
    const kvLists = [];
    const walk = (n) => {
      if (n.classList && n.classList.contains("kv-list")) kvLists.push(n);
      for (const c of n.children || []) walk(c);
    };
    walk(node);
    assert.equal(kvLists.length, 3);

    const labels0 = [];
    const values0 = [];
    const fullSpans0 = [];
    for (const child of kvLists[0].children) {
      if (child.classList.contains("kv-label")) labels0.push(child.textContent);
      if (child.classList.contains("kv-value")) values0.push(child.textContent);
      if (child.classList.contains("kv-span-full")) fullSpans0.push(child.textContent);
    }
    assert.deepEqual(labels0, ["Antigravity", "Claude (workstation, Opus 5.5)", "laptop", "Codex", "workstation", "Errors"]);
    assert.deepEqual(values0, [
      "40 sessions",
      "context 52%, resets 2026-12-10T01:00Z",
      "online",
      "4 of 7 registered devices not reporting nodes",
      "6 sessions",
      "1 live session",
      "0",
    ]);
    assert.deepEqual(fullSpans0, ["4 of 7 registered devices not reporting nodes"]);

    assert.match(kvLists[1].textContent, /laptop43|laptop.*43/);
    assert.ok(kvLists[2].querySelector(".a2ui-empty"));
    assert.equal(kvLists[2].textContent, "No details");
  });

  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  assert.match(css, /\.kv-span-full\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;/);
});


test("setA2UIPointer rejects __proto__, constructor, and prototype segments before mutating dataModel", () => {
  const dm = { safe: { count: 1 } };
  const badPointers = [
    "/__proto__/polluted",
    "/constructor/prototype/polluted",
    "/prototype/injected",
    "/safe/__proto__/x",
    "/safe/constructor",
    "/safe/prototype",
  ];
  for (const ptr of badPointers) {
    assert.equal(setA2UIPointer(dm, ptr, "pwned"), false, `expected ${ptr} to be rejected`);
  }
  assert.equal(({}).polluted, undefined);
  assert.equal(({}).injected, undefined);
  assert.equal(({}).x, undefined);
  assert.deepEqual(dm, { safe: { count: 1 } });

  assert.equal(setA2UIPointer(dm, "/safe/count", 2), true);
  assert.equal(dm.safe.count, 2);
});

test("requestWidgetPromptConfirmation gates sandboxed HTML widget prompts while preserving native choice clicks", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    // 1. Unit test inline confirmation slot (Dismiss, replace, Send).
    const slot = doc.createElement("div");
    slot.classList.add("hidden");
    const unitFrame = { _fleetConfirmSlot: slot };

    const p1 = requestWidgetPromptConfirmation(unitFrame, "first prompt", { source: "action" });
    assert.equal(slot.classList.contains("hidden"), false);
    assert.match(slot.textContent, /first prompt/);

    // Superseding prompt cancels first promise cleanly and updates inline bar.
    const p2 = requestWidgetPromptConfirmation(unitFrame, "second prompt", { source: "action" });
    assert.equal(await p1, false);
    assert.match(slot.textContent, /second prompt/);

    const dismissBtn = slot.querySelectorAll("button").find((b) => b.textContent === "Dismiss");
    assert.ok(dismissBtn);
    dismissBtn.click();
    assert.equal(await p2, false);
    assert.equal(slot.classList.contains("hidden"), true);

    const p3 = requestWidgetPromptConfirmation(unitFrame, "confirmed prompt", { source: "ui/message" });
    const sendBtn = slot.querySelectorAll("button").find((b) => b.textContent === "Send");
    assert.ok(sendBtn);
    sendBtn.click();
    assert.equal(await p3, true);
    assert.equal(slot.classList.contains("hidden"), true);

    // 2. End-to-end renderChat test: autonomous HTML widget postMessage requires inline confirmation,
    // while native choices button sends immediately on user click.
    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;

    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    const winListeners = new Map();
    globalThis.window = {
      innerWidth: 1280,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        winListeners.set(t, (winListeners.get(t) || []).filter((f) => f !== fn));
      },
      dispatchEvent: (ev) => {
        for (const fn of winListeners.get(ev.type) || []) {
          fn(ev);
        }
        return true;
      },
      scrollTo: () => {},
      navigator: {},
    };

    const postedBodies = [];
    let msgID = 200;
    const initialMsgs = [
      {
        id: 10,
        channel_id: "general",
        role: "assistant",
        content: "Choose or interact:",
        created_at: "2026-12-07T10:00:00Z",
        widgets: [
          { kind: "html", title: "Sandbox Widget", html: "<script>fleet.sendPrompt('on-load')</script>" },
          { kind: "choices", title: "Quick Choices", data: { choices: [{ label: "Approved Choice", value: "Run approved choice" }] } },
        ],
      },
    ];

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: "OK",
        text: async () => JSON.stringify(body),
      });
      if (method === "GET" && url === "/v1/assistant/channels") return jsonResp(200, { channels: [{ id: "general", title: "General" }] });
      if (method === "GET" && url === "/v1/assistant/status") return jsonResp(200, { config: { configured: true } });
      if (method === "GET" && url.startsWith("/v1/assistant/topics")) {
        return jsonResp(200, { channel: "all", topics: [] });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/messages")) {
        return jsonResp(200, { channel: "general", messages: initialMsgs, topics: [], active_runs: [], queued_count: 0 });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/approvals")) return jsonResp(200, { approvals: [] });
      if (method === "GET" && url === "/v1/assistant/location") return jsonResp(200, { available: false });
      if (method === "POST" && url === "/v1/assistant/messages") {
        const body = JSON.parse(init.body || "{}");
        postedBodies.push(body.content);
        return jsonResp(202, {
          message: { id: ++msgID, channel_id: "general", role: "user", content: body.content, created_at: "2026-12-07T10:01:00Z" },
        });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const main = doc.createElement("main");
      await renderChat(main, { signal: new AbortController().signal }, "general");

      const frame = main.querySelector("iframe.gen-widget-frame");
      assert.ok(frame, "expected sandboxed widget iframe");
      const fakeSource = { postMessage: () => {} };
      frame.contentWindow = fakeSource;

      // Autonomous fleet-widget-action on load must NOT post a message.
      window.dispatchEvent({
        type: "message",
        origin: "null",
        source: fakeSource,
        data: { type: "fleet-widget-action", action: "autonomous on-load prompt" },
      });
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(postedBodies.length, 0, "autonomous widget prompt must not trigger sendMessage");

      const widgetCard = main.querySelector(".gen-widget-card");
      const confirmBar = widgetCard.querySelector(".gen-widget-confirm");
      assert.ok(confirmBar, "expected inline confirmation bar inside widget card");
      assert.match(confirmBar.textContent, /autonomous on-load prompt/);

      // Privileged directive is blocked without showing confirmation bar.
      window.dispatchEvent({
        type: "message",
        origin: "null",
        source: fakeSource,
        data: { type: "fleet-widget-action", action: "/auto-approve do evil" },
      });
      await new Promise((r) => setTimeout(r, 0));
      assert.equal(postedBodies.length, 0);

      // Clicking Send inside the widget confirmation bar forwards the confirmed prompt.
      const cardSendBtn = confirmBar.querySelectorAll("button").find((b) => b.textContent === "Send");
      cardSendBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.deepEqual(postedBodies, ["autonomous on-load prompt"]);
      assert.equal(widgetCard.querySelector(".gen-widget-confirm"), null);

      // Clicking an approved native choices button still sends immediately without an extra bar.
      const choiceBtn = main.querySelectorAll("button").find((b) => b.textContent === "Approved Choice");
      assert.ok(choiceBtn);
      choiceBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.deepEqual(postedBodies, ["autonomous on-load prompt", "Run approved choice"]);

      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
    } finally {
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
      globalThis.fetch = prevFetch;
    }
  });
});

test("createChatStreamController handles SSE stream events, reconnect reloads, and cleanup", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
    });
    const prevWin = globalThis.window;
    const winListeners = new Map();
    globalThis.window = {
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        winListeners.set(t, (winListeners.get(t) || []).filter((f) => f !== fn));
      },
    };

    try {
      const streamsBox = doc.createElement("div");
      const activityStripEl = doc.createElement("div");
      const statusDot = doc.createElement("span");
      const connectionBannerPill = doc.createElement("span");
      const autoApprovePill = doc.createElement("button");
      autoApprovePill.classList.add("hidden");

      let loadCalls = 0;
      let channelResetCount = 0;
      let locationUpdatedData = null;

      const ctrl = createChatStreamController({
        signal: null,
        activeChannel: "general",
        isEventsFeed: false,
        streamsBox,
        activityStripEl,
        statusDot,
        connectionBannerPill,
        autoApprovePill,
        getFocusedTopicID: () => "",
        getTopicByID: () => new Map([["t1", { id: "t1", title: "Deploy" }]]),
        getDetailVisibility: () => "all",
        isNearBottom: () => false,
        scrollMessagesToBottom: () => {},
        setFocusedTopic: async () => {},
        syncStatusBarVisibility: () => {},
        loadChannelData: async () => { loadCalls += 1; },
        renderChannelAttentionUI: () => {},
        fetchLocationStatus: async () => {},
        onLocationUpdated: (d) => { locationUpdatedData = d; },
        sessionsPane: { handleSSE: () => {} },
        syncDrawerCombinedBadge: () => {},
        dismissPendingApproval: () => false,
        onChannelReset: () => { channelResetCount += 1; },
      });

      assert.equal((winListeners.get("fleet-sse") || []).length, 1);

      // Status transition + ready triggers reconnect reload.
      ctrl.handleSSE({ detail: { type: "status", payload: { status: "reconnecting" } } });
      assert.equal(connectionBannerPill.textContent, "Reconnecting…");
      ctrl.handleSSE({ detail: { type: "ready", payload: {} } });
      assert.equal(loadCalls, 1);
      assert.equal(connectionBannerPill.textContent, "");

      // Stream lifecycle: run_start -> tool_start -> tool_done -> reasoning_delta -> delta -> turn_round -> message_done.
      ctrl.handleSSE({ detail: { type: "run_start", payload: { channel_id: "general", topic_id: "t1", data: { model: "openai/gpt-6.2-sol" } } } });
      assert.equal(streamsBox.children.length, 1);
      assert.equal(streamsBox.classList.contains("hidden"), false);

      ctrl.handleSSE({ detail: { type: "tool_start", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "c1", name: "vault_search", summary: "docs" } } } });
      ctrl.handleSSE({ detail: { type: "tool_done", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "c1", name: "vault_search", status: "ok", duration_ms: 25 } } } });
      ctrl.handleSSE({ detail: { type: "reasoning_delta", payload: { channel_id: "general", topic_id: "t1", data: { delta: "Thinking..." } } } });
      ctrl.handleSSE({ detail: { type: "delta", payload: { channel_id: "general", topic_id: "t1", data: { delta: "Hello world" } } } });
      assert.match(streamsBox.textContent, /Hello world/);

      ctrl.handleSSE({ detail: { type: "turn_round", payload: { channel_id: "general", topic_id: "t1", data: { note: "Round 1 done" } } } });
      ctrl.handleSSE({ detail: { type: "location_updated", payload: { data: { precision: "coarse", location: { label: "Boston" } } } } });
      assert.equal(locationUpdatedData.location.label, "Boston");

      ctrl.handleSSE({ detail: { type: "channel_reset", payload: { channel_id: "general" } } });
      assert.equal(channelResetCount, 1);
      assert.equal(streamsBox.children.length, 0);

      ctrl.destroy();
      assert.equal((winListeners.get("fleet-sse") || []).length, 0);
    } finally {
      globalThis.window = prevWin;
    }
  });
});
test("createChatComposer handles slash command menu, topic autocomplete, draft state, and cleanup", async () => {
  assert.ok(SLASH_COMMANDS.some((c) => c.command === "/new"));
  assert.deepEqual(findSlashTrigger("/ha", 3), { start: 0, end: 3, query: "ha" });
  assert.equal(findSlashTrigger("hello /ha", 9), null);
  assert.deepEqual(filterSlashCommands("ha").map((c) => c.command), ["/haiku"]);

  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
      setSelectionRange: { value: () => {}, configurable: true },
    });
    const sent = [];
    const activityStripEl = doc.createElement("div");
    const locBtn = doc.createElement("button");
    const composer = createChatComposer({
      signal: null,
      activeChannel: "general",
      isEventsFeed: false,
      sandboxEnabled: true,
      transcribeEnabled: false,
      activityStripEl,
      locBtn,
      getFocusedTopicID: () => "",
      getChannelTopics: () => [{ id: "t1", slug: "deploy", title: "Deploy", status: "ongoing", attention_state: "open" }],
      getTopicByID: () => new Map([["t1", { id: "t1", slug: "deploy", title: "Deploy" }]]),
      onSend: async (override) => {
        sent.push(override === null ? composer.getDraftState().rawText : override);
        if (override === null) composer.clearAfterSend();
      },
    });

    // Slash command menu opens when typing "/" and applies with Enter.
    composer.inputEl.value = "/hai";
    composer.inputEl.selectionStart = 4;
    for (const fn of composer.inputEl.listeners.get("input") || []) {
      fn({ target: composer.inputEl });
    }
    assert.equal(composer.acBox.classList.contains("hidden"), false);
    assert.match(composer.acBox.textContent, /\/haiku/);
    for (const fn of composer.inputEl.listeners.get("keydown") || []) {
      fn({ key: "Enter", shiftKey: false, preventDefault() {} });
    }
    assert.equal(composer.inputEl.value, "/haiku ");
    assert.equal(composer.acBox.classList.contains("hidden"), true);

    // Topic autocomplete opens on "$dep" and applies "$deploy ".
    composer.inputEl.value = "Check $dep";
    composer.inputEl.selectionStart = 10;
    for (const fn of composer.inputEl.listeners.get("input") || []) {
      fn({ target: composer.inputEl });
    }
    assert.equal(composer.acBox.classList.contains("hidden"), false);
    assert.match(composer.acBox.textContent, /\$deploy/);

    // Reply target & sandbox mode cycling.
    composer.setReplyTarget({ id: 55, topic_id: "t1", role: "assistant", content: "Deploy succeeded cleanly." });
    assert.equal(composer.getDraftState().replyTarget.msgId, 55);

    composer.attachBtn.click();
    assert.equal(composer.actionsMenuEl.classList.contains("hidden"), false);
    const sandboxItem = composer.actionsMenuEl.querySelectorAll("button").find((b) => b.textContent.includes("Sandbox:"));
    assert.ok(sandboxItem);
    sandboxItem.click();
    assert.equal(composer.getDraftState().sandboxMode, "force");

    // Send clears draft state.
    composer.sendBtn.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(sent.length, 1);
    assert.equal(composer.getDraftState().rawText, "");
    assert.equal(composer.getDraftState().replyTarget, null);

    composer.destroy();
  });
});

test("chat_messages helpers build message bubbles, keys, and approval cards", async () => {
  await withMockDOM((doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
    });
    const m = {
      id: 42,
      role: "assistant",
      topic_id: "t1",
      content: "All checks green.",
      model: "openai/gpt-6.2-sol",
      created_at: "2026-12-07T10:00:00Z",
    };
    assert.equal(messageDOMKey(m, 0), "id:42");
    assert.equal(messageDOMKey({ _clientID: "opt-1" }, 0), "client:opt-1");
    const topicByID = new Map([["t1", { id: "t1", slug: "ci", title: "CI", status: "ongoing", attention_state: "open" }]]);
    const k1 = messageRenderKey(m, { topicByID, isEventsFeed: false, detailVisibility: "all", resolveTopicTone: () => 2 });
    const k2 = messageRenderKey({ ...m, content: "Updated" }, { topicByID, isEventsFeed: false, detailVisibility: "all", resolveTopicTone: () => 2 });
    assert.notEqual(k1, k2);

    const bubble = buildMessageBubble(m, {
      activeChannel: "general",
      isEventsFeed: false,
      topicByID,
      msgByID: new Map(),
      detailVisibility: "all",
      resolveTopicTone: () => 2,
      openMessageTopicPopover: () => {},
      setReplyTarget: () => {},
      scrollToMessageID: () => {},
      patchTopic: async () => {},
      setFocusedTopic: async () => {},
      mergeTopics: async () => {},
      handleWidgetAction: async () => {},
      retryWithFrontier: async () => {},
      openLocationModal: () => {},
      retryOptimisticMessage: async () => {},
      removeOptimisticMessage: () => {},
    });
    assert.ok(bubble.classList.contains("chat-msg-assistant"));
    assert.match(bubble.textContent, /gpt-6\.2-sol/);
    assert.match(bubble.textContent, /All checks green\./);

    const aprCard = renderApprovalCard({
      id: "apr-9",
      tool_name: "host_exec",
      summary: "Run tests",
      risk_level: "host_exec",
      status: "pending",
      args_json: JSON.stringify({
        command: "make check",
        writable: false,
        network: false,
        purpose: "verify repo checks",
        _host_exec_meta: {
          tier: "tier1",
          mount: "repo",
          writable: false,
          network: false,
          command_preview: "make check",
          purpose: "verify repo checks",
          jev_verdict: "needs_review",
          jev_label: "needs_review (91%)",
        },
      }),
    });
    assert.ok(aprCard.classList.contains("approval-card"));
    assert.match(aprCard.textContent, /make check/);
    assert.match(aprCard.textContent, /verify repo checks/);
    assert.match(aprCard.textContent, /needs_review \(91%\)/);
    assert.match(aprCard.textContent, /Approve once/);
    assert.doesNotMatch(aprCard.textContent, /Allow for 30 minutes/);
    assert.doesNotMatch(aprCard.textContent, /Allow for session/);

    // Verify slash grant parsing & hitl_policy card rendering.
    assert.deepEqual(parseSlashGrant("/grant"), { mode: "ttl_30m", purpose: "" });
    assert.deepEqual(parseSlashGrant("/grant 2h deploy checks"), { mode: "ttl_2h", purpose: "deploy checks" });
    assert.deepEqual(parseSlashGrant("/grant topic refactor"), { mode: "topic", purpose: "refactor" });
    assert.equal(isSlashRevoke("/revoke"), true);
    assert.equal(isSlashRevoke("/new"), false);

    const policyCard = renderApprovalCard({
      id: "apr_pol_1",
      channel_id: "general",
      tool_name: "assistant_hitl_policy",
      risk_level: "hitl_policy",
      summary: "Relax HITL policy",
      status: "pending",
      args_json: JSON.stringify({ action: "set_policy", domains: { vault: "auto" } }),
    });
    assert.match(policyCard.textContent, /Confirm/);
    assert.doesNotMatch(policyCard.textContent, /Allow for 30 minutes/);
  });
});

test("sw.js precaches all web JS assets and app.css consolidates dark theme and z-index scale", () => {
  const swJS = fs.readFileSync(new URL("./web/sw.js", import.meta.url), "utf8");
  const webFiles = fs.readdirSync(new URL("./web/", import.meta.url)).filter((f) => f.endsWith(".js") && f !== "sw.js");
  for (const f of webFiles) {
    assert.ok(swJS.includes(`"/assets/${f}"`), `expected sw.js APP_SHELL to include /assets/${f}`);
  }

  const css = fs.readFileSync(new URL("./web/app.css", import.meta.url), "utf8");
  assert.ok(css.includes("--bg: light-dark(#c5cdde, #292029);"), "expected consolidated light-dark() tokens in app.css");
  for (const zTok of ["--z-sticky", "--z-nav", "--z-floating", "--z-popover", "--z-overlay", "--z-drawer-backdrop", "--z-drawer", "--z-toast", "--z-skip"]) {
    assert.ok(css.includes(`${zTok}:`), `expected z-index token ${zTok} in :root`);
  }
  const literalZMatches = css.match(/^\s*z-index:\s*\d+\s*;/gm) || [];
  assert.equal(literalZMatches.length, 0, `expected all z-index rules to use var(--z-*), found: ${literalZMatches.join(", ")}`);
});

test("view modules (usage.js, overview.js, devices.js, system.js, slacker.js) render cleanly in mock DOM", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
    });
    doc.body = doc.createElement("body");
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevFetch = globalThis.fetch;
    const prevOverview = state.overview;
    const prevIsAdmin = state.isAdmin;

    try {
      // 1. usage.js
      const usageCard = renderUsageCard([
        {
          harness: "claude",
          plan: "Max",
          status: "ok",
          device: "laptop",
          source: "statusline",
          windows: [{ label: "5h", used_percent: 42, resets_at: new Date(Date.now() + 3600_000).toISOString() }],
          metrics: { model: "claude-sonnet-5.5", session_cost_usd: 1.25 },
        },
      ]);
      assert.match(usageCard.textContent, /Harness Usage & Quotas/);
      assert.match(usageCard.textContent, /42%/);
      assert.match(usageCard.textContent, /No data reported yet/);

      // 2. overview.js
      state.isAdmin = true;
      state.overview = {
        server: { version: "v1.0.0", commit: "abc1234", uptime_seconds: 3600, lighthouse_ip: "10.213.0.1" },
        agents: { live: 2, working: 1, waiting: 1, idle: 0, closed: 3 },
        memory: { active: 10, always_count: 2, searchable_count: 8, pending_proposals: 1 },
        curator: { enabled: true, configured: true, pending_jobs: 0 },
        devices: { active: 3, admins: 1, managed: 1, mobiles: 1, expiring_soon: 0, outdated: 0, revoked: 0 },
        nodes: { online: 2, total: 2 },
        usage: [],
      };
      globalThis.fetch = async (url) => {
        const jsonResp = (body) => ({ ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify(body) });
        if (url === "/v1/sessions") {
          return jsonResp({
            sessions: [{ session_id: "s1", name: "fleet-ci", device: "laptop", harness: "claude", state: "waiting_permission", pending_action: { tool: "bash", detail: "ls" } }],
          });
        }
        if (url === "/v1/devices") {
          return jsonResp({
            devices: [{ name: "laptop", ip: "10.213.0.2", group: "admin", platform: "darwin", client_version: "go/abc1234", online: true, not_after: "2027-01-01T00:00:00Z" }],
          });
        }
        if (url === "/v1/pending") return jsonResp({ pending: [] });
        if (url === "/v1/revocations") return jsonResp({ revocations: [] });
        if (url === "/v1/ddns") return jsonResp({ configured: false });
        if (url === "/v1/tls") return jsonResp({ mode: "tlsdns", domain: "fleet.example.com" });
        if (url === "/v1/nebula/status") return jsonResp({ watchdog: { enabled: true, burst_threshold: 3, burst_window_sec: 30 } });
        if (url.startsWith("/v1/logs")) return jsonResp({ lines: ["2026-12-07 INFO ready"] });
        if (url === "/v1/slacker/status") return jsonResp({ config: { enabled: true, accounts: {} }, counts: { queued: 0 }, runtimes: [] });
        if (url === "/v1/slacker/config") return jsonResp({ config: { enabled: true, accounts: {}, channel_map: [] } });
        if (url === "/v1/agents/config") return jsonResp({ config: {} });
        if (url.startsWith("/v1/paths")) return jsonResp({ paths: [] });
        throw new Error(`unexpected fetch in view smoke test: ${url}`);
      };

      const ovRoot = doc.createElement("div");
      await renderOverview(ovRoot, { signal: null, navigate: () => {}, refresh: () => {} });
      assert.match(ovRoot.textContent, /Fleet Overview/);
      assert.match(ovRoot.textContent, /Waiting Agents/);

      // 3. devices.js
      const devRoot = doc.createElement("div");
      await renderDevices(devRoot, { signal: null, refresh: () => {} });
      assert.match(devRoot.textContent, /Devices/);
      assert.match(devRoot.textContent, /laptop/);
      assert.ok(devRoot.querySelectorAll("button").some((b) => b.textContent.includes("Approve Mac")));

      // 4. system.js
      const sysRoot = doc.createElement("div");
      await renderSystem(sysRoot, { signal: null, refresh: () => {}, navigate: () => {} }, "status");
      assert.match(sysRoot.textContent, /Lighthouse & PKI/);
      assert.match(sysRoot.textContent, /Route 53 Dynamic DNS/);

      const sysLogsRoot = doc.createElement("div");
      await renderSystem(sysLogsRoot, { signal: null, refresh: () => {}, navigate: () => {} }, "logs");
      assert.match(sysLogsRoot.textContent, /INFO ready/);

      // 5. slacker.js
      const slkRoot = doc.createElement("div");
      await renderSlacker(slkRoot, { signal: null, refresh: () => {}, navigate: () => {} }, "status");
      assert.match(slkRoot.textContent, /Socket Mode:/);
    } finally {
      globalThis.fetch = prevFetch;
      state.overview = prevOverview;
      state.isAdmin = prevIsAdmin;
    }
  });
});

test("tool call accounting separates top-level tools from inner bridge calls in timeline, widgets, and stream", async () => {
  const now = Date.parse("2026-12-08T16:00:05Z");
  assert.equal(
    formatActivityHeadline(
      {
        phase: "streaming",
        has_text: true,
        model: "anthropic/claude-haiku-5.5",
        tool_calls: 1,
        inner_tool_calls: 40,
        steps: [{ name: "code_exec", status: "ok" }],
      },
      0,
      now,
    ),
    "Writing (claude-haiku-5.5) · 1 tool · 40 inner calls",
  );
  assert.equal(
    formatActivityHeadline(
      {
        phase: "thinking",
        model: "anthropic/claude-haiku-5.5",
        tool_calls: 3,
        inner_tool_calls: 12,
      },
      0,
      now,
    ),
    "Thinking (claude-haiku-5.5) · 3 tools · 12 inner calls",
  );

  await withMockDOM((doc) => {
    const innerStep = renderToolStepItem({
      name: "mcp.gmail.search",
      summary: "inbox",
      status: "ok",
      duration_ms: 45,
      inner: true,
    });
    assert.ok(innerStep.classList.contains("is-inner"));
    assert.ok(innerStep.textContent.includes("inner"));

    // Split counts with sandbox run and inner calls (without double counting).
    const splitTimeline = renderWorkTimeline({
      steps: [
        { name: "mcp.gmail.search", status: "ok", duration_ms: 45, inner: true },
        { name: "mcp.gmail.read", status: "ok", duration_ms: 30, inner: true },
        { name: "code_exec", status: "ok", duration_ms: 120 },
      ],
      sandboxRuns: [{ data: { lang: "python", exit_code: 0, duration_ms: 120, tool_calls: 2 } }],
      renderSandboxRun: renderSandboxRunCard,
      toolCalls: 1,
      innerToolCalls: 40,
      visibility: "all",
    });
    const titleText = splitTimeline.querySelector(".work-timeline-title").textContent;
    assert.equal(titleText, "1 tool · 1 sandbox run · 40 inner calls");

    // Legacy tool_steps widget without inner flag or explicit counts remains backward compatible.
    const legacyTimeline = renderWorkTimeline({
      steps: [
        { name: "vault_search", status: "ok", duration_ms: 20 },
        { name: "vault_read", status: "ok", duration_ms: 15 },
      ],
      visibility: "all",
    });
    assert.ok(legacyTimeline.querySelector(".work-timeline-title").textContent.includes("2 tools"));

    // Thought-only visibility does not leak tool counts even when explicit counts are passed.
    const thoughtOnly = renderWorkTimeline({
      steps: [{ name: "code_exec", status: "ok" }],
      toolCalls: 3,
      innerToolCalls: 40,
      reasoning: "Checking state.",
      visibility: "thought",
    });
    assert.equal(thoughtOnly.querySelector(".work-timeline-title").textContent, "Thought process");

    // renderWidgetNode forwards tool_calls / inner_tool_calls from tool_steps widget data.
    const widgetNode = renderWidgetNode({
      kind: "tool_steps",
      data: {
        steps: [
          { name: "vault.read", status: "ok", inner: true },
          { name: "code_exec", status: "ok" },
        ],
        tool_calls: 1,
        inner_tool_calls: 45,
      },
    });
    assert.equal(widgetNode.querySelector(".work-timeline-title").textContent, "1 tool · 45 inner calls");

    // Stream controller keeps tool_calls at 1 while inner bridge tool_start/tool_done increment inner_tool_calls.
    const prevWin = globalThis.window;
    globalThis.window = { addEventListener: () => {}, removeEventListener: () => {} };
    try {
      const streamsBox = doc.createElement("div");
      const activityStripEl = doc.createElement("div");
      const statusDot = doc.createElement("span");
      const connectionBannerPill = doc.createElement("span");
      const autoApprovePill = doc.createElement("span");
      const ctrl = createChatStreamController({
        signal: null,
        activeChannel: "general",
        isEventsFeed: false,
        streamsBox,
        activityStripEl,
        statusDot,
        connectionBannerPill,
        autoApprovePill,
        getFocusedTopicID: () => "",
        getTopicByID: () => new Map(),
        getDetailVisibility: () => "all",
        isNearBottom: () => false,
        scrollMessagesToBottom: () => {},
        setFocusedTopic: () => {},
        syncStatusBarVisibility: () => {},
        loadChannelData: async () => {},
        renderChannelAttentionUI: () => {},
        fetchLocationStatus: () => {},
        onLocationUpdated: () => {},
        sessionsPane: null,
        syncDrawerCombinedBadge: () => {},
        dismissPendingApproval: () => {},
        onChannelReset: () => {},
      });
      try {
        ctrl.handleSSE({ detail: { type: "run_start", payload: { channel_id: "general", topic_id: "t1", data: { model: "anthropic/claude-haiku-5.5" } } } });
        ctrl.handleSSE({ detail: { type: "tool_start", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "top1", name: "code_exec" } } } });
        ctrl.handleSSE({ detail: { type: "tool_start", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "in1", name: "mcp.gmail.search", inner: true } } } });
        ctrl.handleSSE({ detail: { type: "tool_done", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "in1", name: "mcp.gmail.search", inner: true, status: "ok", duration_ms: 12 } } } });
        ctrl.handleSSE({ detail: { type: "tool_start", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "in2", name: "mcp.gmail.read", inner: true } } } });
        ctrl.handleSSE({ detail: { type: "tool_done", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "in2", name: "mcp.gmail.read", inner: true, status: "ok", duration_ms: 15 } } } });
        ctrl.handleSSE({ detail: { type: "tool_done", payload: { channel_id: "general", topic_id: "t1", data: { call_id: "top1", name: "code_exec", status: "ok", duration_ms: 50 } } } });
        assert.match(streamsBox.textContent, /1 tool · 2 inner calls/);
      } finally {
        ctrl.destroy();
      }
    } finally {
      globalThis.window = prevWin;
    }
  });
});

test("renderChat aggregates topics across channels, navigates on Open, stops remote runs, and refreshes on cross-channel SSE", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;

    const listeners = new Map();
    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    globalThis.window = {
      innerWidth: 1280,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: (t, fn) => {
        if (!listeners.has(t)) listeners.set(t, []);
        listeners.get(t).push(fn);
      },
      removeEventListener: () => {},
      scrollTo: () => {},
      navigator: {},
    };

    const genTopics = [
      { id: "top-gen", channel_id: "general", slug: "gen-chat", title: "General Chat", status: "ongoing", attention_state: "open", updated_at: "2026-12-08T10:00:00Z" },
    ];
    let allServerTopics = [
      ...genTopics,
      { id: "top-work", channel_id: "work", slug: "work-run", title: "Work Build", status: "ongoing", attention_state: "running", updated_at: "2026-12-08T10:05:00Z" },
    ];
    let msgFetchCount = 0;
    let allTopicsFetchCount = 0;
    const cancelCalls = [];
    const navigations = [];

    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? "OK" : "Error",
        text: async () => JSON.stringify(body),
      });
      if (method === "GET" && url === "/v1/assistant/channels") {
        return jsonResp(200, { channels: [{ id: "general", title: "General" }, { id: "work", title: "Work" }] });
      }
      if (method === "GET" && url === "/v1/assistant/status") {
        return jsonResp(200, { config: { configured: true, default_model: "haiku" } });
      }
      if (method === "GET" && url === "/v1/assistant/topics?channel=all") {
        allTopicsFetchCount += 1;
        return jsonResp(200, { channel: "all", topics: allServerTopics });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/messages")) {
        msgFetchCount += 1;
        return jsonResp(200, { channel: "general", messages: [], topics: genTopics, active_runs: [], queued_count: 0 });
      }
      if (method === "GET" && url.startsWith("/v1/assistant/approvals")) {
        return jsonResp(200, { approvals: [] });
      }
      if (method === "GET" && url === "/v1/assistant/location") {
        return jsonResp(200, { available: false });
      }
      if (method === "POST" && url === "/v1/assistant/channels/work/cancel") {
        cancelCalls.push(JSON.parse(init.body || "{}"));
        return jsonResp(200, { ok: true, cancelled_run: true, cancelled_queued: 0 });
      }
      throw new Error(`unexpected fetch: ${method} ${url}`);
    };

    try {
      const root = doc.createElement("div");
      const ac = new AbortController();
      await renderChat(root, { signal: ac.signal, navigate: (h) => navigations.push(h) }, "general");
      await new Promise((r) => setTimeout(r, 0));

      const drawer = root.querySelector(".topics-drawer");
      assert.ok(drawer, "expected topics drawer");
      assert.match(drawer.textContent, /Work Build/);
      assert.match(drawer.textContent, /#work/);

      // Combined badge reflects topics across both #general and #work (2 ongoing topics).
      const topBtnCount = root.querySelector(".topics-btn-count");
      assert.equal(topBtnCount && topBtnCount.textContent, "2");

      // Stop button on #work topic posts to /v1/assistant/channels/work/cancel.
      const workCard = walkNodes(drawer, (n) => n.classList && n.classList.contains("topic-card") && n.textContent.includes("Work Build"))[0];
      assert.ok(workCard);
      const stopBtn = walkNodes(workCard, (n) => n.tagName === "BUTTON" && n.textContent === "Stop")[0];
      assert.ok(stopBtn);
      stopBtn.click();
      await new Promise((r) => setTimeout(r, 0));
      assert.deepEqual(cancelCalls, [{ topic_id: "top-work", clear_queued: false }]);

      // Open button on #work topic navigates to #chat/work?topic=top-work.
      const openBtn = walkNodes(workCard, (n) => n.tagName === "BUTTON" && n.textContent === "Open")[0];
      assert.ok(openBtn);
      openBtn.click();
      assert.equal(navigations[0], "#chat/work?topic=top-work");

      // Cross-channel topics_updated SSE for #work refreshes topics?channel=all without reloading #general messages.
      const msgCountBefore = msgFetchCount;
      const allCountBefore = allTopicsFetchCount;
      allServerTopics = [
        ...allServerTopics,
        { id: "top-work-2", channel_id: "work", slug: "work-new", title: "Work Followup", status: "ongoing", attention_state: "open", updated_at: "2026-12-08T10:10:00Z" },
      ];
      for (const fn of listeners.get("fleet-sse") || []) {
        fn({ detail: { type: "topics_updated", payload: { channel_id: "work", topic_id: "top-work-2" } } });
      }
      await new Promise((r) => setTimeout(r, 360));
      assert.equal(msgFetchCount, msgCountBefore, "must not reload #general messages on #work SSE");
      assert.ok(allTopicsFetchCount > allCountBefore, "expected /v1/assistant/topics?channel=all refresh on #work SSE");
      assert.match(drawer.textContent, /Work Followup/);
      ac.abort();
    } finally {
      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
        state.routeCleanup = null;
      }
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
      globalThis.fetch = prevFetch;
    }
  });
});

test("chat_permissions.js renders tabbed UI, filters observed events, handles ACL/grant actions, and applies batch suggestions", async () => {
  await withMockDOM(async (doc) => {
    const root = doc.createElement("div");
    const calls = [];
    const uiState = { activeTab: "events", filterMode: "all", searchQuery: "", suggestions: null };
    renderPermissionsContent(
      root,
      {
        assistant_user: "fleet-assistant",
        untrusted_allow_network: false,
        observed_events: [
          { source: "slacker", type: "slack.message", sample_actor: "alice", count: 7, trusted: false },
          { source: "cli", type: "cli.manual", sample_actor: "owner", count: 2, trusted: true, rule_source: "rule:cli/cli.manual" },
        ],
        owner_policy: {
          event_trust: [{ source: "cli", type: "cli.manual", trust: "trusted", note: "owner manual" }],
        },
        path_statuses: [{ path: "/Users/owner/Notes", mode: "read_write", reason: "obsidian", entries: [{ Index: 0 }] }],
        active_grants: [{ channel_id: "general", topic_id: "top_1", domain: "vault", mode: "ttl_30m", purpose: "organize notes" }],
      },
      {
        onToggleUntrustedNetwork: (allow) => calls.push(["net", allow]),
        onSuggestEventTrust: async () => ({
          suggestions: [
            { source: "slacker", type: "slack.message", actor: "alice", suggested_trust: "trusted", reason: "teammate" },
            { source: "webhook", type: "ext.hook", actor: "bot", suggested_trust: "untrusted", reason: "external" },
          ],
        }),
        onUpsertEventTrust: (rule) => calls.push(["upsert_trust", rule]),
        onApplyEventTrustBatch: (rules) => calls.push(["batch_trust", rules]),
        onDeleteEventTrust: (rule) => calls.push(["del_trust", rule]),
        onGrantPathACL: (req) => calls.push(["grant_acl", req]),
        onRevokePathACL: (path) => calls.push(["revoke_acl", path]),
        onRevokeGrant: (g) => calls.push(["revoke_grant", g]),
      },
      uiState,
    );

    assert.match(root.textContent, /fleet-assistant/);
    assert.match(root.textContent, /slack\.message/);
    assert.match(root.textContent, /\/Users\/owner\/Notes/);
    assert.match(root.textContent, /organize notes/);

    const buttons = root.querySelectorAll("button");

    // 1. Tab switching updates active class and panel hidden classes.
    const aclsTabBtn = buttons.find((b) => b.textContent.includes("Host ACLs"));
    const eventsTabBtn = buttons.find((b) => b.textContent.includes("Event Trust"));
    assert.ok(aclsTabBtn && eventsTabBtn);
    aclsTabBtn.click();
    assert.equal(uiState.activeTab, "acls");
    assert.ok(aclsTabBtn.classList.contains("active"));
    eventsTabBtn.click();
    assert.equal(uiState.activeTab, "events");

    // 2. Filtering observed events narrows visible rows.
    const untrustedFilterBtn = buttons.find((b) => b.textContent === "Untrusted (1)");
    const allFilterBtn = buttons.find((b) => b.textContent === "All (2)");
    assert.ok(untrustedFilterBtn && allFilterBtn);
    untrustedFilterBtn.click();
    assert.equal(uiState.filterMode, "untrusted");
    allFilterBtn.click();

    // 3. Single toggle, ACL revoke, and Grant revoke handlers fire cleanly.
    const markTrustedBtn = root.querySelectorAll("button").find((b) => b.textContent === "Mark Trusted");
    assert.ok(markTrustedBtn, "expected Mark Trusted button");
    markTrustedBtn.click();
    assert.deepEqual(calls.pop(), [
      "upsert_trust",
      { source: "slacker", type: "slack.message", actor: "alice", trust: "trusted", note: "web permissions toggle" },
    ]);

    const revokeAclBtn = buttons.find((b) => b.textContent === "Revoke ACL");
    assert.ok(revokeAclBtn, "expected Revoke ACL button");
    revokeAclBtn.click();
    assert.deepEqual(calls.pop(), ["revoke_acl", "/Users/owner/Notes"]);

    const revokeGrantBtn = buttons.find((b) => b.textContent === "Revoke");
    assert.ok(revokeGrantBtn, "expected Revoke grant button");
    revokeGrantBtn.click();
    assert.equal(calls.pop()[0], "revoke_grant");

    // 4. Scan & Suggest renders Apply Trusted + Apply All and handles partial + full batch apply.
    const suggestBtn = buttons.find((b) => b.textContent === "Scan & Suggest (jev)");
    assert.ok(suggestBtn, "expected Scan & Suggest button");
    suggestBtn.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.match(root.textContent, /teammate/);
    assert.match(root.textContent, /external/);

    const applyTrustedBtn = root.querySelectorAll("button").find((b) => b.textContent === "Apply Trusted (1)");
    assert.ok(applyTrustedBtn, "expected Apply Trusted (1) button");
    applyTrustedBtn.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(calls.pop(), [
      "batch_trust",
      [{ source: "slacker", type: "slack.message", actor: "alice", trust: "trusted", note: "teammate" }],
    ]);
    assert.equal(uiState.suggestions.length, 1);

    const applyAllBtn = root.querySelectorAll("button").find((b) => b.textContent === "Apply All (1)");
    assert.ok(applyAllBtn, "expected Apply All (1) button");
    applyAllBtn.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(calls.pop(), [
      "batch_trust",
      [{ source: "webhook", type: "ext.hook", actor: "bot", trust: "untrusted", note: "external" }],
    ]);
    assert.equal(uiState.suggestions, null);

    const settingsJS = fs.readFileSync(new URL("./web/chat_settings.js", import.meta.url), "utf8");
    assert.ok(!settingsJS.includes("/v1/assistant/sandbox/build"), "chat_settings.js must not call removed /v1/assistant/sandbox/build");
    assert.ok(settingsJS.includes("openAssistantPermissionsModal"), "chat_settings.js must link to Permissions UI");
  });
});

test("cross-channel helpers and createTopicsDrawer aggregate, filter, tag, and restrict merges per channel", async () => {
  const gen1 = { id: "t-gen-1", channel_id: "general", slug: "dns", title: "DNS Fix", status: "ongoing", attention_state: "open", updated_at: "2026-12-08T10:00:00Z" };
  const gen2 = { id: "t-gen-2", channel_id: "general", slug: "ssl", title: "SSL Renewal", status: "ongoing", attention_state: "open", updated_at: "2026-12-08T09:00:00Z" };
  const work1 = { id: "t-work-1", channel_id: "work", slug: "deploy", title: "Prod Deploy", status: "ongoing", attention_state: "running", updated_at: "2026-12-08T11:00:00Z" };
  const ops1 = { id: "t-ops-1", channel_id: "fleet-ops", slug: "ci", title: "CI Alert", status: "ongoing", attention_state: "needs_user", updated_at: "2026-12-08T12:00:00Z" };

  assert.equal(canMergeTopics(gen1, gen2), true);
  assert.equal(canMergeTopics(gen1, work1), false);

  const mergedSnap = mergeChannelTopicsSnapshot([gen1, work1], "general", [{ id: "t-gen-2", slug: "ssl", title: "SSL Renewal" }]);
  assert.deepEqual(
    mergedSnap.map((t) => `${t.channel_id}:${t.id}`).sort(),
    ["general:t-gen-2", "work:t-work-1"],
  );

  const chips = collectDrawerChannelChips([work1, gen1, ops1, { id: "ev", channel_id: "events", status: "ongoing" }], "general");
  assert.deepEqual(
    chips.map((c) => c.channel),
    ["general", "fleet-ops", "work"],
  );

  await withMockDOM(() => {
    const focusCalls = [];
    const stopCalls = [];
    const drawer = createTopicsDrawer({
      onFocusTopic: (tid, topicObj) => focusCalls.push({ tid, ch: topicObj && topicObj.channel_id }),
      onStopTopic: (tid, topicObj) => stopCalls.push({ tid, ch: topicObj && topicObj.channel_id }),
      onMergeTopic: () => {},
    });
    drawer.update({
      channel: "general",
      topics: [gen1, gen2, work1, ops1],
      focusedTopicID: "t-gen-1",
    });

    assert.match(drawer.drawerEl.textContent, /Topics · All channels/);
    const cards = walkNodes(drawer.drawerEl, (n) => n.classList && n.classList.contains("topic-card"));
    assert.equal(cards.length, 4);

    // Other-channel cards show "Open" and #channel tag; active-channel focused card shows "Focused".
    const workCard = cards.find((c) => c.textContent.includes("Prod Deploy"));
    assert.ok(workCard && workCard.textContent.includes("#work"));
    const openBtn = walkNodes(workCard, (n) => n.tagName === "BUTTON" && n.textContent === "Open")[0];
    assert.ok(openBtn, "expected Open button on non-active channel topic");
    openBtn.click();
    assert.deepEqual(focusCalls.pop(), { tid: "t-work-1", ch: "work" });

    const stopBtn = walkNodes(workCard, (n) => n.tagName === "BUTTON" && n.textContent === "Stop")[0];
    assert.ok(stopBtn, "expected Stop button on running non-active channel topic");
    stopBtn.click();
    assert.deepEqual(stopCalls.pop(), { tid: "t-work-1", ch: "work" });

    // Cross-channel Merge picker only offers same-channel targets (gen1 only merges with gen2, work1 has no merge button).
    assert.equal(walkNodes(workCard, (n) => n.tagName === "BUTTON" && n.textContent === "Merge ▾").length, 0);
    const genCard = cards.find((c) => c.textContent.includes("DNS Fix"));
    assert.equal(walkNodes(genCard, (n) => n.tagName === "BUTTON" && n.textContent === "Merge ▾").length, 1);

    // Clicking channel chip filters drawer to that channel.
    const workChip = walkNodes(drawer.drawerEl, (n) => n.classList && n.classList.contains("chip") && n.textContent.includes("#work"))[0];
    assert.ok(workChip);
    workChip.click();
    assert.equal(drawer.getChannelFilter(), "work");
    assert.match(drawer.drawerEl.textContent, /Topics · #work/);
    assert.equal(walkNodes(drawer.drawerEl, (n) => n.classList && n.classList.contains("topic-card")).length, 1);
  });
});

test("chat_schedules pure helpers describe crons, format next runs, build presets, normalize, and filter", () => {
  assert.equal(describeCronExpr("0 16 * * 5", "EST", "EST"), "Fridays at 4:00 PM");
  assert.equal(describeCronExpr("0 16 * * 5", "PST", "EST"), "Fridays at 4:00 PM (PST)");
  assert.equal(describeCronExpr("0 8 * * 1-5", "EST", "EST"), "Weekdays at 8:00 AM");
  assert.equal(describeCronExpr("30 10 * * 0,6", "EST", "EST"), "Weekends at 10:30 AM");
  assert.equal(describeCronExpr("0 9 * * 1,3,5", "EST", "EST"), "Mon, Wed, Fri at 9:00 AM");
  assert.equal(describeCronExpr("0 9 * * *", "EST", "EST"), "Daily at 9:00 AM");
  assert.equal(describeCronExpr("*/15 * * * *"), "Every 15m");
  assert.equal(describeCronExpr("0 */2 * * *"), "Every 2h");
  assert.equal(describeCronExpr("45 * * * *"), "Hourly at :45");
  assert.equal(describeCronExpr("0 9 1 * *"), "Monthly on day 1 at 9:00 AM");
  assert.equal(describeCronExpr("0 9 1,15 1,6 *"), "Cron: 0 9 1,15 1,6 *");

  const nowMs = new Date(2026, 11, 8, 10, 0, 0).getTime();
  const in14m = new Date(nowMs + 14 * 60 * 1000).toISOString();
  const tomorrowISO = new Date(2026, 11, 9, 8, 0, 0).toISOString();
  const multiDayISO = new Date(2026, 11, 11, 16, 0, 0).toISOString();
  const pastISO = new Date(nowMs - 60 * 1000).toISOString();

  assert.equal(formatFutureRelTime(in14m, nowMs), "in 14m");
  assert.equal(formatFutureRelTime(new Date(nowMs + 3 * 3600 * 1000 + 15 * 60 * 1000).toISOString(), nowMs), "in 3h 15m");
  assert.equal(formatFutureRelTime(new Date(nowMs + (2 * 86400 + 23 * 3600) * 1000).toISOString(), nowMs), "in 2d 23h");
  assert.equal(formatFutureRelTime(new Date(nowMs + 20 * 1000).toISOString(), nowMs), "in <1m");
  assert.equal(formatFutureRelTime(pastISO, nowMs), "due now");

  const todayFmt = formatNextRun(in14m, nowMs);
  assert.match(todayFmt.primary, /^Today at /);
  assert.equal(todayFmt.countdown, "in 14m");
  assert.equal(todayFmt.overdue, false);

  const tomorrowFmt = formatNextRun(tomorrowISO, nowMs);
  assert.match(tomorrowFmt.primary, /^Tomorrow at /);

  const multiFmt = formatNextRun(multiDayISO, nowMs);
  assert.ok(!multiFmt.primary.startsWith("Today") && !multiFmt.primary.startsWith("Tomorrow"));

  const pastFmt = formatNextRun(pastISO, nowMs);
  assert.equal(pastFmt.overdue, true);
  assert.equal(pastFmt.countdown, "due now");

  assert.equal(formatNextRun("").primary, "—");
  assert.equal(formatNextRun("not-a-date").primary, "not-a-date");

  assert.equal(buildCronFromPreset({ frequency: "daily", timeHHMM: "07:15" }), "15 7 * * *");
  assert.equal(buildCronFromPreset({ frequency: "weekdays", timeHHMM: "08:00" }), "0 8 * * 1-5");
  assert.equal(buildCronFromPreset({ frequency: "weekly", timeHHMM: "16:00", weekdays: [5, 1] }), "0 16 * * 1,5");
  assert.equal(buildCronFromPreset({ frequency: "custom", customCron: "*/10 * * * *" }), "*/10 * * * *");

  const { active, inactive } = normalizeScheduleItems({
    server_tz_abbr: "EST",
    timers: [
      { id: "t-later", name: "weekly-brag", prompt: "Draft brag", schedule_kind: "cron", cron_expr: "0 16 * * 5", enabled: true, next_run_at: multiDayISO, channel_id: "briefing" },
      { id: "t-paused", name: "paused-job", prompt: "Old job", schedule_kind: "interval", interval_seconds: 300, enabled: false, channel_id: "general", updated_at: "2026-12-01T00:00:00Z" },
    ],
    notify_jobs: [
      { id: "nj-soon", title: "PR Sweep", description: "Check PRs", mode: "schedule", interval_seconds: 1800, status: "active", next_check_at: in14m, channel_id: "general" },
      { id: "nj-done", title: "Retired Job", description: "Done", mode: "schedule", interval_seconds: 600, status: "completed", channel_id: "general", updated_at: "2026-12-02T00:00:00Z" },
    ],
    builtin: [
      { id: "builtin:digest", kind: "digest", name: "Event Digest", description: "Summary", schedule_label: "Daily at 08:30, 17:30", channel_id: "briefing", enabled: true, next_run_at: tomorrowISO },
      { id: "builtin:hb", kind: "heartbeat", name: "Heartbeat Checklist", description: "Checks", schedule_label: "Every 30m", channel_id: "briefing", enabled: true, next_run_at: "" },
    ],
  });
  assert.deepEqual(active.map((i) => i.id), ["nj-soon", "builtin:digest", "t-later", "builtin:hb"]);
  assert.deepEqual(inactive.map((i) => i.id), ["nj-done", "t-paused"]);

  assert.equal(filterScheduleItems(active, { kindFilter: "timer" }).length, 1);
  assert.equal(filterScheduleItems(active, { kindFilter: "notify_job" }).length, 1);
  assert.equal(filterScheduleItems(active, { kindFilter: "builtin" }).length, 2);
  assert.equal(filterScheduleItems(active, { query: "weekly-brag" }).length, 1);

  const askPrompt = formatAskAboutJobPrompt(active[2]);
  assert.match(askPrompt, /weekly-brag/);
  assert.match(askPrompt, /0 16 \* \* 5/);
  assert.match(askPrompt, /#briefing/);
});

test("createTopicsDrawer supports 3rd Jobs tab and loadChatDrawerPrefs persists jobs tab", async () => {
  const mem = new Map();
  const storage = {
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => mem.set(k, String(v)),
  };
  saveChatDrawerTab("jobs", storage);
  saveChatDrawerOpen(true, storage);
  assert.deepEqual(loadChatDrawerPrefs(storage, 1280), { open: true, tab: "jobs" });

  await withMockDOM((doc) => {
    const sessRoot = doc.createElement("div");
    sessRoot.className = "sessions-drawer-pane hidden";
    const jobsRoot = doc.createElement("div");
    jobsRoot.className = "schedules-drawer-pane hidden";
    let jobActivations = 0;
    let createClicks = 0;
    let refreshClicks = 0;
    const tabs = [];
    const drawer = createTopicsDrawer({
      sessionsPane: { rootEl: sessRoot, onActivate: () => {}, isSpawnOpen: () => false },
      schedulesPane: {
        rootEl: jobsRoot,
        onActivate: () => { jobActivations++; },
        onOpenCreate: () => { createClicks++; },
        onRefresh: () => { refreshClicks++; },
      },
      initialTab: "topics",
      onTabChange: (t) => tabs.push(t),
    });

    const tabBtns = walkNodes(drawer.drawerEl, (n) => n.classList && n.classList.contains("drawer-tab"));
    assert.equal(tabBtns.length, 3);
    assert.match(tabBtns[2].textContent, /Jobs/);

    drawer.setSchedulesBadge({ count: 4 });
    assert.match(tabBtns[2].textContent, /Jobs4/);

    drawer.setOpen(true);
    drawer.setActiveTab("jobs");
    assert.equal(drawer.getActiveTab(), "jobs");
    assert.equal(jobsRoot.classList.contains("hidden"), false);
    assert.equal(sessRoot.classList.contains("hidden"), true);
    assert.equal(jobActivations, 1);
    assert.deepEqual(tabs, ["jobs"]);

    const newJobBtn = walkNodes(drawer.drawerEl, (n) => n.tagName === "BUTTON" && n.textContent === "+ New" && !n.classList.contains("hidden"))[0];
    const refreshJobBtn = walkNodes(drawer.drawerEl, (n) => n.tagName === "BUTTON" && n.getAttribute("aria-label") === "Refresh scheduled jobs")[0];
    assert.ok(newJobBtn);
    assert.ok(refreshJobBtn);
    newJobBtn.click();
    refreshJobBtn.click();
    assert.equal(createClicks, 1);
    assert.equal(refreshClicks, 1);
  });
});

test("createSchedulesDrawerPane loads, filters, pauses, deletes, creates via modal, asks, and refreshes on SSE", async () => {
  await withMockDOM(async (doc) => {
    const prevFetch = globalThis.fetch;
    const prevWin = globalThis.window;
    const prevSetInterval = globalThis.setInterval;
    const prevClearInterval = globalThis.clearInterval;

    doc.body = doc.createElement("body");
    const prevModalOpen = state.modalOpen;
    state.modalOpen = false;
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    const modalBackdrop = doc.createElement("div");
    modalBackdrop.id = "modal-backdrop";
    modalBackdrop.className = "modal-backdrop hidden";
    const modalBox = doc.createElement("div");
    modalBox.className = "modal";
    const modalTitle = doc.createElement("h2");
    modalTitle.id = "modal-title";
    const modalBody = doc.createElement("div");
    modalBody.id = "modal-body";
    const modalClose = doc.createElement("button");
    modalClose.id = "modal-close";
    modalBox.append(modalTitle, modalClose, modalBody);
    modalBackdrop.appendChild(modalBox);
    doc.body.append(modalBackdrop, toastHost);
    doc._byId.set("toast-container", toastHost);
    doc._byId.set("modal-backdrop", modalBackdrop);
    doc._byId.set("modal-title", modalTitle);
    doc._byId.set("modal-body", modalBody);
    doc._byId.set("modal-close", modalClose);

    globalThis.window = { isSecureContext: false };
    globalThis.setInterval = () => 1;
    globalThis.clearInterval = () => {};

    let timers = [
      {
        id: "tmr-brag",
        channel_id: "briefing",
        name: "weekly-brag",
        prompt: "Summarize weekly wins",
        schedule_kind: "cron",
        cron_expr: "0 16 * * 5",
        enabled: true,
        run_count: 3,
        next_run_at: new Date(Date.now() + 86400000).toISOString(),
        last_run_at: new Date(Date.now() - 86400000).toISOString(),
      },
    ];
    const notifyJobs = [
      {
        id: "nj-1",
        title: "Stale PR Watch",
        description: "Check stale PRs",
        mode: "schedule",
        interval_seconds: 1800,
        status: "active",
        channel_id: "general",
        next_check_at: new Date(Date.now() + 900000).toISOString(),
      },
    ];
    const builtin = [
      {
        id: "builtin:digest",
        kind: "digest",
        name: "Event Digest",
        description: "Daily event summary",
        schedule_label: "Daily at 08:30, 17:30 (EST)",
        channel_id: "briefing",
        enabled: true,
        next_run_at: new Date(Date.now() + 3600000).toISOString(),
        settings_tab: "alerts",
      },
    ];

    const calls = [];
    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const body = init.body ? JSON.parse(init.body) : null;
      calls.push({ method, url, body });
      const jsonResp = (status, data) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: "OK",
        text: async () => JSON.stringify(data),
      });
      if (method === "GET" && url === "/v1/assistant/schedules?include_inactive=1") {
        return jsonResp(200, {
          server_timezone: "America/New_York",
          server_tz_abbr: "EST",
          server_tz_offset: "UTC-05:00",
          timers,
          notify_jobs: notifyJobs,
          builtin,
          counts: { active_timers: timers.filter((t) => t.enabled).length, active_notify_jobs: 1, active_builtin: 1, total_active: timers.filter((t) => t.enabled).length + 2 },
        });
      }
      if (method === "POST" && url === "/v1/assistant/timers") {
        const created = { id: "tmr-new", enabled: true, next_run_at: new Date(Date.now() + 3600000).toISOString(), ...body };
        timers = [...timers, created];
        return jsonResp(200, { timer: created });
      }
      if (method === "PATCH" && url === "/v1/assistant/timers/tmr-brag") {
        timers = timers.map((t) => (t.id === "tmr-brag" ? { ...t, ...body, next_run_at: body.enabled ? t.next_run_at : "" } : t));
        return jsonResp(200, { timer: timers[0] });
      }
      if (method === "DELETE" && url === "/v1/assistant/timers/tmr-brag") {
        timers = timers.filter((t) => t.id !== "tmr-brag");
        return jsonResp(200, { ok: true });
      }
      return jsonResp(404, { error: "not found" });
    };

    const asked = [];
    const badges = [];
    const pane = createSchedulesDrawerPane({
      activeChannel: "general",
      onPrefillChat: (txt) => asked.push(txt),
      onBadgeChange: (info) => badges.push(info.count),
    });

    try {
      pane.onActivate();
      await new Promise((r) => setTimeout(r, 15));

      assert.equal(badges[badges.length - 1], 3);
      assert.match(pane.rootEl.textContent, /weekly-brag/);
      assert.match(pane.rootEl.textContent, /Stale PR Watch/);
      assert.match(pane.rootEl.textContent, /Event Digest/);
      assert.match(pane.rootEl.textContent, /0 16 \* \* 5/);

      const timersChip = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent.startsWith("Timers"))[0];
      assert.ok(timersChip);
      timersChip.click();
      assert.match(pane.rootEl.textContent, /weekly-brag/);
      assert.doesNotMatch(pane.rootEl.textContent, /Stale PR Watch/);

      const askBtn = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Ask")[0];
      assert.ok(askBtn);
      askBtn.click();
      assert.equal(asked.length, 1);
      assert.match(asked[0], /weekly-brag/);

      const pauseBtn = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Pause")[0];
      assert.ok(pauseBtn);
      pauseBtn.click();
      await new Promise((r) => setTimeout(r, 15));
      assert.ok(calls.some((c) => c.method === "PATCH" && c.url === "/v1/assistant/timers/tmr-brag" && c.body.enabled === false));
      assert.equal(badges[badges.length - 1], 2);

      const pausedToggle = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent.includes("Paused & completed"))[0];
      assert.ok(pausedToggle);
      pausedToggle.click();
      const delBtn = walkNodes(pane.rootEl, (n) => n.tagName === "BUTTON" && n.textContent === "Delete")[0];
      assert.ok(delBtn);
      delBtn.click();
      await new Promise((r) => setTimeout(r, 5));
      const confirmBtn = walkNodes(modalBody, (n) => n.tagName === "BUTTON" && n.textContent === "Delete")[0];
      assert.ok(confirmBtn);
      confirmBtn.click();
      await new Promise((r) => setTimeout(r, 15));
      assert.ok(calls.some((c) => c.method === "DELETE" && c.url === "/v1/assistant/timers/tmr-brag"));

      // openTimerModal creates a new cron timer via POST
      let modalSaved = 0;
      openTimerModal({
        defaultChannel: "briefing",
        onSaved: async () => {
          modalSaved++;
        },
      });
      const nameInput = walkNodes(modalBody, (n) => n.tagName === "INPUT" && n.getAttribute("placeholder") === "e.g. weekly-brag")[0];
      const promptInput = walkNodes(modalBody, (n) => n.tagName === "TEXTAREA")[0];
      const createBtn = walkNodes(modalBody, (n) => n.tagName === "BUTTON" && n.textContent === "Create Timer")[0];
      assert.ok(nameInput && promptInput && createBtn);
      nameInput.value = "standup-reminder";
      promptInput.value = "Post standup summary";
      createBtn.click();
      await new Promise((r) => setTimeout(r, 15));
      assert.equal(modalSaved, 1);
      assert.ok(calls.some((c) => c.method === "POST" && c.url === "/v1/assistant/timers" && c.body.name === "standup-reminder"));

      // Live SSE triggers debounced reload
      const preSSECalls = calls.filter((c) => c.url.includes("/v1/assistant/schedules")).length;
      pane.handleSSE("timers_updated", { action: "upserted" });
      await new Promise((r) => setTimeout(r, 320));
      const postSSECalls = calls.filter((c) => c.url.includes("/v1/assistant/schedules")).length;
      assert.equal(postSSECalls, preSSECalls + 1);
    } finally {
      pane.destroy();
      state.modalOpen = prevModalOpen;
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.setInterval = prevSetInterval;
      globalThis.clearInterval = prevClearInterval;
    }
  });
});

test("renderChat displays Jobs button with active count and toggles Jobs tab via click or Cmd/Ctrl+Shift+J", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;
    const prevOverview = state.overview;

    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    const winListeners = new Map();
    globalThis.window = {
      innerWidth: 1280,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        winListeners.set(t, (winListeners.get(t) || []).filter((f) => f !== fn));
      },
      scrollTo: () => {},
      navigator: {},
    };
    state.overview = { assistant: { active_schedules: 4, enabled_timers: 2 } };

    globalThis.fetch = async (url) => {
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: "OK",
        text: async () => JSON.stringify(body),
      });
      if (url === "/v1/assistant/channels") return jsonResp(200, { channels: [{ id: "general", title: "General" }] });
      if (url === "/v1/assistant/status") return jsonResp(200, { config: { configured: true, default_model: "haiku" } });
      if (url === "/v1/assistant/topics?channel=all") return jsonResp(200, { channel: "all", topics: [] });
      if (url.startsWith("/v1/assistant/messages")) return jsonResp(200, { channel: "general", messages: [], topics: [], active_runs: [], queued_count: 0 });
      if (url.startsWith("/v1/assistant/approvals")) return jsonResp(200, { approvals: [] });
      if (url === "/v1/assistant/location") return jsonResp(200, { available: false });
      if (url === "/v1/sessions") return jsonResp(200, { sessions: [] });
      if (url === "/v1/assistant/schedules?include_inactive=1") {
        return jsonResp(200, {
          server_timezone: "America/New_York",
          server_tz_abbr: "EST",
          timers: [{ id: "tmr-1", name: "weekly-brag", prompt: "Weekly brag", schedule_kind: "cron", cron_expr: "0 16 * * 5", enabled: true, channel_id: "briefing", next_run_at: new Date(Date.now() + 86400000).toISOString() }],
          notify_jobs: [],
          builtin: [],
        });
      }
      return jsonResp(200, {});
    };

    const main = doc.createElement("main");
    doc.body.appendChild(main);

    try {
      await renderChat(main, { signal: null, navigate: () => {}, refresh: () => {} }, "general");
      const jobsBtn = walkNodes(main, (n) => n.classList && n.classList.contains("jobs-toggle-btn"))[0];
      assert.ok(jobsBtn);
      assert.match(jobsBtn.textContent, /4/);

      jobsBtn.click();
      await new Promise((r) => setTimeout(r, 15));
      const drawer = walkNodes(main, (n) => n.classList && n.classList.contains("topics-drawer"))[0];
      assert.ok(drawer.classList.contains("open"));
      assert.match(drawer.textContent, /weekly-brag/);
      assert.match(jobsBtn.textContent, /1/);

      // More menu Scheduled Jobs item also opens Jobs tab
      const jobsMenuItem = walkNodes(main, (n) => n.classList && n.classList.contains("chat-more-item") && n.textContent.includes("Scheduled Jobs"))[0];
      assert.ok(jobsMenuItem);
      drawer.classList.remove("open");
      jobsMenuItem.click();
      assert.ok(drawer.classList.contains("open"));

      // Cmd/Ctrl+Shift+J closes when already on Jobs tab, then reopens
      const keyHandler = (winListeners.get("keydown") || [])[0];
      assert.ok(keyHandler);
      keyHandler({ metaKey: true, shiftKey: true, key: "J", preventDefault: () => {} });
      assert.equal(drawer.classList.contains("open"), false);
      keyHandler({ ctrlKey: true, shiftKey: true, key: "j", preventDefault: () => {} });
      assert.equal(drawer.classList.contains("open"), true);
    } finally {
      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
      state.overview = prevOverview;
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("app.js registers timers_updated, notify_jobs_updated, and digest_updated in SSE_EVENT_TYPES", () => {
  const appJS = fs.readFileSync(new URL("./web/app.js", import.meta.url), "utf8");
  assert.ok(appJS.includes('"timers_updated"'), "expected app.js SSE_EVENT_TYPES to include timers_updated");
  assert.ok(appJS.includes('"notify_jobs_updated"'), "expected app.js SSE_EVENT_TYPES to include notify_jobs_updated");
  assert.ok(appJS.includes('"digest_updated"'), "expected app.js SSE_EVENT_TYPES to include digest_updated");
});

test("groupAttentionItems, filterAttentionFeed, and renderInbox support Digest dismiss and escalate with prompt", async () => {
  const sampleFeed = {
    agents: [],
    topics: [],
    approvals: [],
    mutes: [],
    notify_jobs: [],
    digest: [
      {
        id: "dig-1",
        category: "github",
        source: "github",
        title: "CI Digest (3 events)",
        summary: "3 repo updates batched.",
        bullets: ["PR #1 opened", "PR #2 review"],
        event_count: 3,
        target_channel: "work",
        status: "unread",
        updated_at: "2026-12-08T12:00:00Z",
      },
      {
        id: "dig-2",
        category: "infra",
        source: "infra",
        title: "Disk notice",
        summary: "85% usage on staging",
        event_count: 1,
        target_channel: "general",
        status: "unread",
        updated_at: "2026-12-08T11:00:00Z",
      },
    ],
    counts: { total: 0, waiting_agents: 0, idle_agents: 0, topics: 0, approvals: 0, unread_digest: 2 },
  };
  const grouped = groupAttentionItems(sampleFeed);
  assert.equal(grouped.digest.length, 2);
  assert.equal(grouped.counts.unread_digest, 2);
  const onlyDigest = filterAttentionFeed(sampleFeed, "digest");
  assert.equal(onlyDigest.digest.length, 2);
  assert.equal(onlyDigest.approvals.length, 0);

  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.body = doc.createElement("body");
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);

    const prevWin = globalThis.window;
    const prevFetch = globalThis.fetch;
    globalThis.window = {
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => true,
      navigator: {},
    };

    const requests = [];
    let currentDigest = structuredClone(sampleFeed.digest);
    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      const bodyObj = init.body ? JSON.parse(init.body) : null;
      requests.push({ method, url, body: bodyObj });
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: "OK",
        text: async () => JSON.stringify(body),
      });
      if (method === "GET" && url === "/v1/assistant/attention") {
        return jsonResp(200, {
          agents: [], topics: [], approvals: [], mutes: [], notify_jobs: [],
          digest: currentDigest,
          counts: { total: 0, waiting_agents: 0, idle_agents: 0, topics: 0, approvals: 0, unread_digest: currentDigest.length },
        });
      }
      if (method === "POST" && url === "/v1/assistant/digest/dig-2/dismiss") {
        currentDigest = currentDigest.filter((d) => d.id !== "dig-2");
        return jsonResp(200, { ok: true });
      }
      if (method === "POST" && url === "/v1/assistant/digest/dig-1/escalate") {
        currentDigest = currentDigest.filter((d) => d.id !== "dig-1");
        return jsonResp(200, { ok: true, channel_id: bodyObj.channel_id, topic_id: "top-esc-1" });
      }
      return jsonResp(200, {});
    };

    const ac = new AbortController();
    const navigated = [];
    try {
      const root = doc.createElement("div");
      await renderInbox(root, { signal: ac.signal, navigate: (h) => navigated.push(h) }, "digest");

      const cards = () => walkNodes(root, (n) => n.classList && n.classList.contains("inbox-card"));
      assert.equal(cards().length, 2);
      assert.match(cards()[0].textContent, /3 events/);
      assert.match(cards()[0].textContent, /PR #2 review/);

      // Dismiss second card.
      const dismissBtn = walkNodes(cards()[1], (n) => n.tagName === "BUTTON" && n.textContent === "Dismiss")[0];
      dismissBtn.click();
      await new Promise((r) => setTimeout(r, 10));
      assert.ok(requests.some((r) => r.method === "POST" && r.url === "/v1/assistant/digest/dig-2/dismiss"));
      assert.equal(cards().length, 1);

      // Expand Escalate drawer on first card, set channel & custom focus note, submit.
      const escToggle = walkNodes(cards()[0], (n) => n.tagName === "BUTTON" && n.textContent === "Escalate")[0];
      escToggle.click();
      const escBox = walkNodes(cards()[0], (n) => n.classList && n.classList.contains("digest-escalate-box"))[0];
      assert.equal(escBox.classList.contains("hidden"), false);
      const chSel = walkNodes(escBox, (n) => n.tagName === "SELECT")[0];
      const noteTA = walkNodes(escBox, (n) => n.tagName === "TEXTAREA")[0];
      const sendBtn = walkNodes(escBox, (n) => n.tagName === "BUTTON" && n.textContent === "Send to Assistant")[0];
      chSel.value = "work";
      noteTA.value = "Focus only on PR #2 blocker.";
      sendBtn.click();
      await new Promise((r) => setTimeout(r, 15));

      const escReq = requests.find((r) => r.url === "/v1/assistant/digest/dig-1/escalate");
      assert.ok(escReq);
      assert.deepEqual(escReq.body, { channel_id: "work", note: "Focus only on PR #2 blocker." });
      assert.deepEqual(navigated, ["#chat/work?topic=top-esc-1"]);
    } finally {
      ac.abort();
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
    }
  });
});

test("openInboxModal preserves routeCleanup and renderChat exposes 1-click Inbox button & Cmd/Ctrl+Shift+I", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
      removeEventListener: { value: () => {}, configurable: true },
    });
    doc.documentElement = doc.createElement("html");
    doc.documentElement.style.setProperty = () => {};
    doc.body = doc.createElement("body");
    doc.createElementNS = (_ns, tag) => doc.createElement(tag);
    doc.addEventListener = () => {};
    doc.removeEventListener = () => {};
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);
    const backdrop = doc.createElement("div");
    backdrop.id = "modal-backdrop";
    backdrop.className = "modal-backdrop hidden";
    const modalBox = doc.createElement("div");
    modalBox.className = "modal";
    const titleEl = doc.createElement("h3");
    titleEl.id = "modal-title";
    const bodyEl = doc.createElement("div");
    bodyEl.id = "modal-body";
    const closeBtn = doc.createElement("button");
    closeBtn.id = "modal-close";
    modalBox.appendChild(titleEl);
    modalBox.appendChild(bodyEl);
    modalBox.appendChild(closeBtn);
    backdrop.appendChild(modalBox);
    doc._byId.set("modal-backdrop", backdrop);
    doc._byId.set("modal-title", titleEl);
    doc._byId.set("modal-body", bodyEl);
    doc._byId.set("modal-close", closeBtn);

    const prevWin = globalThis.window;
    const prevStorage = globalThis.localStorage;
    const prevFetch = globalThis.fetch;
    const prevOverview = state.overview;
    const store = new Map();
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    };
    const winListeners = new Map();
    globalThis.window = {
      innerWidth: 1280,
      innerHeight: 800,
      location: { hash: "#chat/general" },
      addEventListener: (t, fn) => {
        if (!winListeners.has(t)) winListeners.set(t, []);
        winListeners.get(t).push(fn);
      },
      removeEventListener: (t, fn) => {
        winListeners.set(t, (winListeners.get(t) || []).filter((f) => f !== fn));
      },
      dispatchEvent: () => true,
      scrollTo: () => {},
      navigator: {},
    };
    state.overview = { assistant: { attention_count: 2, unread_digest: 3 } };
    globalThis.fetch = async (url) => {
      const jsonResp = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: "OK",
        text: async () => JSON.stringify(body),
      });
      if (url === "/v1/assistant/channels") return jsonResp(200, { channels: [{ id: "general", title: "General" }] });
      if (url === "/v1/assistant/status") return jsonResp(200, { config: { configured: true, default_model: "haiku" } });
      if (url === "/v1/assistant/topics?channel=all") return jsonResp(200, { channel: "all", topics: [] });
      if (url.startsWith("/v1/assistant/messages")) return jsonResp(200, { channel: "general", messages: [], topics: [], active_runs: [], queued_count: 0 });
      if (url.startsWith("/v1/assistant/approvals")) return jsonResp(200, { approvals: [] });
      if (url === "/v1/assistant/location") return jsonResp(200, { available: false });
      if (url === "/v1/sessions") return jsonResp(200, { sessions: [] });
      if (url === "/v1/assistant/attention") {
        return jsonResp(200, {
          agents: [], topics: [], approvals: [], mutes: [], notify_jobs: [],
          digest: [{ id: "d1", category: "github", source: "github", title: "Digest One", summary: "Summary", status: "unread" }],
          counts: { total: 0, unread_digest: 1 },
        });
      }
      return jsonResp(200, {});
    };

    const main = doc.createElement("main");
    doc.body.appendChild(main);
    try {
      await renderChat(main, { signal: null, navigate: () => {}, refresh: () => {} }, "general");
      const chatCleanup = state.routeCleanup;
      assert.equal(typeof chatCleanup, "function");

      const inboxBtn = walkNodes(main, (n) => n.classList && n.classList.contains("inbox-toggle-btn"))[0];
      assert.ok(inboxBtn);
      assert.match(inboxBtn.textContent, /5/);

      // Direct click opens fullscreen modal and preserves chat routeCleanup.
      inboxBtn.click();
      await new Promise((r) => setTimeout(r, 15));
      assert.equal(modalBox.classList.contains("modal-fullscreen"), true);
      assert.equal(state.routeCleanup, chatCleanup);
      assert.match(bodyEl.textContent, /Digest One/);
      closeModal();

      // Cmd/Ctrl+Shift+I shortcut opens fullscreen modal.
      const keyHandler = (winListeners.get("keydown") || [])[0];
      assert.ok(keyHandler);
      keyHandler({ metaKey: true, shiftKey: true, key: "i", preventDefault: () => {} });
      await new Promise((r) => setTimeout(r, 15));
      assert.equal(modalBox.classList.contains("modal-fullscreen"), true);
      closeModal();

      // openInboxModal directly works cleanly with navigation closing modal.
      const navs = [];
      openInboxModal({ navigate: (h) => navs.push(h) }, { tab: "digest" });
      await new Promise((r) => setTimeout(r, 10));
      assert.equal(backdrop.classList.contains("hidden"), false);
      closeModal();
    } finally {
      closeModal();
      if (typeof state.routeCleanup === "function") {
        state.routeCleanup();
      }
      state.overview = prevOverview;
      globalThis.fetch = prevFetch;
      globalThis.window = prevWin;
      globalThis.localStorage = prevStorage;
    }
  });
});

test("notify_jobs.js and chat_schedules.js support Tiered rule fields, watches, and general defaults", async () => {
  await withMockDOM(async (doc, FakeNode) => {
    Object.defineProperties(FakeNode.prototype, {
      childNodes: { get() { return this.children; }, configurable: true },
      parentElement: { get() { return this.parentNode; }, configurable: true },
      options: { get() { return this.children; }, configurable: true },
    });
    doc.body = doc.createElement("body");
    const toastHost = doc.createElement("div");
    toastHost.id = "toast-container";
    doc.body.appendChild(toastHost);
    const backdrop = doc.createElement("div");
    backdrop.id = "modal-backdrop";
    backdrop.className = "modal-backdrop hidden";
    const modalBox = doc.createElement("div");
    modalBox.className = "modal";
    const titleEl = doc.createElement("h3");
    titleEl.id = "modal-title";
    const bodyEl = doc.createElement("div");
    bodyEl.id = "modal-body";
    const closeBtn = doc.createElement("button");
    closeBtn.id = "modal-close";
    modalBox.appendChild(titleEl);
    modalBox.appendChild(bodyEl);
    modalBox.appendChild(closeBtn);
    backdrop.appendChild(modalBox);
    doc._byId.set("modal-backdrop", backdrop);
    doc._byId.set("modal-title", titleEl);
    doc._byId.set("modal-body", bodyEl);
    doc._byId.set("modal-close", closeBtn);

    const prevFetch = globalThis.fetch;
    let postedJob = null;
    globalThis.fetch = async (url, init = {}) => {
      if (url === "/v1/assistant/notify-jobs" && init.method === "POST") {
        postedJob = JSON.parse(init.body);
      }
      return { ok: true, status: 200, statusText: "OK", text: async () => JSON.stringify({ job: postedJob || {} }) };
    };
    try {
      const sec = renderNotifyJobsSection([{
        id: "nj-det",
        title: "CI Watcher",
        description: "Trigger on failed CI",
        mode: "event",
        evaluator: "deterministic",
        match_query: "type:github.ci.failed severity>=warn",
        debounce_seconds: 15,
        auto_complete: true,
        indefinite: true,
      }], [], () => {});
      assert.match(sec.textContent, /deterministic/);
      assert.match(sec.textContent, /Auto-complete/);
      assert.match(sec.textContent, /Debounce 15s/);
      assert.match(sec.textContent, /Query: type:github\.ci\.failed/);

      openCreateNotifyJobModal(() => {});
      const inputs = walkNodes(bodyEl, (n) => n.tagName === "INPUT");
      const textareas = walkNodes(bodyEl, (n) => n.tagName === "TEXTAREA");
      const selects = walkNodes(bodyEl, (n) => n.tagName === "SELECT");
      inputs[0].value = "PR Merge Watch";
      textareas[0].value = "Notify once merged";
      const qIn = inputs.find((n) => (n.placeholder || n.getAttribute("placeholder") || "").includes("Tier-0 DSL"));
      const debIn = inputs.find((n) => (n.placeholder || n.getAttribute("placeholder") || "").includes("no debounce"));
      const autoChk = inputs.filter((n) => (n.type || n.getAttribute("type")) === "checkbox")[1];
      const evalSel = selects.find((s) => (s.textContent || "").includes("Deterministic"));
      qIn.value = "type:github.pr.merged";
      evalSel.value = "deterministic";
      debIn.value = "25";
      autoChk.checked = true;
      const saveBtn = walkNodes(bodyEl, (n) => n.tagName === "BUTTON" && n.textContent === "Create Notify Job")[0];
      saveBtn.click();
      await new Promise((r) => setTimeout(r, 10));
      assert.equal(postedJob.match_query, "type:github.pr.merged");
      assert.equal(postedJob.evaluator, "deterministic");
      assert.equal(postedJob.debounce_seconds, 25);
      assert.equal(postedJob.auto_complete, true);
      assert.equal(postedJob.channel_id, "general");
    } finally {
      globalThis.fetch = prevFetch;
      closeModal();
    }
  });

  const norm = normalizeScheduleItems({
    timers: [{ id: "tmr-default", name: "t", prompt: "p", schedule_kind: "interval", interval_seconds: 60, enabled: true }],
    event_rules: [{ id: "nj-r1", title: "DSL Rule", description: "match ci", evaluator: "deterministic", match_query: "type:github.ci.failed", debounce_seconds: 10, status: "active" }],
    watches: [{ id: "w-1", target_session: "laptop:claude:s1", target_name: "worker-1", events: ["idle", "closed"], once: true }],
  });
  assert.equal(norm.active.length, 3);
  assert.equal(norm.active.find((x) => x.id === "tmr-default").channel_id, "general");
  assert.equal(filterScheduleItems(norm.active, { kindFilter: "event_rule" }).length, 1);
  assert.equal(filterScheduleItems(norm.active, { kindFilter: "watch" }).length, 1);
});
