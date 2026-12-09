<script lang="ts">
  import { api } from "../../lib/api";
  import {
    buildMCPOAuthRedirectURI,
    completeMCPOAuthExchange,
    createInitialMCPOAuthState,
    disconnectMCPOAuth,
    fetchMCPOAuthLiveStatus,
    type MCPOAuthApiFn,
    type MCPOAuthCardData,
    type MCPOAuthCardState,
    type MCPOAuthRedirectMode,
    type MCPOAuthServerSummary,
    type MCPOAuthStatusSummary,
    type MCPOAuthToastKind,
    parseMCPOAuthPaste,
    startMCPOAuth,
    subscribeMCPOAuthDone,
  } from '../../lib/chat/oauth';
  import { readErrorMessage, toJsonValue } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import Badge from '../Badge.svelte';

  interface LiveOAuthStatus {
    server?: MCPOAuthServerSummary;
    status?: MCPOAuthStatusSummary;
  }

  interface Props {
    data: MCPOAuthCardData;
    onSendPrompt?: (prompt: string) => void;
  }

  let { data, onSendPrompt = undefined }: Props = $props();

  let override = $state<Partial<MCPOAuthCardState>>({});
  let pasteInput = $state("");
  let connecting = $state(false);
  let completing = $state(false);
  let disconnecting = $state(false);

  const baseState = $derived(createInitialMCPOAuthState(data));
  const view = $derived<MCPOAuthCardState>({ ...baseState, ...override });

  const oauthApi: MCPOAuthApiFn = (method, path, body) =>
    api(method, path, body === undefined ? undefined : toJsonValue(body));

  const isWebOrigin = $derived.by(() => {
    if (globalThis.window === undefined || !globalThis.window.location) {
      return false;
    }

    const loc = globalThis.window.location;

    return loc.protocol === 'https:' || loc.hostname === 'localhost' || loc.hostname === '127.0.0.1';
  });

  const redirectURI = $derived(
    buildMCPOAuthRedirectURI({
      explicitRedirectURI: view.explicitRedirectURI,
      mode: view.redirectMode,
    })
  );

  function notify(msg: string, kind: MCPOAuthToastKind) {
    appStore.toast(msg, kind);
  }

  function formatAuthorizedDetail(
    st: MCPOAuthStatusSummary
  ) {
    if (st.error) {
      return `Authorized, but handshake check failed: ${st.error}`;
    }

    if (st.tool_count && st.tool_count > 0) {
      const expSuffix = st.oauth_expires_at ? ` · expires ${st.oauth_expires_at}` : '';

      return `Authorized · ${st.tool_count} tool(s) ready${expSuffix}`;
    }

    if (st.oauth_expires_at) {
      return `Authorized · expires ${st.oauth_expires_at}`;
    }

    return '';
  }

  function applyLiveStatus(serverName: string, live: LiveOAuthStatus) {
    const srv = live.server;

    if (!srv) {
      return;
    }

    const next: Partial<MCPOAuthCardState> = {};

    if (srv.url) {
      next.url = srv.url;
    }

    if (!srv.oauth?.enabled) {
      const reason = `${serverName} is configured as ${srv.transport || 'stdio'} without Fleet HTTP OAuth.`;
      next.oauthDisabledReason = reason;
      next.detailText = reason;
      override = { ...override, ...next };

      return;
    }

    next.oauthDisabledReason = '';
    next.provider = String(srv.oauth.provider || baseState.provider).toLowerCase();

    if (Array.isArray(srv.oauth.scopes)) {
      next.scopes = srv.oauth.scopes;
    }

    if (srv.oauth.redirect_uri) {
      next.explicitRedirectURI = String(srv.oauth.redirect_uri).trim();
    }

    const st = live.status;

    if (st) {
      next.authorized = Boolean(st.oauth_authorized);

      if (st.oauth_authorized) {
        const detail = formatAuthorizedDetail(st);

        if (detail) {
          next.detailText = detail;
        }
      } else if (st.error) {
        next.detailText = st.error;
      }
    }

    override = { ...override, ...next };
  }

  async function refreshLiveStatus(serverName: string, isCancelled: () => boolean) {
    try {
      const live = await fetchMCPOAuthLiveStatus(serverName, oauthApi);

      if (isCancelled() || !live?.server) {
        return;
      }

      applyLiveStatus(serverName, live);
    } catch {
      return;
    }
  }

  $effect(() => {
    const serverName = baseState.server;
    override = {};
    pasteInput = '';

    const unsub = subscribeMCPOAuthDone(
      (payload) => {
        if (payload.server && serverName && payload.server !== serverName) {
          return;
        }

        if (payload.ok) {
          override = {
            ...override,
            authorized: true,
            manualBoxOpen: false,
            linkRowVisible: false,
            detailText: payload.test_error
              ? `Authorized, but handshake test failed: ${payload.test_error}`
              : `Authorized · ${payload.tool_count || 0} tool(s) ready`,
          };
        } else if (payload.error) {
          override = {
            ...override,
            detailText: `Authorization failed: ${payload.error}`,
          };
        }
      },
      { toastFn: notify }
    );

    let cancelled = false;

    if (serverName && 'fetch' in globalThis) {
      void refreshLiveStatus(serverName, () => cancelled);
    }

    return () => {
      cancelled = true;
      unsub();
    };
  });

  async function handleConnect() {
    if (!view.server) {
      notify('MCP server name is missing', 'error');

      return;
    }

    connecting = true;

    try {
      const { startRes, redirectURI: resolvedURI, popupBlocked } = await startMCPOAuth(
        view.server,
        {
          explicitRedirectURI: view.explicitRedirectURI,
          mode: view.redirectMode,
          apiFn: oauthApi,
          toastFn: notify,
        }
      );

      const isLoopback = resolvedURI.startsWith('http://127.0.0.1');
      let detailText = view.detailText;

      if (isLoopback) {
        detailText = popupBlocked
          ? `Browser blocked the popup. Tap "Open Sign-In Tab ↗" below, complete sign-in, then paste the redirected URL (or code) — or run: ${view.cliCommand}`
          : `Opened sign-in with Desktop loopback redirect. After signing in, paste the redirected URL (or code) below — or run: ${view.cliCommand}`;
      } else if (popupBlocked) {
        detailText = 'Browser blocked the popup. Tap "Open Sign-In Tab ↗" below to authorize.';
      } else {
        detailText = 'Complete sign-in in the opened browser tab; status will update automatically.';
      }

      override = {
        ...override,
        activeState: startRes.state || '',
        authorizeURL: startRes.authorize_url || '#',
        popupBlocked,
        linkRowVisible: true,
        manualBoxOpen: isLoopback ? true : view.manualBoxOpen,
        detailText,
      };
    } catch (err) {
      notify(readErrorMessage(err, 'Failed to start OAuth'), 'error');
    } finally {
      connecting = false;
    }
  }

  async function handleComplete() {
    const parsed = parseMCPOAuthPaste(pasteInput);

    if (parsed.error) {
      notify(parsed.error, 'error');

      return;
    }

    if (!parsed.code) {
      notify('Paste the redirected URL or authorization code', 'error');

      return;
    }

    const stateToUse = parsed.state || view.activeState;

    if (!stateToUse) {
      notify('Click Connect first to initialize an OAuth state', 'error');

      return;
    }

    completing = true;

    try {
      const res = await completeMCPOAuthExchange(
        view.server,
        stateToUse,
        parsed.code,
        oauthApi
      );

      override = {
        ...override,
        authorized: Boolean(res.authorized),
        manualBoxOpen: false,
        linkRowVisible: false,
        detailText: res.test_error
          ? `Authorized, but handshake test failed: ${res.test_error}`
          : `Authorized · ${res.tool_count || 0} tool(s) ready`,
      };
      notify(`Connected OAuth for ${view.server} (${res.tool_count || 0} tools)`, 'ok');
    } catch (err) {
      notify(readErrorMessage(err, 'Failed to complete OAuth'), 'error');
    } finally {
      completing = false;
    }
  }

  async function handleDisconnect() {
    disconnecting = true;

    try {
      await disconnectMCPOAuth(view.server, oauthApi);
      override = {
        ...override,
        authorized: false,
        detailText: 'Disconnected.',
      };
      notify(`Disconnected OAuth for ${view.server}`, 'ok');
    } catch (err) {
      notify(readErrorMessage(err, 'Failed to disconnect OAuth'), 'error');
    } finally {
      disconnecting = false;
    }
  }

  function handleModeChange(ev: Event) {
    if (!(ev.currentTarget instanceof HTMLSelectElement)) {
      return;
    }

    const raw = ev.currentTarget.value || 'auto';

    const val: MCPOAuthRedirectMode =
      raw === 'loopback' ? 'loopback' : raw === 'web' ? 'web' : 'auto';

    override = {
      ...override,
      redirectMode: val,
      manualBoxOpen: val === 'loopback' ? true : view.manualBoxOpen,
    };
  }
