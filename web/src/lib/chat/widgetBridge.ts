import {
  getStringProp,
  isJsonArray,
  isJsonObject,
  isString,
  type JsonObject,
  type JsonValue,
} from '../decode';
import {
  clampWidgetHeight,
  classifyWidgetAction,
  formatStructuredWidgetSubmission,
  requestWidgetPromptConfirmation,
  shouldHandleWidgetActionMessage,
  shouldHandleWidgetBridgeMessage,
  type WidgetActionVerdict,
  type WidgetBridgeDeps,
  type WidgetBridgeMessageEvent,
  type WidgetConfirmRequest,
  type WidgetFrameLike,
  type WidgetFrameMeta,
  type WidgetPromptConfirmOptions,
} from './widgetBridgeTheme';

export {
  classifyWidgetAction,
  formatStructuredWidgetSubmission,
  requestWidgetPromptConfirmation,
  shouldHandleWidgetActionMessage,
  shouldHandleWidgetBridgeMessage,
  type WidgetActionVerdict,
  type WidgetBridgeDeps,
  type WidgetBridgeMessageEvent,
  type WidgetConfirmRequest,
  type WidgetFrameLike,
  type WidgetFrameMeta,
  type WidgetPromptConfirmOptions,
};

type PromptGateOutcome =
  | { status: 'empty' }
  | { status: 'blocked'; directive: string }
  | { status: 'unconfirmed' }
  | { status: 'dismissed' }
  | { status: 'sent'; text: string };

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
