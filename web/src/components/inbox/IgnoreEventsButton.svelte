<script lang="ts">
  import { confirmStreamMute, type DigestIgnoreScope } from "../../lib/digest";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";

  interface Props {
    disabled?: boolean;
    label?: string;
    itemTarget?: string;
    sourceTarget?: string;
    streamTarget?: string;
    size?: "sm" | "xs";
    align?: "left" | "right";
    onIgnore: (hours: number, scope?: DigestIgnoreScope) => Promise<void> | void;
  }

  let {
    disabled = false,
    label = "",
    itemTarget = "",
    sourceTarget = "",
    streamTarget = "",
    size = "sm",
    align = "left",
    onIgnore,
  }: Props = $props();

  const items = $derived.by(() => {
    const entries: ActionSplitItem[] = itemTarget ? [
      {
        id: "mute-item-24h",
        label: "Mute this item (24h)",
        description: `Mute ${itemTarget} for 24 hours`,
        onSelect: () => onIgnore(24, "item"),
      },
      {
        id: "mute-item-forever",
        label: "Mute this item forever",
        description: `Permanently mute ${itemTarget}`,
        variant: "danger",
        onSelect: () => onIgnore(0, "item"),
      },
    ] : [];

    if (sourceTarget && sourceTarget !== itemTarget) {
      entries.push(
        {
          id: "briefing-only-24h",
          label: "Briefing only for source (24h)",
          description: `Keep ${sourceTarget} in scheduled briefings for 24 hours`,
          onSelect: () => onIgnore(24, "briefing_only"),
        },
        {
          id: "mute-channel-24h",
          label: "Mute entire channel (24h)",
          description: `Mute all threads in ${sourceTarget} for 24 hours`,
          variant: "danger",
          onSelect: () => onIgnore(24, "source"),
        },
      );
    }

    if (streamTarget) {
      for (const hours of [24, 0]) {
        entries.push({
          id: `mute-stream-${hours}`,
          label: hours ? "Mute entire stream (24h)…" : "Mute entire stream forever…",
          description: `All accounts and senders · ${streamTarget}`,
          variant: "danger",
          onSelect: () => confirmStreamMute(streamTarget, hours, (scope) => onIgnore(hours, scope)),
        });
      }
    }

    return entries;
  });
</script>

{#if itemTarget || streamTarget}
  <ActionSplitButton
    label={itemTarget ? label || "Mute this item" : "Mute entire stream…"}
    {size}
    {align}
    {disabled}
    menuHeader={itemTarget ? `Mute target · ${itemTarget}` : `Event type · ${streamTarget}`}
    title="Item mutes can also quiet similar routine updates from the same sender."
    {items}
    onPrimary={() => itemTarget ? onIgnore(24, "item") : confirmStreamMute(streamTarget, 24, (scope) => onIgnore(24, scope))}
  />
{/if}
