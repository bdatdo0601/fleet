<script lang="ts">
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";

  interface Props {
    disabled?: boolean;
    label?: string;
    onIgnore: (hours: number) => Promise<void> | void;
  }

  let { disabled = false, label = "Ignore Matching Events", onIgnore }: Props = $props();

  const items: ActionSplitItem[] = [
    {
      id: "ignore-1h",
      label: "Ignore matching events for 1h",
      description: "Filter future normalized events with a 1h Ingress noise rule",
      onSelect: () => onIgnore(1),
    },
    {
      id: "ignore-4h",
      label: "Ignore matching events for 4h",
      description: "Filter future normalized events with a 4h Ingress noise rule",
      onSelect: () => onIgnore(4),
    },
    {
      id: "ignore-24h",
      label: "Ignore matching events for 24h",
      description: "Filter future normalized events with a 24h Ingress noise rule",
      onSelect: () => onIgnore(24),
    },
    {
      id: "ignore-forever",
      label: "Ignore matching events forever",
      description: "Create a permanent Ingress noise rule for this event pattern",
      onSelect: () => onIgnore(0),
    },
  ];
</script>

<ActionSplitButton
  {label}
  {disabled}
  {items}
  onPrimary={() => {
    void onIgnore(4);
  }}
/>
