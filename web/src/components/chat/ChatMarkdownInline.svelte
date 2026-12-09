<script lang="ts">
  import { type InlineToken, sanitizeLinkHref, tokenizeInlineMarkdown } from "../../lib/chat/markdown";
  import ChatMarkdownInline from "./ChatMarkdownInline.svelte";

  interface Props {
    tokens?: InlineToken[];
    text?: string;
  }

  let { tokens = undefined, text = undefined }: Props = $props();

  const resolvedTokens = $derived<InlineToken[]>(
    tokens !== undefined ? tokens : text ? tokenizeInlineMarkdown(text) : [],
  );
</script>

{#each resolvedTokens as tok}
  {#if tok.type === "text"}
    {tok.text}
  {:else if tok.type === "br"}
    <br />
  {:else if tok.type === "code"}
    <code class="inline-code">{tok.text}</code>
  {:else if tok.type === "strong"}
    <strong><ChatMarkdownInline tokens={tok.children} /></strong>
  {:else if tok.type === "em"}
    <em><ChatMarkdownInline tokens={tok.children} /></em>
  {:else if tok.type === "del"}
    <del><ChatMarkdownInline tokens={tok.children} /></del>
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
        <ChatMarkdownInline tokens={tok.children} />
      </a>
    {:else}
      <ChatMarkdownInline tokens={tok.children} />
    {/if}
  {:else if tok.type === "image"}
    {@const safeSrc = sanitizeLinkHref(tok.src)}
    {#if safeSrc}
      <img
        class="chat-md-img"
        src={safeSrc}
        alt={tok.alt || ""}
        title={tok.title || undefined}
        loading="lazy"
      />
    {/if}
  {/if}
{/each}
