<script lang="ts">
  import type { MobileApprovalResponse } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import Badge from "../Badge.svelte";
  import DeviceApprovalFields from "./DeviceApprovalFields.svelte";
  import MobileResultPanel from "./MobileResultPanel.svelte";

  interface Props {
    onDone?: () => void;
  }

  let { onDone }: Props = $props();

  let name = $state("");
  let group = $state('mobile-admin');
  let pubkey = $state("");
  let replace = $state(false);
  let passphrase = $state("");
  let keyId = $state("");
  let keyError = $state("");
  let submitting = $state(false);
  let result = $state<MobileApprovalResponse | null>(null);

  async function verifyKey() {
    const raw = pubkey.trim();

    if (!raw) {
      appStore.toast("Paste a Nebula public key first", "warn");

      return;
    }

    try {
      const res = await api<{ request_id?: string }>("POST", "/v1/join/decode", { block: raw });
      keyId = res.request_id || "";
      keyError = "";
    } catch (err) {
      keyId = "";
      const msg = err instanceof Error ? err.message : String(err);
      keyError = msg;
      appStore.toast(msg, "error");
    }
  }

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (submitting) {
      return;
    }

    const pass = passphrase;
    passphrase = "";

    if (!((name.trim() && pubkey.trim() ) && pass)) {
      appStore.toast("Name, public key, and CA passphrase are required", "warn");

      return;
    }

    submitting = true;

    try {
      result = await api<MobileApprovalResponse>("POST", "/v1/approve", {
        name: name.trim(),
        pubkey,
        kind: "mobile",
        group,
        replace,
        passphrase: pass,
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      submitting = false;
    }
  }
</script>

<div class="grid gap-3 min-w-0">
  {#if result}
    <MobileResultPanel resp={result} {onDone} />
  {:else}
    <DeviceApprovalFields
      bind:name
      bind:group
      bind:replace
      bind:passphrase
      namePlaceholder="e.g. phone"
      groupOptions={['mobile-admin', 'mobile-watch', 'admin', 'managed']}
      submitLabel="Approve Mobile"
      {submitting}
      onsubmit={handleSubmit}
    >
      {#snippet afterIdentity()}
        <div class="flex flex-col gap-[5px] min-w-0">
          <div class="flex flex-wrap items-center justify-between gap-1.5">
            <label for="approve-mobile-pub" class="text-[12px] font-semibold text-text-muted">Nebula X25519 Public Key</label>
            <button type="button" class="btn btn-sm" onclick={() => void verifyKey()}>Verify Key ID</button>
          </div>
          <textarea
            id="approve-mobile-pub"
            rows={4}
            placeholder={"-----BEGIN NEBULA X25519 PUBLIC KEY-----\n...\n-----END NEBULA X25519 PUBLIC KEY-----"}
            bind:value={pubkey}
            onkeydown={handleFormTextareaKeydown}
          ></textarea>
          <div class="text-[12px] text-text-soft break-words">
            {#if keyId}
              <Badge text={`key id: ${keyId}`} variant="info" />
            {:else if keyError}
              {keyError}
            {:else}
              Paste the public key from the Mobile Nebula app.
            {/if}
          </div>
        </div>
      {/snippet}
    </DeviceApprovalFields>
  {/if}
</div>
