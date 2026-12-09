<script lang="ts">
  import type { DeviceRecord, MobileApprovalResponse } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";
  import MobileResultPanel from "./MobileResultPanel.svelte";

  interface Props {
    dev: DeviceRecord;
    onDone?: () => void;
  }

  let { dev, onDone }: Props = $props();

  let group = $state("managed");
  let passphrase = $state("");
  let submitting = $state(false);
  let mobileResult = $state<MobileApprovalResponse | null>(null);

  $effect(() => {
    group = dev.group === "admin" ? "admin" : "managed";
  });

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();
    const pass = passphrase;
    passphrase = "";

    if (!pass) {
      appStore.toast("CA passphrase is required", "warn");

      return;
    }

    submitting = true;

    try {
      const resp = await api<MobileApprovalResponse>("POST", "/v1/set-group", {
        name: dev.name,
        group,
        passphrase: pass,
      });

      if (resp.kind === "mobile") {
        mobileResult = resp;
      } else {
        appStore.toast(`${dev.name} is now ${resp.group}; picks up cert on next sync (<= 5 min)`, "ok");
        appStore.closeModal();
        onDone?.();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      submitting = false;
    }
  }
</script>

<div class="grid gap-3 min-w-0">
  {#if mobileResult}
    <MobileResultPanel resp={mobileResult} {onDone} />
  {:else}
    <form class="grid gap-3 min-w-0" onsubmit={handleSubmit}>
      <p class="m-0 text-text-soft text-[12px]">
        Re-signs {dev.name} ({dev.ip}, {dev.kind}) and immediately blocklists its previous certificate.
      </p>

      <Field label="Target Group">
        {#snippet children(id)}
          <select {id} bind:value={group}>
            <option value="admin">admin</option>
            <option value="managed">managed</option>
          </select>
        {/snippet}
      </Field>

      <Field label="CA Passphrase">
        {#snippet children(id)}
          <input {id} type="password" autocomplete="off" placeholder="CA passphrase" bind:value={passphrase} />
        {/snippet}
      </Field>

      <div class="flex flex-wrap items-center justify-end gap-1.5">
        <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
        <button type="submit" class="btn btn-primary" disabled={submitting}>Re-sign Certificate</button>
      </div>
    </form>
  {/if}
</div>
