<script lang="ts">
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Field from "../Field.svelte";

  interface Props {
    onDone?: () => void;
  }

  interface DecodeResponse {
    kind?: string;
    name?: string;
    pubkey?: string;
    request_id?: string;
    existing?: boolean;
    existing_ip?: string;
    existing_group?: string;
    existing_revoked?: boolean;
  }

  interface ApproveMacResponse {
    name: string;
    ip: string;
    ca_id?: string;
    response_block?: string;
  }

  let { onDone }: Props = $props();

  let block = $state("");
  let decoded = $state<DecodeResponse | null>(null);
  let decodeError = $state("");
  let name = $state("");
  let group = $state("managed");
  let replace = $state(false);
  let passphrase = $state("");
  let submitting = $state(false);
  let result = $state<ApproveMacResponse | null>(null);

  async function parseBlock() {
    const raw = block.trim();

    if (!raw) {
      appStore.toast("Paste a join request block first", "warn");

      return null;
    }

    try {
      const res = await api<DecodeResponse>("POST", "/v1/join/decode", { block: raw });

      if (res.kind !== "mac") {
        appStore.toast("That looks like a raw mobile public key — use Approve Mobile instead", "warn");

        return null;
      }

      decoded = res;
      decodeError = "";

      if (res.name && !name.trim()) {
        name = res.name;
      }

      return res;
    } catch (err) {
      decoded = null;
      const msg = err instanceof Error ? err.message : String(err);
      decodeError = msg;
      appStore.toast(msg, "error");

      return null;
    }
  }

  function onBlockInput() {
    if (block.includes("END FLEET JOIN REQUEST")) {
      void parseBlock();
    }
  }

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();
    let dec = decoded;

    if (!dec) {
      dec = await parseBlock();

      if (!dec) {
        return;
      }
    }

    const pass = passphrase;
    passphrase = "";

    if (!pass) {
      appStore.toast("CA passphrase is required", "warn");

      return;
    }

    submitting = true;

    try {
      result = await api<ApproveMacResponse>("POST", "/v1/approve", {
        name: name.trim(),
        pubkey: dec.pubkey,
        kind: "mac",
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

  function handleDone() {
    appStore.closeModal();
    onDone?.();
  }
</script>

<div class="form-grid">
  {#if result}
    <div class="form-grid">
      <div class="alert-banner alert-ok">
        Approved {result.name} -&gt; {result.ip} (CA id {result.ca_id})
      </div>
      <div class="field">
        <div class="actions-row flex-between">
          <span class="field-label">FLEET JOIN RESPONSE (paste into `fleet join`)</span>
          <CopyButton text={result.response_block || ""} />
        </div>
        <pre class="code-block">{result.response_block || ""}</pre>
      </div>
      <div class="actions-row flex-end">
        <button type="button" class="btn btn-primary" onclick={handleDone}>Done</button>
      </div>
    </div>
  {:else}
    <form class="form-grid" onsubmit={handleSubmit}>
      <div class="field">
        <div class="actions-row flex-between">
          <label for="approve-mac-block">Join Request Block</label>
          <button type="button" class="btn btn-sm" onclick={() => void parseBlock()}>Parse Block</button>
        </div>
        <textarea
          id="approve-mac-block"
          rows={6}
          placeholder={"-----BEGIN FLEET JOIN REQUEST-----\n...\n-----END FLEET JOIN REQUEST-----"}
          bind:value={block}
          oninput={onBlockInput}
        ></textarea>
        <div class="field-hint">
          {#if decoded}
            <div class="actions-row">
              <Badge text={`request id: ${decoded.request_id || ""}`} variant="info" />
              {#if decoded.existing}
                <Badge
                  text={`existing: ${decoded.existing_ip} (${decoded.existing_group}${decoded.existing_revoked ? ", revoked" : ""})`}
                  variant="warn"
                />
              {:else}
                <Badge text="new device" variant="ok" />
              {/if}
            </div>
          {:else if decodeError}
            {decodeError}
          {:else}
            Paste the join request from `fleet join NAME`.
          {/if}
        </div>
      </div>

      <div class="form-row-2">
        <Field label="Device Name">
          {#snippet children(id)}
            <input {id} type="text" placeholder="e.g. office" bind:value={name} />
          {/snippet}
        </Field>
        <Field label="Group">
          {#snippet children(id)}
            <select {id} bind:value={group}>
              <option value="managed">managed</option>
              <option value="admin">admin</option>
            </select>
          {/snippet}
        </Field>
      </div>

      <label class="checkbox-row">
        <input type="checkbox" bind:checked={replace} />
        Replace existing device certificate (keep IP)
      </label>

      <Field label="CA Passphrase">
        {#snippet children(id)}
          <input {id} type="password" autocomplete="off" placeholder="CA passphrase" bind:value={passphrase} />
        {/snippet}
      </Field>

      <div class="actions-row flex-end">
        <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
        <button type="submit" class="btn btn-primary" disabled={submitting}>Approve Device</button>
      </div>
    </form>
  {/if}
</div>
