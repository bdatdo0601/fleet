<script lang="ts">
  import { api } from '../../lib/api';
  import {
    resolveEffectiveWidgetActionState,
    type WidgetActionState,
  } from '../../lib/chat/widgetActionState';
  import {
    handleWidgetBridgeMessage,
    requestWidgetPromptConfirmation,
    type WidgetBridgeDeps,
    type WidgetConfirmRequest,
    type WidgetFrameLike,
    type WidgetFrameMeta,
  } from '../../lib/chat/widgetBridge';
  import {
    getBooleanProp,
    getStringProp,
    isNumber,
    type JsonObject,
    type JsonValue,
    readJsonObject,
    toJsonValue,
  } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import Badge from '../Badge.svelte';

  interface Props {
    html?: string;
    title?: string;
    data?: JsonValue | null;
    channelID?: string;
    msgID?: number;
    widgetIndex?: number;
    actionState?: WidgetActionState;
    nowMs?: number;
    onAction?: WidgetBridgeDeps['handleWidgetAction'];
    onResize?: (height: number) => void;
    onCallMCPTool?: WidgetBridgeDeps['callWidgetMCPTool'];
  }

  interface RenderMessagePayload {
    type: 'render';
    html: string;
    theme: string;
    toolInput?: JsonValue;
    toolResult?: JsonValue;
  }

  let {
    html = "",
    title = "",
    data = null,
    channelID = "",
    msgID = 0,
    widgetIndex = 0,
    actionState = undefined,
    nowMs = Date.now(),
    onAction = undefined,
    onResize = undefined,
    onCallMCPTool = undefined,
  }: Props = $props();

  const actionView = $derived(resolveEffectiveWidgetActionState(actionState, nowMs));

  let frameEl = $state<HTMLIFrameElement | null>(null);
  let loading = $state(true);
  let acked = false;
  let loadedFrameEl: HTMLIFrameElement | null = null;
  let retryTimer: ReturnType<typeof setTimeout> | null = null;
  let frameHeight = $state<number | null>(null);

  let pendingConfirm = $state<{
    req: WidgetConfirmRequest;
    resolve: (accepted: boolean) => void;
  } | null>(null);

  let modelContext: JsonObject | null = null;
  let cancelPendingConfirm: (() => void) | null = null;

  const hasContent = $derived(Boolean(String(html || '').trim()));
  const widgetData = $derived(readJsonObject(data) ?? {});

  function resolveTheme() {
    if (globalThis.document !== undefined) {
      const explicit = globalThis.document.documentElement.getAttribute('data-theme');

      if (explicit === 'dark' || explicit === 'light') {
        return explicit;
      }
    }

    return appStore.resolvedTheme || 'light';
  }

  function postRender() {
    if (acked || !frameEl?.contentWindow) {
      return;
    }

    try {
      const msg: RenderMessagePayload = {
        type: 'render',
        html: String(html || ''),
        theme: resolveTheme(),
      };

      if (widgetData.tool_input !== undefined) {
        msg.toolInput = widgetData.tool_input;
      }

      if (widgetData.tool_result !== undefined) {
        msg.toolResult = widgetData.tool_result;
      }

      frameEl.contentWindow.postMessage(msg, '*');
    } catch {
      return;
    }
  }

  function handleFrameLoad() {
    loadedFrameEl = frameEl;
    postRender();

    if (!(acked || retryTimer)) {
      retryTimer = setTimeout(() => {
        retryTimer = null;

        if (!acked && frameEl?.isConnected) {
          postRender();
        }
      }, 150);
    }
  }

  function buildFrameHandle() {
    if (!frameEl) {
      return null;
    }

    const el = frameEl;

    const handle: WidgetFrameLike = {
      style: el.style,
      get contentWindow() {
        return el.contentWindow;
      },
      _fleetMeta: {
        channelID,
        msgID,
        widgetIndex,
        mcpApp: getBooleanProp(widgetData, 'mcp_app'),
        server: getStringProp(widgetData, 'server'),
      },
      get _fleetModelContext() {
        return modelContext;
      },
      set _fleetModelContext(val: WidgetFrameLike['_fleetModelContext']) {
        modelContext = readJsonObject(val);
      },
      get _fleetCancelPendingConfirm() {
        return cancelPendingConfirm;
      },
      set _fleetCancelPendingConfirm(fn: (() => void) | null) {
        cancelPendingConfirm = fn;
      },
    };

    return handle;
  }

  const defaultCallMCPTool: NonNullable<WidgetBridgeDeps['callWidgetMCPTool']> = async (
    meta: WidgetFrameMeta,
    toolName: string,
    toolArgs
  ) => {
    const resp = await api<{ result?: JsonValue }>('POST', '/v1/assistant/widget/mcp-call', {
      channel_id: meta.channelID || channelID,
      message_id: meta.msgID || msgID || 0,
      widget_index: meta.widgetIndex ?? widgetIndex ?? 0,
      tool_name: toolName,
      arguments: toJsonValue(toolArgs) ?? {},
    });

    return resp?.result;
  };

  function resolveConfirm(accepted: boolean) {
    const current = pendingConfirm;
    pendingConfirm = null;
    current?.resolve(accepted);
  }

  function truncateConfirmText(str: string) {
    if (str.length <= 180) {
      return str;
    }

    return `${str.slice(0, 179)}…`;
  }

  function dispatchBridgeMessage(ev: MessageEvent, frameHandle: WidgetFrameLike) {
    void handleWidgetBridgeMessage(ev, frameHandle, {
      confirmPrompt: (text, info) =>
        requestWidgetPromptConfirmation(frameHandle, text, {
          source: info.source,
          confirmDialog: (dlgTitle, dlgMsg, dlgLabel, danger) =>
            appStore.confirmDialog(dlgTitle, dlgMsg, dlgLabel, danger),
          onRequestConfirm: (req, resolve) => {
            pendingConfirm = { req, resolve };

            return () => {
              pendingConfirm = null;
            };
          },
        }),
      onBlocked: (directive) => {
        appStore.toast(`Blocked privileged widget directive (${directive})`, 'warn');
      },
      handleWidgetAction: (prompt, meta) => {
        if (!actionView.interactive) {
          appStore.toast(actionView.detailText || 'This action is no longer active.', 'warn');

          return;
        }

        if (msgID > 0) {
          void onAction?.(prompt, {
            message_id: meta?.message_id ?? msgID,
            widget_index: meta?.widget_index ?? widgetIndex,
            label: meta?.label,
            button_id: meta?.button_id,
            choice_index: meta?.choice_index,
          });

          return;
        }

        void onAction?.(prompt, meta);
      },
      getTheme: resolveTheme,
      onResize: (height) => {
        frameHeight = height;
        onResize?.(height);
      },
      callWidgetMCPTool: onCallMCPTool || defaultCallMCPTool,
    });
  }

  function rejectInactiveWidgetMessage(msgType: string) {
    if (
      !actionView.interactive &&
      (msgType === 'fleet-widget-action' || msgType === 'fleet-widget-submit')
    ) {
      appStore.toast(actionView.detailText || 'This action is no longer active.', 'warn');

      return true;
    }

    return false;
  }

  function handleWindowMessage(ev: MessageEvent, frameHandle: WidgetFrameLike) {
    if (!frameEl || ev.source !== frameEl.contentWindow) {
      return;
    }

    const msgData = readJsonObject(ev.data);

    if (!msgData) {
      return;
    }

    const msgType = getStringProp(msgData, 'type');

    if (msgType === 'fleet-widget-ready') {
      loadedFrameEl = frameEl;
      postRender();

      return;
    }

    if (msgType === 'fleet-widget-rendered') {
      loadedFrameEl = frameEl;
      acked = true;
      loading = false;

      if (retryTimer) {
        clearTimeout(retryTimer);
        retryTimer = null;
      }

      return;
    }

    if (msgType === 'fleet-widget-resize' && isNumber(msgData.height)) {
      const clamped = Math.min(Math.max(msgData.height, 48), 640);
      frameHeight = clamped;
      onResize?.(clamped);

      return;
    }

    if (
      msgType === 'fleet-widget-action' ||
      msgType === 'fleet-widget-submit' ||
      getStringProp(msgData, 'jsonrpc') === '2.0'
    ) {
      if (rejectInactiveWidgetMessage(msgType)) {
        return;
      }

      dispatchBridgeMessage(ev, frameHandle);
    }
  }

  $effect(() => {
    if (!hasContent) {
      loadedFrameEl = null;

      return;
    }

    void html;
    void widgetData;
    void msgID;
    void channelID;
    void widgetIndex;

    acked = false;
    loading = true;
    const frameHandle = buildFrameHandle();

    if (!frameHandle) {
      return;
    }

    const onWindowMessage = (ev: MessageEvent) => {
      handleWindowMessage(ev, frameHandle);
    };

    const onThemeChange = () => {
      try {
        frameEl?.contentWindow?.postMessage({ type: 'theme', theme: resolveTheme() }, '*');
      } catch {
        return;
      }
    };

    window.addEventListener("message", onWindowMessage);
    window.addEventListener("fleet-theme-change", onThemeChange);

    if (loadedFrameEl && loadedFrameEl === frameEl) {
      handleFrameLoad();
    }

    return () => {
      window.removeEventListener("message", onWindowMessage);
      window.removeEventListener("fleet-theme-change", onThemeChange);

      if (retryTimer) {
        clearTimeout(retryTimer);
        retryTimer = null;
      }

      cancelPendingConfirm?.();
      cancelPendingConfirm = null;
      pendingConfirm = null;
    };
  });
