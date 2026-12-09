<script lang="ts">
  import type {
    DomainGrantRecord,
    PathACLStatus,
    PermissionsTabId,
  } from "../../../lib/chat/permissions";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";

  interface Props {
    activeTab: PermissionsTabId;
    assistantUser: string;
    untrustedAllow: boolean;
    pathStatuses: PathACLStatus[];
    activeGrants: DomainGrantRecord[];
    onGrantPathACL: (path: string, mode: string, reason: string) => Promise<boolean>;
    onRevokePathACL: (path: string) => void;
    onToggleUntrustedNetwork: (allow: boolean) => void;
    onRevokeGrant: (grant: DomainGrantRecord) => void;
  }

  let {
    activeTab,
    assistantUser,
    untrustedAllow,
    pathStatuses,
    activeGrants,
    onGrantPathACL,
    onRevokePathACL,
    onToggleUntrustedNetwork,
    onRevokeGrant,
  }: Props = $props();

  let aclPath = $state("");
  let aclMode = $state("read_only");
  let aclReason = $state("");

  async function submitGrantPathACL() {
    const cleared = await onGrantPathACL(aclPath.trim(), aclMode, aclReason.trim());

    if (cleared) {
      aclPath = "";
      aclReason = "";
    }
  }
</script>

<!-- Tab 2: Host ACLs -->
<div class={`flex flex-col gap-3 min-w-0${activeTab === "acls" ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
  >
    <div class="flex items-center justify-between gap-2.5">
      <h4 class="m-0 text-[14px] font-semibold text-text">Granted Host Directories</h4>
      <Badge text={String(pathStatuses.length)} variant="neutral" />
    </div>
    <div class="text-xs text-text-soft">
      Only explicit paths below (excluding secrets such as ~/.ssh, ~/.fleet, Keychains) are readable by {assistantUser}.
    </div>
    <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
      {#if pathStatuses.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          No host directory POSIX ACLs granted to assistant user.
        </div>
      {:else}
        {#each pathStatuses as p}
          {@const sub = [
            p.reason || "",
            Array.isArray(p.entries) ? `${p.entries.length} ACE(s)` : "",
            p.error || "",
          ]
            .filter(Boolean)
            .join(" · ")}
          <div
            class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
          >
            <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
              <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words font-mono text-xs">
                {p.path}
              </div>
              {#if sub}
                <div class="leading-[1.4] break-words text-xs text-text-soft">{sub}</div>
              {/if}
            </div>
            <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
              <Badge
                text={p.mode || "read_only"}
                variant={p.mode === "read_write" ? "warn" : "ok"}
              />
              <button
                type="button"
                class="btn btn-sm btn-danger"
                onclick={() => onRevokePathACL(p.path)}
              >
                Revoke ACL
              </button>
            </div>
          </div>
        {/each}
      {/if}
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Grant Path ACL</h4>
    <div
      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
    >
      <Field label="Host Directory Path">
        {#snippet children(id)}
          <input
            {id}
            type="text"
            placeholder="~/Documents/PersonalNotes or /path/to/dir"
            bind:value={aclPath}
          />
        {/snippet}
      </Field>
      <Field label="Access Mode">
        {#snippet children(id)}
          <select {id} bind:value={aclMode}>
            <option value="read_only">read_only</option>
            <option value="read_write">read_write</option>
          </select>
        {/snippet}
      </Field>
    </div>
    <Field label="Reason">
      {#snippet children(id)}
        <input {id} type="text" placeholder="reason (e.g. Obsidian vault)" bind:value={aclReason} />
      {/snippet}
    </Field>
    <div class="flex flex-wrap items-center gap-1.5">
      <button
        type="button"
        class="btn btn-sm btn-primary"
        onclick={() => void submitGrantPathACL()}
      >
        Grant Path ACL
      </button>
    </div>
  </section>
</div>

<!-- Tab 3: Boundary & Grants -->
<div class={`flex flex-col gap-3 min-w-0${activeTab === "boundary" ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input
          type="checkbox"
          checked={untrustedAllow}
          onchange={(ev) => onToggleUntrustedNetwork(ev.currentTarget.checked)}
        />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Allow Untrusted Event Outbound Network</strong>
          <div class="text-xs text-text-soft">
            Controls Seatbelt outbound internet during untrusted event runs (untrusted_allow_network)
          </div>
        </div>
      </label>
      <Badge text={untrustedAllow ? "On" : "Off"} variant={untrustedAllow ? "warn" : "ok"} />
    </div>

    <div class="grid grid-cols-2 max-md:grid-cols-1 gap-2.5">
      <div
        class="px-3 py-2.5 rounded-[10px] border border-border-subtle bg-surface-alt flex flex-col gap-1"
      >
        <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
          <strong>Trusted Turns</strong>
          <Badge text="Online" variant="ok" />
        </div>
        <div class="text-xs text-text-soft">
          Chat, timers, heartbeats, and trusted events have full {assistantUser} workspace access and outbound network.
        </div>
      </div>
      <div
        class="px-3 py-2.5 rounded-[10px] border border-border-subtle bg-surface-alt flex flex-col gap-1"
      >
        <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
          <strong>Untrusted Event Turns</strong>
          <Badge text={untrustedAllow ? "Online" : "Offline"} variant={untrustedAllow ? "warn" : "neutral"} />
        </div>
        <div class="text-xs text-text-soft">
          Run inside isolated ephemeral mktemp directories and always require once-only approval for sensitive tools.
        </div>
      </div>
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
  >
    <div class="flex items-center justify-between gap-2.5">
      <h4 class="m-0 text-[14px] font-semibold text-text">Active Domain Grants</h4>
      <Badge text={String(activeGrants.length)} variant="neutral" />
    </div>
    <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
      {#if activeGrants.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          No active domain-scoped grants.
        </div>
      {:else}
        {#each activeGrants as g}
          {@const sub = [g.purpose || "", g.expires_at ? `expires: ${g.expires_at}` : ""]
            .filter(Boolean)
            .join(" · ")}
          <div
            class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
          >
            <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
              <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                <Badge text={g.domain || "vault"} variant="info" />
                <Badge text={g.mode || "session"} variant="neutral" />
                <span class="font-mono text-xs">#{g.channel_id}{g.topic_id ? ` / ${g.topic_id}` : ""}</span>
              </div>
              {#if sub}
                <div class="leading-[1.4] break-words text-xs text-text-soft">{sub}</div>
              {/if}
            </div>
            <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
              <button
                type="button"
                class="btn btn-sm btn-danger"
                onclick={() => onRevokeGrant(g)}
              >
                Revoke
              </button>
            </div>
          </div>
        {/each}
      {/if}
    </div>
  </section>
</div>
