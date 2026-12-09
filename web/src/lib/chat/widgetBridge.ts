import {
  getStringProp,
  isBoolean,
  isJsonArray,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
} from '../decode';

const MAX_SUBMISSION_CHARS = 3500;
const PRIVILEGED_WIDGET_DIRECTIVES = new Set(['auto-approve', 'autoapprove', 'yolo']);

export type WidgetActionVerdict =
  | { kind: 'empty' }
  | { kind: 'block'; directive: string }
  | { kind: 'confirm'; action: string }
  | { kind: 'allow'; action: string };

export interface WidgetFrameMeta {
  mcpApp?: boolean;
  channelID?: string;
  msgID?: number;
  widgetIndex?: number;
  server?: string;
}

export interface WidgetFrameLike {
  style: { height?: string };
  contentWindow?: {
    postMessage(message: JsonValue, targetOrigin: string): void;
  } | null;
  _fleetMeta?: WidgetFrameMeta | null;
  _fleetModelContext?: JsonObject | null;
  _fleetConfirmSlot?: HTMLElement | null;
  _fleetCancelPendingConfirm?: (() => void) | null;
}

export interface WidgetBridgeMessageEvent {
  origin?: string;
  data?: JsonValue;
}

export interface WidgetConfirmRequest {
  text: string;
  label: string;
  verdict: Exclude<WidgetActionVerdict, { kind: 'empty' } | { kind: 'block' }>;
  source: string;
}

export interface WidgetPromptConfirmOptions {
  source?: string;
  confirmDialog?: (
    title: string,
    message: string,
    confirmLabel?: string,
    danger?: boolean
  ) => Promise<boolean>;
  onRequestConfirm?: (
    req: WidgetConfirmRequest,
    resolve: (accepted: boolean) => void
  ) => undefined | (() => void);
}

export interface WidgetBridgeDeps {
  confirmPrompt?: (
    text: string,
    info: {
      source: string;
      frame: WidgetFrameLike;
      verdict: Exclude<WidgetActionVerdict, { kind: 'empty' } | { kind: 'block' }>;
    }
  ) => Promise<boolean> | boolean;
  onBlocked?: (directive: string) => void;
  handleWidgetAction?: (text: string) => Promise<void> | void;
  getTheme?: () => string;
  onResize?: (height: number) => void;
  callWidgetMCPTool?: (
    meta: WidgetFrameMeta,
    toolName: string,
    toolArgs: JsonObject
  ) => Promise<JsonValue | undefined>;
}

type PromptGateOutcome =
  | { status: 'empty' }
  | { status: 'blocked'; directive: string }
  | { status: 'unconfirmed' }
  | { status: 'dismissed' }
  | { status: 'sent'; text: string };

function toScalarString(val: JsonValue | undefined) {
  if (isString(val)) {
    return val;
  }

  if (isNumber(val) || isBoolean(val)) {
    return String(val);
  }

  return '';
}

export function shouldHandleWidgetBridgeMessage(ev: WidgetBridgeMessageEvent | null | undefined) {
  return Boolean(ev && ev.origin === 'null' && isJsonObject(ev.data));
}

export function shouldHandleWidgetActionMessage(ev: WidgetBridgeMessageEvent | null | undefined) {
  if (ev?.origin !== 'null' || !isJsonObject(ev.data)) {
    return false;
  }

  return Boolean(ev.data.type === 'fleet-widget-action' && ev.data.action);
}

/**
 * Classify an action string sent from an interactive widget iframe.
 * Privileged directives like /auto-approve or /yolo are blocked; other leading slash commands require confirmation.
 */
export function classifyWidgetAction(action: JsonValue | undefined) {
  const trimmed = toScalarString(action).trim();

  if (!trimmed) {
    return { kind: 'empty' } satisfies WidgetActionVerdict;
  }

  const tokens = trimmed.split(/\s+/);

  for (const tok of tokens) {
    if (!tok.startsWith('/')) {
      break;
    }

    const key = tok.slice(1).toLowerCase();

    if (PRIVILEGED_WIDGET_DIRECTIVES.has(key)) {
      return { kind: 'block', directive: `/${key}` } satisfies WidgetActionVerdict;
    }
  }

  if (trimmed.startsWith('/')) {
    return { kind: 'confirm', action: trimmed } satisfies WidgetActionVerdict;
  }

  return { kind: 'allow', action: trimmed } satisfies WidgetActionVerdict;
}