</script>

{#if !hasContent}
  <div
    class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words overflow-hidden"
  >
    {#if title}
      <div
        class="font-semibold text-[13.5px] leading-[1.35] tracking-[-0.01em] mb-2.5 pb-2 border-b border-border-subtle text-text wrap-anywhere break-words"
      >
        {title}
      </div>
    {/if}
    <div
      class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
    >
      Empty widget
    </div>
  </div>
{:else}
  <div
    class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words overflow-hidden"
  >
    {#if title}
      <div
        class="font-semibold text-[13.5px] leading-[1.35] tracking-[-0.01em] mb-2.5 pb-2 border-b border-border-subtle text-text wrap-anywhere break-words"
      >
        {title}
      </div>
    {/if}
    {#if loading}
      <div
        class="flex items-center gap-2 px-3 py-2.5 mb-1 rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[12.5px]"
        role="status"
      >
        <span
          class="w-2 h-2 rounded-full bg-accent flex-none animate-activity-pulse motion-reduce:animate-none"
          aria-hidden="true"
        ></span>
        <span>Loading widget…</span>
      </div>
    {/if}
    <iframe
      bind:this={frameEl}
      class="block w-full min-h-[72px] border-0 rounded-[8px] bg-transparent"
      sandbox="allow-scripts"
      src="/assistant-widget"
      title={title || "Interactive widget"}
      style={frameHeight ? `height: ${frameHeight}px` : undefined}
      onload={handleFrameLoad}
    ></iframe>
    {#if pendingConfirm}
      <div class="mt-2.5 px-3 py-2 rounded-[10px] border border-border-subtle bg-surface-alt">
        <section
          class="flex flex-wrap items-center justify-between gap-2"
          aria-label="Confirm widget prompt"
        >
          <div class="flex flex-col gap-0.5 min-w-0 flex-[1_1_200px]">
            <span class="text-xs text-text-soft">{pendingConfirm.req.label}</span>
            <span
              class="truncate text-text font-mono text-xs"
              title={pendingConfirm.req.text}
            >
              {truncateConfirmText(pendingConfirm.req.text)}
            </span>
          </div>
          <div class="flex flex-wrap items-center gap-1.5">
            <button
              type="button"
              class="btn btn-sm btn-primary"
              onclick={() => resolveConfirm(true)}
            >
              Send
            </button>
            <button
              type="button"
              class="btn btn-sm btn-ghost"
              onclick={() => resolveConfirm(false)}
            >
              Dismiss
            </button>
          </div>
        </section>
      </div>
    {/if}
    {#if !actionView.interactive && actionView.badgeText}
      <div class="flex items-center gap-1.5 mt-2 pt-2 border-t border-border-subtle text-[11px] text-text-muted">
        <Badge text={actionView.badgeText} variant={actionView.badgeVariant} />
        {#if actionView.detailText}
          <span>{actionView.detailText}</span>
        {/if}
      </div>
    {/if}
  </div>
{/if}
