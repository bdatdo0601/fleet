<script lang="ts">
  import { openAssistantPermissionsModal } from "../../../lib/chat/modals";
  import { SETTINGS_GRID_CLS, type SettingsDraft } from "../../../lib/chat/settings";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import Field from "../../Field.svelte";
  import SettingsToggleCard from "./SettingsToggleCard.svelte";
  import { resetSandboxAction } from "./settingsActions";

  interface Props {
    active: boolean;
    draft: SettingsDraft;
    onSaved?: () => Promise<void> | void;
    onSubmit?: () => void;
  }

  let { active, draft = $bindable(), onSaved, onSubmit }: Props = $props();
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <SettingsToggleCard
    title="OS User Space & Native Seatbelt Code Mode"
    description="Runs inside isolated fleet-assistant OS user space; trusted turns run online, untrusted events use offline ephemeral dirs by default."
    bind:checked={draft.sandbox.enabled}
  >
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Tool Calling Mode">
        {#snippet children(id)}
          <select {id} bind:value={draft.sandbox.code_mode}>
            <option value="code_only">Code Only (Default)</option>
            <option value="hybrid">Hybrid (Direct + Code)</option>
            <option value="off">Off (Direct Tools Only)</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Live Approval Wait Timeout (s, 15-600)">
        {#snippet children(id)}<input {id} type="number" min="15" max="600" bind:value={draft.sandbox.code_approval_timeout_sec} />{/snippet}
      </Field>
      <Field label="Workspace Auto-Cleanup (days, 0 = off)">
        {#snippet children(id)}<input {id} type="number" min="0" max="365" bind:value={draft.sandbox.retention_days} />{/snippet}
      </Field>
      <Field label="Max File Size (MB)">
        {#snippet children(id)}<input {id} type="number" min="1" max="100" bind:value={draft.sandbox.max_file_mb} />{/snippet}
      </Field>
    </div>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.sandbox.untrusted_allow_network} />
      <span>Allow outbound network during untrusted event runs (default off)</span>
    </label>
    <div class="flex flex-wrap items-center gap-1.5">
      <button
        type="button"
        class="btn btn-sm btn-primary"
        onclick={() => openAssistantPermissionsModal(() => void onSaved?.())}
      >
        Open Permissions &amp; Trust
      </button>
      <button type="button" class="btn btn-sm" onclick={() => void resetSandboxAction()}>
        Reset Sandbox
      </button>
    </div>
  </SettingsToggleCard>

  <SettingsToggleCard
    title="Owner Host Access & POSIX ACLs"
    description="Rare owner-side host_exec over fleet-rpc.sock (requires Web/CLI once-only approval) and agent-proposed macOS POSIX ACL directory grants. Secret stores are kernel-denied."
    bind:checked={draft.host_access.enabled}
  >
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.host_access.allow_exec} />
      <span>Enable Seatbelt-sandboxed host_exec (direct chat only)</span>
    </label>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.host_access.auto_allow_read_exec} />
      <span>Auto-allow safe read-only argv commands in host_exec (ls, rg, git status/diff/log, brew list, launchctl list)</span>
    </label>
    <Field label="host_exec Timeout (seconds, 1-120)">
      {#snippet children(id)}<input {id} type="number" min="1" max="120" bind:value={draft.host_access.exec_timeout_sec} />{/snippet}
    </Field>
    <Field label="Allowed Host Paths (JSON array)">
      {#snippet children(id)}
        <textarea
          {id}
          data-json-field="haPathsJson"
          rows="4"
          class="font-mono text-xs"
          placeholder={`[{"name":"dotfiles","path":"~/.config","mode":"read_write"},{"name":"logs","path":"~/.fleet","mode":"read_only","include":["*.log"]}]`}
          bind:value={draft.haPathsJson}
          onkeydown={(ev) => onSubmit && handleTextareaSubmitKeydown(ev, onSubmit)}
        ></textarea>
      {/snippet}
    </Field>
  </SettingsToggleCard>
</div>