function clampWidgetHeight(raw: JsonValue | undefined) {
  const n = isNumber(raw) ? raw : isString(raw) && raw.trim() !== '' ? Number(raw) : Number.NaN;

  if (!Number.isFinite(n)) {
    return null;
  }

  return Math.min(Math.max(Math.ceil(n), 48), 640);
}

function truncateText(str: string, maxLen: number) {
  if (str.length <= maxLen) {
    return str;
  }

  return `${str.slice(0, Math.max(0, maxLen - 1))}…`;
}

export function formatStructuredWidgetSubmission(
  action: JsonValue | undefined,
  payload?: JsonValue,
  label?: JsonValue,
  extraContext?: JsonObject | null
) {
  const act = toScalarString(action).trim();
  const lbl = toScalarString(label).trim();
  const body: JsonObject = {};

  if (act) {
    body.action = act;
  }

  if (payload !== undefined && payload !== null && payload !== '') {
    body.payload = payload;
  }

  if (extraContext && isJsonObject(extraContext) && Object.keys(extraContext).length > 0) {
    body.context = extraContext;
  }

  const hasBody = Object.keys(body).length > 0;
  const jsonStr = hasBody ? JSON.stringify(body) : '';

  if (act.startsWith('/')) {
    return truncateText(
      jsonStr && (payload !== undefined || extraContext) ? `${act} ${jsonStr}` : act,
      MAX_SUBMISSION_CHARS
    );
  }

  const heading = lbl || act || 'Widget submission';

  if (!jsonStr) {
    return heading;
  }

  return truncateText(`[Widget: ${heading}] ${jsonStr}`, MAX_SUBMISSION_CHARS);
}

function postRPCResult(
  frame: WidgetFrameLike,
  id: JsonValue | undefined,
  result: JsonValue | undefined
) {
  if (id === undefined || id === null || !frame.contentWindow) {
    return;
  }

  frame.contentWindow.postMessage({ jsonrpc: '2.0', id, result: result ?? null }, '*');
}

function postRPCError(
  frame: WidgetFrameLike,
  id: JsonValue | undefined,
  code: number,
  message: string
) {
  if (id === undefined || id === null || !frame.contentWindow) {
    return;
  }

  frame.contentWindow.postMessage(
    { jsonrpc: '2.0', id, error: { code, message: message || 'error' } },
    '*'
  );
}

function extractUIMessageText(params: JsonObject) {
  const direct = getStringProp(params, 'text').trim();

  if (direct) {
    return direct;
  }

  if (isJsonArray(params.content)) {
    const parts: string[] = [];

    for (const item of params.content) {
      if (isJsonObject(item)) {
        const text = getStringProp(item, 'text').trim();

        if (text) {
          parts.push(text);
        }
      }
    }

    return parts.join('\n').trim();
  }

  return isJsonObject(params.content) ? getStringProp(params.content, 'text').trim() : '';
}

function getPromptConfirmLabel(verdictKind: 'confirm' | 'allow', source?: string) {
  if (verdictKind === 'confirm') {
    return 'Widget requests sending a slash command:';
  }

  return source === 'ui/message'
    ? 'Widget requests sending a message:'
    : 'Widget wants to send prompt:';
}

function renderInlineConfirmSlot(
  slot: HTMLElement,
  labelText: string,
  promptText: string,
  onAccept: () => void,
  onDismiss: () => void
) {
  const container = document.createElement('div');
  container.className = 'flex flex-wrap items-center justify-between gap-2';
  container.setAttribute('role', 'region');
  container.setAttribute('aria-label', 'Confirm widget prompt');

  const body = document.createElement('div');
  body.className = 'flex flex-col gap-0.5 min-w-0 flex-[1_1_200px]';

  const labelEl = document.createElement('span');
  labelEl.className = 'text-xs text-text-soft';
  labelEl.textContent = labelText;

  const textEl = document.createElement('span');
  textEl.className = 'truncate text-text font-mono text-xs';
  textEl.textContent = truncateText(promptText, 180);
  textEl.title = promptText;

  body.append(labelEl, textEl);

  const actions = document.createElement('div');
  actions.className = 'flex flex-wrap items-center gap-1.5';

  const sendBtn = document.createElement('button');
  sendBtn.type = 'button';
  sendBtn.className = 'btn btn-sm btn-primary';
  sendBtn.textContent = 'Send';
  sendBtn.addEventListener('click', onAccept);

  const dismissBtn = document.createElement('button');
  dismissBtn.type = 'button';
  dismissBtn.className = 'btn btn-sm btn-ghost';
  dismissBtn.textContent = 'Dismiss';
  dismissBtn.addEventListener('click', onDismiss);

  actions.append(sendBtn, dismissBtn);
  container.append(body, actions);

  slot.replaceChildren(container);
  slot.classList.remove('hidden');
}

