<script lang="ts">
  import type { SettingsFormState } from "../../../lib/chat/settings";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";
  import { openAssistantPermissionsModal } from "../ChatPermissionsModal.svelte";
  import { resetSandboxAction } from "./settingsActions";

  interface Props {
    active: boolean;
    form: SettingsFormState;
    haPathsTextareaEl: HTMLTextAreaElement | null;
    onSaved?: () => Promise<void> | void;
    onSubmit?: () => void;
  }

  let { active, form = $bindable(), haPathsTextareaEl = $bindable(), onSaved, onSubmit }: Props = $props();
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.sbEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>OS User Space &amp; Native Seatbelt Code Mode</strong>
          <div class="text-xs text-text-soft">
            Runs inside isolated fleet-assistant OS user space; trusted turns run online, untrusted events use offline ephemeral dirs by default.
          </div>
        </div>
      </label>
      <Badge text={form.sbEnabled ? "On" : "Off"} variant={form.sbEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.sbEnabled ? "" : " hidden"}`}>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Tool Calling Mode">
          {#snippet children(id)}
            <select {id} bind:value={form.sbCodeMode}>
              <option value="code_only">Code Only (Default)</option>
              <option value="hybrid">Hybrid (Direct + Code)</option>
              <option value="off">Off (Direct Tools Only)</option>
            </select>
          {/snippet}
        </Field>
        <Field label="Live Approval Wait Timeout (s, 15-600)">
          {#snippet children(id)}
            <input {id} type="number" min="15" max="600" bind:value={form.sbCodeAprTimeout} />
          {/snippet}
        </Field>
        <Field label="Workspace Auto-Cleanup (days, 0 = off)">
          {#snippet children(id)}
            <input {id} type="number" min="0" max="365" bind:value={form.sbRetentionDays} />
          {/snippet}
        </Field>
        <Field label="Max File Size (MB)">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="100" bind:value={form.sbMaxFileMb} />
          {/snippet}
        </Field>
      </div>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.sbUntrustedNet} />
        <span>Allow outbound network during untrusted event runs (default off)</span>
      </label>
      <div class="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          class="btn btn-sm btn-primary"
          onclick={() =>
            void openAssistantPermissionsModal(() => {
              void onSaved?.();
            })}
        >
          Open Permissions &amp; Trust
        </button>
        <button type="button" class="btn btn-sm" onclick={() => void resetSandboxAction()}>
          Reset Sandbox
        </button>
      </div>
    </div>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.haEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Owner Host Access &amp; POSIX ACLs</strong>
          <div class="text-xs text-text-soft">
            Rare owner-side host_exec over fleet-rpc.sock (requires Web/CLI once-only approval) and agent-proposed macOS POSIX ACL directory grants. Secret stores are kernel-denied.
          </div>
        </div>
      </label>
      <Badge text={form.haEnabled ? "On" : "Off"} variant={form.haEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.haEnabled ? "" : " hidden"}`}>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.haAllowExec} />
        <span>Enable Seatbelt-sandboxed host_exec (direct chat only)</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.haAutoReadExec} />
        <span>Auto-allow safe read-only argv commands in host_exec (ls, rg, git status/diff/log, brew list, launchctl list)</span>
      </label>
      <Field label="host_exec Timeout (seconds, 1-120)">
        {#snippet children(id)}
          <input {id} type="number" min="1" max="120" bind:value={form.haTimeoutSec} />
        {/snippet}
      </Field>
      <Field label="Allowed Host Paths (JSON array)">
        {#snippet children(id)}
          <textarea
            bind:this={haPathsTextareaEl}
            {id}
            rows="4"
            class="font-mono text-xs"
            placeholder={`[{"name":"dotfiles","path":"~/.config","mode":"read_write"},{"name":"logs","path":"~/.fleet","mode":"read_only","include":["*.log"]}]`}
            bind:value={form.haPathsJson}
            onkeydown={(ev) => {
              if (onSubmit) {
                handleTextareaSubmitKeydown(ev, onSubmit);
              }
            }}
          ></textarea>
        {/snippet}
      </Field>
    </div>
  </section>
</div>
