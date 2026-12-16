<script lang="ts">
  import { api } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import type { EventIngressRule, RuleTestResponse } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";

  interface Props {
    rules: EventIngressRule[];
  }

  interface RuleTestState {
    loading?: boolean;
    error?: string;
    result?: RuleTestResponse;
  }

  let { rules = $bindable([]) }: Props = $props();
  let testStates = $state<Record<string, RuleTestState>>({});

  function keyForRule(rule: EventIngressRule, idx: number) {
    return rule.id || `idx-${idx}`;
  }

  function addRule() {
    const nextIdx = rules.length + 1;

    rules = [
      ...rules,
      {
        id: `rule-${Date.now()}-${nextIdx}`,
        name: "",
        enabled: true,
        match_query: "",
        sink: "noise",
        channel_id: "",
        priority: "",
      },
    ];
  }

  function moveRule(idx: number, delta: number) {
    const target = idx + delta;

    if (target < 0 || target >= rules.length) {
      return;
    }

    const copy = [...rules];
    const [moved] = copy.splice(idx, 1);

    copy.splice(target, 0, moved);
    rules = copy;
  }

  function removeRule(idx: number) {
    rules = rules.filter((_, i) => i !== idx);
  }

  async function testRule(rule: EventIngressRule, idx: number) {
    const key = keyForRule(rule, idx);
    const matchQuery = (rule.match_query || "").trim();

    if (!matchQuery) {
      testStates = {
        ...testStates,
        [key]: { error: "Enter a match query before testing." },
      };

      return;
    }

    testStates = { ...testStates, [key]: { loading: true } };

    try {
      const result = await api<RuleTestResponse>("POST", "/v1/assistant/events/rules/test", {
        match_query: matchQuery,
        limit: 50,
      });

      testStates = { ...testStates, [key]: { result } };
    } catch (err) {
      testStates = { ...testStates, [key]: { error: readErrorMessage(err) } };
    }
  }
</script>

<section
  class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