function fallbackConfirmDialog(promptText: string, opts: WidgetPromptConfirmOptions) {
  if (
    opts.confirmDialog &&
    (typeof document === 'undefined' || Boolean(document.getElementById('modal-backdrop')))
  ) {
    return opts.confirmDialog(
      'Confirm Widget Prompt',
      `A widget requested sending a message:\n\n${promptText}`,
      'Send',
      false
    );
  }

  return Promise.resolve(false);
}

/**
 * Require explicit parent-side user confirmation before forwarding a sandboxed widget prompt.
 * Renders an inline confirmation bar in frame._fleetConfirmSlot when available,
 * delegates to opts.onRequestConfirm for Svelte-managed UIs, or falls back to opts.confirmDialog.
 */
export function requestWidgetPromptConfirmation(
  frame: Partial<WidgetFrameLike> | null | undefined,
  rawText: JsonValue | undefined,
  opts: WidgetPromptConfirmOptions = {}
) {
  const verdict = classifyWidgetAction(rawText);

  if (verdict.kind === 'empty' || verdict.kind === 'block') {
    return Promise.resolve(false);
  }

  const promptText = verdict.action;
  const labelText = getPromptConfirmLabel(verdict.kind, opts.source);
  const slot = frame?._fleetConfirmSlot;

  if (!(slot || opts.onRequestConfirm)) {
    return fallbackConfirmDialog(promptText, opts);
  }

  frame?._fleetCancelPendingConfirm?.();

  return new Promise<boolean>((resolve) => {
    let settled = false;
    let cleanupCallback: (() => void) | undefined;
    const cancelFn = () => finish(false);

    const finish = (accepted: boolean) => {
      if (settled) {
        return;
      }

      settled = true;

      if (frame && frame._fleetCancelPendingConfirm === cancelFn) {
        frame._fleetCancelPendingConfirm = null;
      }

      cleanupCallback?.();

      if (slot) {
        slot.replaceChildren();
        slot.classList.add('hidden');
      }

      resolve(accepted);
    };

    if (frame) {
      frame._fleetCancelPendingConfirm = cancelFn;
    }

    if (slot) {
      renderInlineConfirmSlot(
        slot,
        labelText,
        promptText,
        () => finish(true),
        () => finish(false)
      );

      return;
    }

    if (opts.onRequestConfirm) {
      cleanupCallback = opts.onRequestConfirm(
        {
          text: promptText,
          label: labelText,
          verdict,
          source: opts.source || 'action',
        },
        finish
      );
    }
  });
}

async function gateAndDispatchWidgetPrompt(
  frame: WidgetFrameLike,
  rawText: JsonValue | undefined,
  source: string,
  deps: WidgetBridgeDeps
) {
  const verdict = classifyWidgetAction(rawText);

  if (verdict.kind === 'empty') {
    return { status: 'empty' } satisfies PromptGateOutcome;
  }

  if (verdict.kind === 'block') {
    deps.onBlocked?.(verdict.directive);

    return { status: 'blocked', directive: verdict.directive } satisfies PromptGateOutcome;
  }

  if (!deps.confirmPrompt) {
    return { status: 'unconfirmed' } satisfies PromptGateOutcome;
  }

  const approved = await deps.confirmPrompt(verdict.action, { source, frame, verdict });

  if (!approved) {
    return { status: 'dismissed' } satisfies PromptGateOutcome;
  }

  await deps.handleWidgetAction?.(verdict.action);

  return { status: 'sent', text: verdict.action } satisfies PromptGateOutcome;
}

