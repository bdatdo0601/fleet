<script lang="ts">
  import type { Tokens } from "marked";
  import {
    createStreamingMarkdownParser,
    extractCodeLang,
    type MarkdownToken,
    parseMarkdownBlocks,
    sanitizeLinkHref,
    splitListItemContent,
    toBlockTokens,
    toMarkedTokens,
  } from "../../lib/chat/markdown";
  import CopyButton from "../CopyButton.svelte";

  interface Props {
    content?: string;
    blocks?: MarkdownToken[];
    streaming?: boolean;
    className?: string;
  }

  let { content = "", blocks = undefined, streaming = false, className = "" }: Props = $props();

  const HEADING_TAGS = ["h1", "h2", "h3", "h4", "h5", "h6"] as const;
  const ALIGN_CLASSES = { left: "text-left", center: "text-center", right: "text-right" } as const;
  const streamParser = createStreamingMarkdownParser();

  const resolvedBlocks = $derived<MarkdownToken[]>(
    blocks !== undefined
      ? blocks
      : streaming
        ? streamParser.parse(content)
        : parseMarkdownBlocks(content),
  );

  const showStreamCaret = $derived(
    streaming && (blocks !== undefined ? resolvedBlocks.length > 0 : content.trim().length > 0),
  );

  function headingTag(level: number) {
    return HEADING_TAGS[Math.min(Math.max(level || 1, 1), 6) - 1] ?? "h1";
  }
</script>

{#snippet streamCaret(show: boolean)}
  {#if show}<span class="chat-stream-caret" aria-hidden="true"></span>{/if}
{/snippet}

{#snippet renderInline(tokens: MarkdownToken[])}
  {#each tokens as tok}
    {#if tok.type === "text" && tok.tokens?.length}
      {@render renderInline(toMarkedTokens(tok.tokens))}
    {:else if tok.type === "text" || tok.type === "escape" || tok.type === "html"}
      {tok.text}
    {:else if tok.type === "br"}
      <br />
    {:else if tok.type === "codespan"}
      <code class="inline-code">{tok.text}</code>
    {:else if tok.type === "strong"}
      <strong>{@render renderInline(toMarkedTokens(tok.tokens))}</strong>
    {:else if tok.type === "em"}
      <em>{@render renderInline(toMarkedTokens(tok.tokens))}</em>
    {:else if tok.type === "del"}
      <del>{@render renderInline(toMarkedTokens(tok.tokens))}</del>
    {:else if tok.type === "link"}
      {@const safeHref = sanitizeLinkHref(tok.href)}
      {#if safeHref}
        {@const isHash = safeHref.startsWith("#")}
        <a
          class="chat-link"
          href={safeHref}
          title={tok.title || undefined}
          target={isHash ? undefined : "_blank"}
          rel={isHash ? undefined : "noopener noreferrer"}
        >
          {#if tok.tokens.length > 0}
            {@render renderInline(toMarkedTokens(tok.tokens))}
          {:else}
            {tok.text}
          {/if}
        </a>
      {:else}
        {tok.raw}
      {/if}
    {:else if tok.type === "image"}
      {@const safeSrc = sanitizeLinkHref(tok.href)}
      {#if safeSrc.startsWith("/")}
        <img
          class="chat-md-img"
          src={safeSrc}
          alt={tok.text || ""}
          title={tok.title || undefined}
          loading="lazy"
        />
      {:else if safeSrc}
        <a
          class="chat-link"
          href={safeSrc}
          title={tok.title || undefined}
          target="_blank"
          rel="noopener noreferrer"
        >{tok.text || safeSrc}</a>
      {:else}
        {tok.raw}
      {/if}
    {/if}
  {/each}
{/snippet}

{#snippet renderListItems(items: Tokens.ListItem[], withCaret: boolean)}
  {#each items as rawItem, idx}
    {@const item = splitListItemContent(rawItem)}
    {@const isLastItem = withCaret && idx === items.length - 1}
    {@const isTask = item.checked !== null}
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
      {#if item.inline.length > 0}{@render renderInline(item.inline)}{/if}
      {#if item.blocks.length > 0}
        {@render renderBlocks(item.blocks, isLastItem)}
      {:else}
        {@render streamCaret(isLastItem)}
      {/if}
    </li>
  {/each}
{/snippet}

{#snippet renderBlocks(blockList: MarkdownToken[], withCaret: boolean)}
  {#each blockList as block, idx}
    {@const isLast = withCaret && idx === blockList.length - 1}
    {#if block.type === "heading"}
      <svelte:element this={headingTag(block.depth)} class={`chat-h chat-h${block.depth}`}>
        {@render renderInline(toMarkedTokens(block.tokens))}
        {@render streamCaret(isLast)}
      </svelte:element>
    {:else if block.type === "paragraph" || block.type === "text" || block.type === "html"}
      <p class="chat-p">
        {#if block.type === "html"}
          {block.text.trimEnd()}
        {:else}
          {@render renderInline(block.tokens?.length ? toMarkedTokens(block.tokens) : [block])}
        {/if}
        {@render streamCaret(isLast)}
      </p>
    {:else if block.type === "hr"}
      <hr class="chat-hr" />
      {@render streamCaret(isLast)}
    {:else if block.type === "blockquote"}
      <blockquote class="chat-quote">
        {@render renderBlocks(toBlockTokens(block.tokens), isLast)}
      </blockquote>
    {:else if block.type === "code"}
      <div class="chat-code-wrap">
        <div class="chat-code-header">
          <span class="chat-code-lang">{extractCodeLang(block.lang)}</span>
          <CopyButton text={block.text} className="chat-code-copy" />
        </div>
        <pre class="code-block"><code>{block.text}</code></pre>
      </div>
      {@render streamCaret(isLast)}
    {:else if block.type === "list"}
      <svelte:element
        this={block.ordered ? "ol" : "ul"}
        class={block.ordered ? "chat-list list-decimal" : "chat-list list-disc"}
        start={block.ordered && block.start && block.start !== 1 ? block.start : undefined}
      >
        {@render renderListItems(block.items, isLast)}
      </svelte:element>
    {:else if block.type === "table"}
      <div class="chat-table-wrap">
        <table class="chat-table">
          <thead>
            <tr>
              {#each block.header as cell, colIdx}
                {@const align = block.align[colIdx]}
                <th class={align ? ALIGN_CLASSES[align] : undefined}>
                  {@render renderInline(toMarkedTokens(cell.tokens))}
                </th>
              {/each}
            </tr>
          </thead>
          <tbody>
            {#each block.rows as row}
              <tr>
                {#each row as cell, colIdx}
                  {@const align = block.align[colIdx]}
                  <td class={align ? ALIGN_CLASSES[align] : undefined}>
                    {@render renderInline(toMarkedTokens(cell.tokens))}
                  </td>
                {/each}
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {@render streamCaret(isLast)}
    {/if}
  {/each}
{/snippet}

<div class={`chat-md${className ? ` ${className}` : ""}`}>
  {#if resolvedBlocks.length > 0}
    {@render renderBlocks(resolvedBlocks, showStreamCaret)}
  {:else}
    {@render streamCaret(showStreamCaret)}
  {/if}
</div>
