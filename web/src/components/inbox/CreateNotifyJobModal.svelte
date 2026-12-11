<script lang="ts">
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import Field from "../Field.svelte";

  interface Props {
    onCreated?: () => void | Promise<void>;
  }

  let { onCreated }: Props = $props();

  let title = $state("");
  let channel = $state("general");
  let description = $state("");
  let mode = $state<"event" | "schedule" | "hybrid">("event");
  let routingAction = $state("notify");
  let sources = $state("");
  let topicId = $state("");
  let matchQuery = $state("");
  let evaluator = $state("");
  let intervalMinutes = $state("30");
  let alwaysNotify = $state(false);
  let debounceSeconds = $state("");
  let durationHours = $state("");
  let priority = $state("normal");
  let autoComplete = $state(false);
  let indefinite = $state(false);
  let saving = $state(false);

  type CreateNotifyJobPayload = {
    title: string;
    description: string;
    mode: "event" | "schedule" | "hybrid";
    routing_action: string;
    sources: string[];
    channel_id: string;
    priority: string;
    indefinite: boolean;
    topic_id?: string;
    match_query?: string;
    evaluator?: string;
    debounce_seconds?: number;
    auto_complete?: boolean;
    interval_minutes?: number;
    always_notify?: boolean;
    duration_hours?: number;
  };

  function handleIndefiniteChange(checked: boolean) {
    indefinite = checked;

    if (checked) {
      durationHours = "";
    }
  }

  function buildOptionalFields() {
    const cleanTopic = topicId.trim();
    const cleanQuery = matchQuery.trim();
    const debounceSecs = Number.parseInt(String(debounceSeconds || "0"), 10) || 0;
    const durHrs = Number.parseFloat(String(durationHours || "0"));
    const fields: Partial<CreateNotifyJobPayload> = {};

    if (cleanTopic) {
      fields.topic_id = cleanTopic;
    }

    if (cleanQuery) {
      fields.match_query = cleanQuery;
    }

    if (evaluator) {
      fields.evaluator = evaluator;
    }

    if (debounceSecs > 0) {
      fields.debounce_seconds = debounceSecs;
    }

    if (autoComplete) {
      fields.auto_complete = true;
    }

    if (mode !== "event") {
      fields.interval_minutes = Math.max(1, Number.parseFloat(String(intervalMinutes || "30")) || 30);
      fields.always_notify = alwaysNotify;
    }

    if (!indefinite && durHrs > 0) {
      fields.duration_hours = durHrs;
    }

    return fields;
  }

  function buildPayload(cleanTitle: string, cleanDescription: string) {
    const parsedSources = sources
      .split(",")
      .map((s) => s.trim().toLowerCase())
      .filter(Boolean);

    const payload: CreateNotifyJobPayload = {
      title: cleanTitle,
      description: cleanDescription,
      mode,
      routing_action: routingAction || "notify",
      sources: parsedSources,
      channel_id: channel.trim() || "general",
      priority: priority || "normal",
      indefinite,
      ...buildOptionalFields(),
    };

    return payload;
  }

  async function handleSubmit() {
    if (saving) {
      return;
    }

    const cleanTitle = title.trim();
    const cleanDescription = description.trim();

    if (!(cleanTitle && cleanDescription)) {
      appStore.toast("Title and criteria description are required", "error");

      return;
    }

    const payload = buildPayload(cleanTitle, cleanDescription);
    saving = true;

    try {
      await api("POST", "/v1/assistant/notify-jobs", payload);
      appStore.toast(`Created notify job "${cleanTitle}"`, "ok");
      appStore.closeModal();

      if (onCreated) {
        await onCreated();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to create notify job", "error");
    } finally {
      saving = false;
    }
  }
</script>

<form
  class="flex flex-col gap-3 min-w-0"
  onsubmit={(e) => {
    e.preventDefault();
    void handleSubmit();
  }}
>
  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
    <Field label="Job Title">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder="e.g. Slack deployment failures"
          bind:value={title}
        />
      {/snippet}
    </Field>

    <Field label="Target Channel">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder="general"
          bind:value={channel}
        />
      {/snippet}
    </Field>
  </div>

  <Field label="Notification Criteria / Instructions">
    {#snippet children(id)}
      <textarea
        {id}
        rows={3}
        placeholder="Describe what Jev/assistant should notify you about..."
        bind:value={description}
        onkeydown={handleFormTextareaKeydown}
      ></textarea>
    {/snippet}
  </Field>

  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
    <Field label="Mode">
      {#snippet children(id)}
        <select {id} bind:value={mode}>
          <option value="event">Event-driven (Jev evaluates inbound events)</option>
          <option value="schedule">Scheduled check / summary</option>
          <option value="hybrid">Hybrid (inbound events + periodic check)</option>
        </select>
      {/snippet}
    </Field>

    <Field label="Routing Action">
      {#snippet children(id)}
        <select {id} bind:value={routingAction}>
          <option value="notify">Notify (wake + loud Discord alert)</option>
          <option value="wake">Wake (channel policy only)</option>
          <option value="attach_context">Attach Context (silent note, 0 LLM)</option>
          <option value="resolve">Resolve Topic (silent, 0 LLM)</option>
          <option value="ignore">Ignore (suppress matching event)</option>
        </select>
      {/snippet}
    </Field>
  </div>

  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
    <Field label="Sources (comma-separated, optional)">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder="Optional: slack, github, agent, infra (blank = all)"
          bind:value={sources}
        />
      {/snippet}
    </Field>

    <Field label="Topic (optional)">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder='Blank, or "auto" to match open topics'
          bind:value={topicId}
        />
      {/snippet}
    </Field>
  </div>

  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
    <Field label="Tier-0 Query DSL (optional)">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder="Optional Tier-0 DSL: e.g. source:github event_type:pull_request"
          bind:value={matchQuery}
        />
      {/snippet}
    </Field>

    <Field label="Evaluator">
      {#snippet children(id)}
        <select {id} bind:value={evaluator}>
          <option value="">Auto (default triage)</option>
          <option value="deterministic">Deterministic DSL only (0 tokens)</option>
          <option value="jev">Jev (fast triage)</option>
          <option value="haiku">Haiku (summary &amp; escalation)</option>
          <option value="llm">Full Assistant LLM</option>
        </select>
      {/snippet}
    </Field>
  </div>

  {#if mode !== "event"}
    <div class="flex flex-col gap-1.5 min-w-0">
      <Field label="Check Interval (minutes)">
        {#snippet children(id)}
          <input
            {id}
            type="number"
            min="1"
            bind:value={intervalMinutes}
          />
        {/snippet}
      </Field>

      <label class="flex items-center gap-2 text-[13px] cursor-pointer">
        <input
          type="checkbox"
          class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
          bind:checked={alwaysNotify}
        />
        <span>Always send summary on every tick (instead of notify-only-on-match)</span>
      </label>
    </div>
  {/if}

  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
    <Field label="Debounce Window (seconds, optional)">
      {#snippet children(id)}
        <input
          {id}
          type="number"
          min="0"
          placeholder="0 (no debounce)"
          bind:value={debounceSeconds}
        />
      {/snippet}
    </Field>

    <Field label="Duration Limit (hours, optional)">
      {#snippet children(id)}
        <input
          {id}
          type="number"
          min="0.25"
          step="0.25"
          placeholder="Blank = auto-retire when irrelevant"
          disabled={indefinite}
          bind:value={durationHours}
        />
      {/snippet}
    </Field>
  </div>

  <Field label="Priority">
    {#snippet children(id)}
      <select {id} bind:value={priority}>
        <option value="normal">Normal (loud in channel)</option>
        <option value="urgent">Urgent (@mention + urgent alert)</option>
      </select>
    {/snippet}
  </Field>

  <label class="flex items-center gap-2 text-[13px] cursor-pointer">
    <input
      type="checkbox"
      class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
      bind:checked={autoComplete}
    />
    <span>Auto-complete rule after first matching trigger (one-shot watch)</span>
  </label>

  <label class="flex items-center gap-2 text-[13px] cursor-pointer">
    <input
      type="checkbox"
      class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
      checked={indefinite}
      onchange={(e) => handleIndefiniteChange(e.currentTarget.checked)}
    />
    <span>Keep active indefinitely (no time expiry or relevance auto-retirement)</span>
  </label>

  <div class="flex flex-wrap items-center gap-1.5">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={saving}>Create Notify Job</button>
  </div>
</form>
