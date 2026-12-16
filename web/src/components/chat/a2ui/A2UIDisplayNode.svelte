<script lang="ts">
  import { type A2UIComponent, type A2UITone, scalarText } from "../../../lib/chat/a2ui";
  import { toneText } from "../../../lib/chat/a2uiStyle";
  import { isNumber, isString, type JsonValue } from "../../../lib/decode";
  import CopyButton from "../../CopyButton.svelte";
  import SvgIcon from "../../SvgIcon.svelte";
  import AlertBanner from "../../ui/AlertBanner.svelte";
  import A2UIChart from "./A2UIChart.svelte";
  import type { A2UISurfaceContext } from "./A2UINodeRenderer.svelte";

  interface Props {
    kind: string;
    comp: A2UIComponent;
    tone: A2UITone;
    itemScope: JsonValue | undefined;
    modelRevision: number;
    readValue: A2UISurfaceContext["readValue"];
  }

  let { kind, comp, tone, itemScope, modelRevision, readValue }: Props = $props();

  const icons = {
    info: "M12 8h.01 M11 12h1v4h1",
    ok: "m7 12 3 3 7-7",
    warn: "M12 7v6 M12 17h.01",
    danger: "m8 8 8 8 M16 8l-8 8",
  };
</script>

{#if kind === "Chart"}
  <A2UIChart
    title={scalarText(readValue(comp.title, itemScope, modelRevision))}
    values={readValue(comp.values, itemScope, modelRevision)}
    labels={readValue(comp.labels, itemScope, modelRevision)}
    variant={comp.variant ?? "bar"}
    {tone}
  />
{:else if kind === "Progress"}
  {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
  {@const raw = readValue(comp.value, itemScope, modelRevision)}
  {@const percent = isNumber(raw) && Number.isFinite(raw) ? Math.min(100, Math.max(0, raw)) : undefined}
  <div class="flex min-w-0 flex-col gap-2 py-1">
    <div class="flex items-baseline justify-between gap-2 text-[13px] font-semibold">
      <span>{label}</span>
      <span class={["font-mono", toneText[tone]]}>{percent === undefined ? "—" : `${percent}%`}</span>
    </div>
    <div class="overflow-hidden rounded-full bg-border-subtle" role="progressbar" aria-label={label} aria-valuenow={percent} aria-valuemin="0" aria-valuemax="100">
      <svg class={["block h-2.5 w-full", toneText[tone]]} aria-hidden="true">
        <rect width={`${percent ?? 0}%`} height="100%" rx="4" fill="currentColor" />
      </svg>
    </div>
  </div>
{:else if kind === "Callout"}
  {@const variant = tone === "neutral" ? "info" : tone}
  <AlertBanner {variant}>
    <div class="flex items-start gap-2.5">
      <SvgIcon className="size-5 shrink-0" paths={["M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0", icons[variant]]}/>
      <div class="min-w-0">
        <div class="font-semibold">{scalarText(readValue(comp.title, itemScope, modelRevision))}</div>
        <div class="mt-0.5 whitespace-pre-wrap text-text">{scalarText(readValue(comp.text, itemScope, modelRevision))}</div>
      </div>
    </div>
  </AlertBanner>
{:else if kind === "CodeBlock"}
  {@const code = isString(comp.code) ? comp.code : scalarText(readValue(comp.code, itemScope, modelRevision))}
  <div class="chat-code-wrap my-0">
    <div class="chat-code-header">
      <span class="chat-code-lang text-text-muted">{comp.language || "code"}</span>
      <CopyButton text={code} className="btn btn-sm min-w-16 max-md:min-h-[42px]" />
    </div>
    <pre class="code-block max-h-[360px] overflow-auto"><code>{code}</code></pre>
  </div>
{/if}
