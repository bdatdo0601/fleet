<script lang="ts">
  import type { ClientPlatform } from "../../lib/chat/sessionsDeepLink";
  import {
    type ExternalLink,
    PREFER_NATIVE_APP_KEY,
    readPreferNativeAppLinks,
    resolveExternalLinks,
  } from "../../lib/externalLinks";

  interface Props {
    links?: readonly ExternalLink[];
    max?: number;
    compact?: boolean;
    preferApp?: boolean;
    platform?: ClientPlatform;
    className?: string;
  }

  let {
    links = [],
    max = 3,
    compact = false,
    preferApp = undefined,
    platform = undefined,
    className = "",
  }: Props = $props();

  let expanded = $state(false);
  let storedPreferApp = $state<boolean | undefined>(readPreferNativeAppLinks());

  $effect(() => {
    const onStorage = (ev: StorageEvent) => {
      if (ev.key === null || ev.key === PREFER_NATIVE_APP_KEY) {
        storedPreferApp = readPreferNativeAppLinks();
      }
    };

    window.addEventListener("storage", onStorage);

    return () => window.removeEventListener("storage", onStorage);
  });

  const effectivePreferApp = $derived(preferApp ?? storedPreferApp);

  const resolved = $derived.by(() => {
    const raw = resolveExternalLinks(links, { preferApp: effectivePreferApp, platform });
    const out: Array<(typeof raw)[number] & { count: number }> = [];
    const byKey = new Map<string, (typeof out)[number]>();

    for (const item of raw) {
      const prov = (item.provider || "").trim().toLowerCase();
      const normLabel = (item.label || "").trim().toLowerCase().replace(/\s+/g, " ");
      const collapsible = Boolean(normLabel) && prov !== "rss";

      if (collapsible) {
        const key = `${prov}\0${normLabel}`;
        const existing = byKey.get(key);

        if (existing) {
          existing.primaryHref = item.primaryHref;
          existing.webHref = item.webHref;
          existing.appHref = item.appHref;
          existing.isNativeApp = item.isNativeApp;
          existing.count += 1;
          continue;
        }

        const entry = { ...item, count: 1 };
        byKey.set(key, entry);
        out.push(entry);
        continue;
      }

      out.push({ ...item, count: 1 });
    }

    return out;
  });

  const cap = $derived(Math.max(1, max));
  const hiddenCount = $derived(Math.max(0, resolved.length - cap));
  const visible = $derived(expanded || hiddenCount === 0 ? resolved : resolved.slice(0, cap));

  function stopClick(ev: MouseEvent) {
    ev.stopPropagation();
  }
</script>

{#if resolved.length > 0}
  <div class={`flex flex-wrap items-center gap-1.5 min-w-0${className ? ` ${className}` : ""}`}>
    {#each visible as item (`${item.primaryHref}|${item.label}`)}
      {@const pillSize = compact ? "px-2 py-0.5 text-[11px]" : "px-2.5 py-[3px] text-[12px]"}
      {@const altHref = item.isNativeApp ? item.webHref : item.appHref}
      {@const altIsNative = Boolean(altHref && !item.isNativeApp)}
      <span
        class="inline-flex items-center rounded-full border border-border-subtle bg-surface-alt/70 text-text-muted max-w-full min-w-0"
      >
        <a
          href={item.primaryHref}
          target={item.isNativeApp ? undefined : "_blank"}
          rel={item.isNativeApp ? undefined : "noopener noreferrer"}
          title={item.title}
          onclick={stopClick}
          class={`${pillSize} inline-flex items-center gap-1 font-medium text-text hover:text-accent-text no-underline min-w-0`}
        >
          <span class="truncate max-w-[180px]">{item.label}{item.count > 1 ? ` · ${item.count}` : ""}</span>
          <span class="text-[10px] text-text-soft shrink-0" aria-hidden="true">↗</span>
        </a>
        {#if altHref}
          <a
            href={altHref}
            target={altIsNative ? undefined : "_blank"}
            rel={altIsNative ? undefined : "noopener noreferrer"}
            title={altIsNative ? "Open in desktop/mobile app" : "Open in browser"}
            aria-label={`${item.label} (${altIsNative ? "Open in app" : "Open in browser"})`}
            onclick={stopClick}
            class="pr-2 pl-1 py-0.5 text-[10px] text-text-soft hover:text-accent-text border-l border-border-subtle no-underline shrink-0"
          >
            {altIsNative ? "App" : "Web"}
          </a>
        {/if}
      </span>
    {/each}
    {#if hiddenCount > 0 && !expanded}
      <button
        type="button"
        class="px-2 py-0.5 rounded-full border border-border-subtle bg-surface text-[11px] font-medium text-text-muted hover:text-text cursor-pointer"
        onclick={(ev) => {
          ev.stopPropagation();
          expanded = true;
        }}
      >
        +{hiddenCount}
      </button>
    {/if}
  </div>
{/if}
