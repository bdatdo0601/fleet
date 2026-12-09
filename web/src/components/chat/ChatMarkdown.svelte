<script lang="ts">
  import {
    type ListItem,
    type MarkdownBlock,
    parseMarkdownBlocks,
    stabilizeStreamingMarkdown,
  } from "../../lib/chat/markdown";
  import CopyButton from "../CopyButton.svelte";
  import ChatMarkdownInline from "./ChatMarkdownInline.svelte";

  interface Props {
    content?: string;
    blocks?: MarkdownBlock[];
    streaming?: boolean;
    className?: string;
  }

  let {
    content = "",
    blocks = undefined,
    streaming = false,
    className = "",
  }: Props = $props();

  const resolvedBlocks = $derived<MarkdownBlock[]>(
    blocks !== undefined
      ? blocks
      : parseMarkdownBlocks(streaming ? stabilizeStreamingMarkdown(content) : content),
  );

  const showStreamCaret = $derived(
    streaming && (blocks !== undefined ? resolvedBlocks.length > 0 : String(content || "").trim().length > 0),
  );

  function headingTag(level: number) {
    const clamped = Math.min(Math.max(level || 1, 1), 6);
    const tags = ['h1', 'h2', 'h3', 'h4', 'h5', 'h6'] as const;

    return tags[clamped - 1] ?? 'h1';
  }

  function alignClass(alignments: TableAlignmentList, idx: number) {
    const a = alignments[idx];

    if (a === 'left') {
      return 'text-left';
    }

    if (a === 'center') {
      return 'text-center';
    }

    if (a === 'right') {
      return 'text-right';
    }

    return undefined;
  }

  type TableAlignmentList = Array<"left" | "center" | "right" | null>;
</script>

{#snippet renderListItems(items: ListItem[], withCaret: boolean)}
  {#each items as item, idx}
    {@const isLastItem = withCaret && idx === items.length - 1}
    {@const isTask = item.checked !== null && item.checked !== undefined}
    <li class={isTask ? "chat-task-item" : undefined}>
      {#if isTask}
        <input
          type="checkbox"
          class="chat-task-check"
          checked={Boolean(item.checked)}
          disabled
          aria-label={item.checked ? "Completed task" : "Pending task"}
        />
      {/if}
      {#if item.inline && item.inline.length > 0}
        <ChatMarkdownInline tokens={item.inline} />
      {/if}
      {#if item.blocks && item.blocks.length > 0}
        {@render renderBlocks(item.blocks, isLastItem)}
      {:else if isLastItem}
        <span class="chat-stream-caret" aria-hidden="true"></span>
      {/if}
    </li>
  {/each}
{/snippet}

{#snippet renderBlocks(blockList: MarkdownBlock[], withCaret: boolean)}
  {#each blockList as block, idx}
    {@const isLast = withCaret && idx === blockList.length - 1}
    {#if block.type === "heading"}
      <svelte:element this={headingTag(block.level)} class={`chat-h chat-h${block.level}`}>
        <ChatMarkdownInline tokens={block.children} />
        {#if isLast}
          <span class="chat-stream-caret" aria-hidden="true"></span>
        {/if}
      </svelte:element>
    {:else if block.type === "paragraph"}
      <p class="chat-p">
        <ChatMarkdownInline tokens={block.children} />
        {#if isLast}
          <span class="chat-stream-caret" aria-hidden="true"></span>
        {/if}
      </p>
    {:else if block.type === "hr"}
      <hr class="chat-hr" />
      {#if isLast}
        <span class="chat-stream-caret" aria-hidden="true"></span>
      {/if}
    {:else if block.type === "blockquote"}
      <blockquote class="chat-quote">
        {@render renderBlocks(block.children, isLast)}
      </blockquote>
    {:else if block.type === "code"}
      <div class="chat-code-wrap">
        <div class="chat-code-header">
          <span class="chat-code-lang">{block.lang || "code"}</span>
          <CopyButton text={block.code} className="chat-code-copy" />
        </div>
        <pre class="code-block"><code>{block.code}</code></pre>
      </div>
      {#if isLast}
        <span class="chat-stream-caret" aria-hidden="true"></span>
      {/if}
    {:else if block.type === "list"}
      {#if block.ordered}
        <ol
          class="chat-list list-decimal"
          start={block.start && block.start !== 1 ? block.start : undefined}
        >
          {@render renderListItems(block.items, isLast)}
        </ol>
      {:else}
        <ul class="chat-list list-disc">
          {@render renderListItems(block.items, isLast)}
        </ul>
      {/if}
    {:else if block.type === "table"}
      <div class="chat-table-wrap">
        <table class="chat-table">
          <thead>
            <tr>
              {#each block.header as cellTokens, colIdx}
                <th class={alignClass(block.alignments, colIdx)}>
                  <ChatMarkdownInline tokens={cellTokens} />
                </th>
              {/each}
            </tr>
          </thead>
          <tbody>
            {#each block.rows as row}
              <tr>
                {#each row as cellTokens, colIdx}
                  <td class={alignClass(block.alignments, colIdx)}>
                    <ChatMarkdownInline tokens={cellTokens} />
                  </td>
                {/each}
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {#if isLast}
        <span class="chat-stream-caret" aria-hidden="true"></span>
      {/if}
    {/if}
  {/each}
{/snippet}

<div class={`chat-md${className ? ` ${className}` : ""}`}>
  {#if resolvedBlocks.length > 0}
    {@render renderBlocks(resolvedBlocks, showStreamCaret)}
  {:else if showStreamCaret}
    <span class="chat-stream-caret" aria-hidden="true"></span>
  {/if}
</div>