>
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="min-w-0">
      <h4 class="m-0 text-[14px] font-semibold text-text">Ingress Filter Rules</h4>
      <div class="text-xs text-text-soft">
        Evaluated top-to-bottom (first match wins). Events matching no rule enter the Digest staging buffer for Triage.
      </div>
    </div>
    <button type="button" class="btn btn-sm" onclick={addRule}>+ Add rule</button>
  </div>

  {#if rules.length === 0}
    <div class="text-xs text-text-soft border border-dashed border-border rounded-[10px] px-3 py-2.5">
      No custom ingress rules configured. All non-urgent events flow to Digest for cadenced Triage.
    </div>
  {:else}
    <div class="flex flex-col gap-2.5 min-w-0">
      {#each rules as rule, idx (rule.id || idx)}
        {@const key = keyForRule(rule, idx)}
        {@const testState = testStates[key]}
        <div class="border border-border-subtle rounded-[10px] p-2.5 flex flex-col gap-2 bg-surface-2/40 min-w-0">
          <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
            <div class="flex items-center gap-2 min-w-0">
              <label class="flex items-center gap-1.5 text-[13px] cursor-pointer">
                <input type="checkbox" bind:checked={rule.enabled} />
                <span class="font-medium">#{idx + 1}</span>
              </label>
              <Badge
                text={rule.sink === "escalate" ? "Escalate" : rule.sink === "digest" ? "Hold in Digest" : "Drop"}
                variant={rule.sink === "escalate" ? "warn" : rule.sink === "digest" ? "info" : "neutral"}
              />
            </div>
            <div class="flex flex-wrap items-center gap-1">
              <button
                type="button"
                class="btn btn-sm"
                disabled={idx === 0}
                onclick={() => moveRule(idx, -1)}
              >
                Up
              </button>
              <button
                type="button"
                class="btn btn-sm"
                disabled={idx === rules.length - 1}
                onclick={() => moveRule(idx, 1)}
              >
                Down
              </button>
              <button
                type="button"
                class="btn btn-sm"
                disabled={Boolean(testState?.loading)}
                onclick={() => void testRule(rule, idx)}
              >
                {testState?.loading ? "Testing..." : "Test rule"}
              </button>
              <button type="button" class="btn btn-sm btn-danger" onclick={() => removeRule(idx)}>
                Delete
              </button>
            </div>
          </div>

          {#if rule.sink === "noise" && rule.confirmed_stream && rule.match_query === `type:${rule.confirmed_stream}`}
            <p class="text-xs text-danger-text wrap-anywhere">
              Entire stream · {rule.confirmed_stream} across all accounts, including urgent alerts.
            </p>
          {:else if rule.sink === "noise" && rule.mute_pattern}
            <p class="text-xs text-text-muted wrap-anywhere">
              Fleet may also quiet similar updates from the same sender · {rule.mute_pattern}
            </p>
          {/if}

          <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-2 min-w-0 [&>*]:min-w-0">
            <Field label="Rule Name">
              {#snippet children(id)}
                <input {id} type="text" placeholder="e.g. Mute noisy bots" bind:value={rule.name} />
              {/snippet}
            </Field>
            <Field label="Match Query" hint="e.g. source:slack type:slack.* -severity:error">
              {#snippet children(id)}
                <input {id} type="text" placeholder="source:slack type:..." bind:value={rule.match_query} />
              {/snippet}
            </Field>
            <Field label="Action (Sink)">
              {#snippet children(id)}
                <select {id} bind:value={rule.sink}>
                  <option value="noise">Drop all matching events (Noise)</option>
                  <option value="digest">Hold in Digest</option>
                  <option value="escalate">Escalate Immediately</option>
                </select>
              {/snippet}
            </Field>
            {#if rule.sink === "digest"}
              <Field label="Triage Priority Tier">
                {#snippet children(id)}
                  <select {id} bind:value={rule.priority}>
                    <option value="">Auto</option>
                    <option value="immediate">Immediate (0s)</option>
                    <option value="fast">Fast (15s / 45s)</option>
                    <option value="bursty">Bursty (30s / 2m)</option>
                    <option value="low">Low (briefing only)</option>
                  </select>
                {/snippet}
              </Field>
            {:else if rule.sink === "escalate"}
              <Field label="Target Channel (optional)">
                {#snippet children(id)}
                  <input {id} type="text" placeholder="general or work" bind:value={rule.channel_id} />
                {/snippet}
              </Field>
              <Field label="Escalation Priority">
                {#snippet children(id)}
                  <select {id} bind:value={rule.priority}>
                    <option value="">Normal</option>
                    <option value="urgent">Urgent</option>
                  </select>
                {/snippet}
              </Field>
            {/if}
            <Field label="Reason (optional)">
              {#snippet children(id)}
                <input {id} type="text" placeholder="Why this rule exists" bind:value={rule.reason} />
              {/snippet}
            </Field>
            <Field label="Expires At (optional RFC3339)">
              {#snippet children(id)}
                <input {id} type="text" placeholder="2026-12-31T23:59:00Z" bind:value={rule.expires_at} />
              {/snippet}
            </Field>
          </div>

          {#if testState?.error}
            <div class="text-xs text-danger">{testState.error}</div>
          {:else if testState?.result}
            <div class="text-xs bg-surface border border-border-subtle rounded-[8px] px-2.5 py-2 flex flex-col gap-1 min-w-0 overflow-hidden wrap-anywhere break-words">
              <div class="font-medium text-text">
                Matched {testState.result.matched_count} of {testState.result.total_checked} recent events
              </div>
              {#if testState.result.samples.length > 0}
                <ul class="m-0 pl-4 flex flex-col gap-0.5 text-text-soft min-w-0">
                  {#each testState.result.samples as sample (sample.id)}
                    <li class="min-w-0 wrap-anywhere break-words">
                      <span class="font-mono">{sample.type}</span>
                      {#if sample.source}· {sample.source}{/if}
                      {#if sample.subject || sample.title}— {sample.title || sample.subject}{/if}
                    </li>
                  {/each}
                </ul>
              {/if}
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</section>