</script>

<div
  class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
  data-mcp-oauth-server={view.server}
>
  <div
    class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
  >
    <span class="font-mono text-xs">{view.server || "mcp"}</span>
    <Badge text={view.provider === "google" ? "Google OAuth" : "OAuth 2.0"} variant="info" />
    <Badge
      text={view.oauthDisabledReason ? "HTTP OAuth off" : view.authorized ? "Authorized" : "Not connected"}
      variant={view.oauthDisabledReason ? "neutral" : view.authorized ? "ok" : "warn"}
    />
  </div>

  {#if view.url}
    <div class="text-xs text-text-soft font-mono">{view.url}</div>
  {/if}
  {#if view.scopes.length > 0}
    <div class="text-xs text-text-soft">Scopes: {view.scopes.join(", ")}</div>
  {/if}

  <div
    class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
  >
    <div class="text-xs text-text-soft font-mono">Redirect URI: {redirectURI}</div>
    {#if isWebOrigin && !view.explicitRedirectURI}
      <select
        aria-label="OAuth redirect mode"
        value={view.redirectMode}
        onchange={handleModeChange}
      >
        <option value="auto">Web callback (auto)</option>
        <option value="loopback">Desktop loopback (paste URL)</option>
      </select>
    {/if}
  </div>

  <div class="text-xs text-text-soft">{view.detailText}</div>

  <div
    class="flex flex-wrap items-center gap-1.5 mt-1 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere max-[480px]:[&>.btn]:flex-auto"
  >
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={connecting || Boolean(view.oauthDisabledReason)}
      onclick={() => void handleConnect()}
    >
      {view.authorized
        ? "Reconnect"
        : view.provider === "google"
          ? "Connect with Google"
          : "Connect OAuth"}
    </button>
    <button
      type="button"
      class="btn btn-sm"
      disabled={Boolean(view.oauthDisabledReason)}
      onclick={() => {
        override = { ...override, manualBoxOpen: !view.manualBoxOpen };
      }}
    >
      Paste callback / code
    </button>
    {#if view.authorized && !view.oauthDisabledReason}
      <button
        type="button"
        class="btn btn-sm btn-primary"
        onclick={() => {
          if (onSendPrompt && view.server) {
            onSendPrompt(
              `I've completed OAuth sign-in for MCP server ${view.server}. Please verify with mcp_test and continue.`,
            );
          }
        }}
      >
        Verify &amp; Continue
      </button>
      <button
        type="button"
        class="btn btn-sm"
        disabled={disconnecting}
        onclick={() => void handleDisconnect()}
      >
        Disconnect
      </button>
    {/if}
  </div>

  {#if view.linkRowVisible}
    <div
      class="flex flex-wrap items-center gap-1.5 mt-1 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere max-[480px]:[&>.btn]:flex-auto"
    >
      <a
        class={view.popupBlocked ? "btn btn-sm btn-primary" : "btn btn-sm"}
        href={view.authorizeURL || "#"}
        target="_blank"
        rel="noopener noreferrer"
      >
        Open Sign-In Tab ↗
      </a>
    </div>
  {/if}

  {#if view.manualBoxOpen}
    <div class="flex flex-col gap-1.5 min-w-0 mt-1">
      <input
        type="text"
        bind:value={pasteInput}
        placeholder="Paste redirected URL (http://127.0.0.1:.../oauth2callback?code=...) or code"
      />
      <div
        class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere max-[480px]:[&>.btn]:flex-auto"
      >
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={completing}
          onclick={() => void handleComplete()}
        >
          Complete Sign-In
        </button>
      </div>
    </div>
  {/if}

  {#if view.cliCommand}
    <div class="text-xs text-text-soft font-mono mt-1">CLI alternative: {view.cliCommand}</div>
  {/if}
</div>
