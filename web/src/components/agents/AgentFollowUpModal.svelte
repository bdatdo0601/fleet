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
    onSent?: (res: FollowUpResponse) => void;
  }

  let { agent, onSent }: Props = $props();

  function handleSent(res: FollowUpResponse) {
    appStore.closeModal();
    onSent?.(res);
  }
</script>

<AgentFollowUpForm
  target={agent}
  sessionObj={typeof agent === "object" ? agent : null}
  onSent={handleSent}
/>
