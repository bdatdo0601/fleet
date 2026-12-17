<script module lang="ts">
  export { openFollowUpModal } from "../../lib/agentsModals";
</script>

<script lang="ts">
  import type { FollowUpResponse } from "../../lib/agents";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession } from "../../lib/types";
  import AgentFollowUpForm from "./AgentFollowUpForm.svelte";

  interface Props {
    agent: AgentSession | string;
    request?: string;
    task?: string;
    onSent?: (res: FollowUpResponse) => void;
  }

  let { agent, onSent, request, task }: Props = $props();

  function handleSent(res: FollowUpResponse) {
    appStore.closeModal();
    onSent?.(res);
  }
</script>

{#if task}
  <div class="mb-3 rounded-lg bg-surface-alt px-3 py-2 text-sm wrap-anywhere">
    <p class="text-xs font-semibold text-text-muted">Current task</p>
    {task}
  </div>
{/if}

<AgentFollowUpForm
  target={agent}
  initialMessage={request ? `Continue this work in your current session. Do not spawn another agent.\n\nOriginal request: ${request}` : ""}
  sessionObj={typeof agent === "object" ? agent : null}
  onSent={handleSent}
/>
