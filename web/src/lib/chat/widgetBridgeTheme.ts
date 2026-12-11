import {
  isBoolean,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
} from '../decode';
import type { WidgetActionSelection } from './widgetActionState';

export const MAX_SUBMISSION_CHARS = 3500;

const PRIVILEGED_WIDGET_DIRECTIVES = new Set([
  'auto-approve',
  'autoapprove',
  'yolo',
  'grant',
  'revoke',
]);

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
  handleWidgetAction?: (text: string, meta?: WidgetActionSelection) => Promise<void> | void;
  getTheme?: () => string;
  onResize?: (height: number) => void;
  callWidgetMCPTool?: (
    meta: WidgetFrameMeta,
    toolName: string,
    toolArgs: JsonObject
  ) => Promise<JsonValue | undefined>;
}

export function toScalarString(val: JsonValue | undefined) {
  if (isString(val)) {
    return val;
  }

  if (isNumber(val) || isBoolean(val)) {
    return String(val);
  }

  return '';
}

export function clampWidgetHeight(raw: JsonValue | undefined) {
  const n = isNumber(raw) ? raw : isString(raw) && raw.trim() !== '' ? Number(raw) : Number.NaN;

  if (!Number.isFinite(n)) {
    return null;
  }

  return Math.min(Math.max(Math.ceil(n), 48), 640);
}

export function truncateText(str: string, maxLen: number) {
  if (str.length <= maxLen) {
    return str;
  }

  return `${str.slice(0, Math.max(0, maxLen - 1))}…`;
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
 * Privileged directives like /auto-approve, /yolo, /grant, or /revoke are blocked; other leading slash commands require confirmation.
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
      return {
        kind: 'block',
        directive: `/${key}`,
      } satisfies WidgetActionVerdict;
    }
  }

  if (trimmed.startsWith('/')) {
    return { kind: 'confirm', action: trimmed } satisfies WidgetActionVerdict;
  }

  return { kind: 'allow', action: trimmed } satisfies WidgetActionVerdict;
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
