<script lang="ts">
  import { type DigestIgnoreScope, describeDigestIgnoreTargets } from "../../lib/digest";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";

  interface Props {
    disabled?: boolean;
    label?: string;
    category?: string;
    subject?: string;
    itemTarget?: string;
    sourceTarget?: string;
    size?: "sm" | "xs";
    align?: "left" | "right";
    onIgnore: (hours: number, scope?: DigestIgnoreScope) => Promise<void> | void;
  }

  let {
    disabled = false,
    label = "",
    category = "",
    subject = "",
    itemTarget = "",
    sourceTarget = "",
    size = "sm",
    align = "left",
    onIgnore,
  }: Props = $props();

  const targets = $derived(
    describeDigestIgnoreTargets({
      category,
      subject,
      itemTarget,
      sourceTarget,
    }),
  );

  const primaryLabel = $derived(label || (targets.itemTarget ? "Mute this item" : "Mute source"));

  const menuHeader = $derived(
    targets.itemTarget
      ? `Scope: ${targets.itemTarget} (source: ${targets.sourceTarget})`
      : `Global filter: ${targets.sourceTarget}`,
  );

  const items = $derived.by(() => {
    const entries: ActionSplitItem[] = [];

    if (targets.itemTarget) {
      entries.push(
        {
          id: "mute-item-24h",
          label: "Mute this item (24h)",
          description: `Drop future events for ${targets.itemTarget} only`,
          onSelect: () => onIgnore(24, "item"),
        },
        {
          id: "mute-item-forever",
          label: "Mute this item forever",
          description: `Permanently drop events for ${targets.itemTarget} only`,
          onSelect: () => onIgnore(0, "item"),
        },
      );
    }

    entries.push(
      {
        id: "briefing-only-24h",
        label: "Briefing only for source (24h)",
        description: `Stop immediate alerts for ${targets.sourceTarget}; include in scheduled briefings`,
        onSelect: () => onIgnore(24, "briefing_only"),
      },
      {
        id: "mute-source-4h",
        label: "Mute all matching events (4h)",
        description: `Global Ingress noise rule: drop all ${targets.sourceTarget} events for 4h`,
        onSelect: () => onIgnore(4, "source"),
      },
      {
        id: "mute-source-24h",
        label: "Mute all matching events (24h)",
        description: `Global Ingress noise rule: drop all ${targets.sourceTarget} events for 24h`,
        onSelect: () => onIgnore(24, "source"),
      },
      {
        id: "mute-source-forever",
        label: "Mute all matching events forever",
        description: `Global Ingress noise rule: permanently drop all ${targets.sourceTarget} events`,
        variant: "danger",
        onSelect: () => onIgnore(0, "source"),
      },
    );

    return entries;
  });

  function handlePrimary() {
    if (targets.itemTarget) {
      void onIgnore(24, "item");

      return;
    }

    void onIgnore(4, "source");
  }
</script>

<ActionSplitButton
  label={primaryLabel}
  {size}
  {align}
  {disabled}
  {menuHeader}
  {items}
  onPrimary={handlePrimary}
/>