async function handleUIMessageRPC(
  frame: WidgetFrameLike,
  id: JsonValue | undefined,
  params: JsonObject,
  deps: WidgetBridgeDeps
) {
  const text = extractUIMessageText(params);

  if (!text) {
    postRPCError(frame, id, -32_602, 'ui/message requires non-empty text content');

    return;
  }

  const outcome = await gateAndDispatchWidgetPrompt(frame, text, 'ui/message', deps);

  if (outcome.status === 'blocked') {
    postRPCError(frame, id, -32_001, `Blocked privileged widget directive (${outcome.directive})`);

    return;
  }

  if (outcome.status !== 'sent') {
    postRPCError(frame, id, -32_001, 'Widget message requires user confirmation');

    return;
  }

  postRPCResult(frame, id, { ok: true });
}

async function handleToolsCallRPC(
  frame: WidgetFrameLike,
  id: JsonValue | undefined,
  params: JsonObject,
  deps: WidgetBridgeDeps
) {
  const meta = frame._fleetMeta;
  const callTool = deps.callWidgetMCPTool;

  if (!(meta?.mcpApp && callTool)) {
    postRPCError(frame, id, -32_601, 'tools/call is only enabled on MCP App widgets');

    return;
  }

  const toolName = getStringProp(params, 'name').trim();

  if (!toolName) {
    postRPCError(frame, id, -32_602, 'tools/call requires params.name');

    return;
  }

  const toolArgs = isJsonObject(params.arguments) ? params.arguments : {};

  try {
    const res = await callTool(meta, toolName, toolArgs);
    postRPCResult(frame, id, res);
  } catch (err) {
    const msg = err instanceof Error && err.message ? err.message : 'MCP tool call failed';
    postRPCError(frame, id, -32_000, msg);
  }
}

async function dispatchWidgetRPC(data: JsonObject, frame: WidgetFrameLike, deps: WidgetBridgeDeps) {
  if (data.jsonrpc !== '2.0' || !isString(data.method)) {
    return false;
  }

  const id: JsonValue | undefined = Object.hasOwn(data, 'id') ? data.id : undefined;
  const params = isJsonObject(data.params) ? data.params : {};
  const getTheme = deps.getTheme ?? (() => 'light');

  switch (data.method) {
    case 'ui/initialize': {
      const hostCapabilities: JsonObject = frame._fleetMeta?.mcpApp
        ? { serverTools: {}, message: {} }
        : { message: {} };

      postRPCResult(frame, id, {
        protocolVersion: '2026-01-26',
        hostInfo: { name: 'fleet', version: '1' },
        hostCapabilities,
        hostContext: { theme: getTheme() },
      });

      return true;
    }

    case 'ui/message':
      await handleUIMessageRPC(frame, id, params, deps);

      return true;

    case 'ui/update-model-context':
      frame._fleetModelContext = params;
      postRPCResult(frame, id, { ok: true });

      return true;

    case 'ui/notifications/size-changed': {
      const h = clampWidgetHeight(params.height);

      if (h !== null) {
        frame.style.height = `${h}px`;
        deps.onResize?.(h);
      }

      return true;
    }

    case 'tools/call':
      await handleToolsCallRPC(frame, id, params, deps);

      return true;

    default:
      if (id !== undefined && id !== null) {
        postRPCError(frame, id, -32_601, `unsupported MCP App method ${data.method}`);
      }

      return true;
  }
}

export async function handleWidgetBridgeMessage(
  ev: WidgetBridgeMessageEvent | null | undefined,
  frame: WidgetFrameLike | null | undefined,
  deps: WidgetBridgeDeps = {}
) {
  if (!(ev && frame && shouldHandleWidgetBridgeMessage(ev))) {
    return false;
  }

  const data = isJsonObject(ev.data) ? ev.data : null;

  if (!data) {
    return false;
  }

  if (data.type === 'fleet-widget-action') {
    if (!shouldHandleWidgetActionMessage(ev)) {
      return false;
    }

    await gateAndDispatchWidgetPrompt(frame, data.action, 'action', deps);

    return true;
  }

  if (data.type === 'fleet-widget-submit') {
    const text = formatStructuredWidgetSubmission(
      data.action,
      data.payload,
      data.label,
      frame._fleetModelContext || null
    );

    await gateAndDispatchWidgetPrompt(frame, text, 'submit', deps);

    return true;
  }

  return dispatchWidgetRPC(data, frame, deps);
}
