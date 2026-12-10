# Fleet Web UI Design & Engineering Guide

This guide defines the visual system, standard UI components, Svelte 5 conventions, and modularity guardrails for `web/`.

## 1. Design Tokens & Theming

All CSS tokens and base styles live in `web/src/app.css` via Tailwind CSS v4 (`@import 'tailwindcss'`, `@theme`, `@custom-variant`, `@layer base`, and `@layer components`).

- **Theme switching**: `:root` uses `color-scheme: light dark` and `light-dark()` with a **Snorlax (Light)** + **Dragapult (Dark)** palette. Manual overrides use `[data-theme='light']`, `[data-theme='dark']`, and `@custom-variant dark (&:where([data-theme='dark'], .dark) &);`.
- **Semantic surfaces**: `--bg`, `--surface`, `--surface-alt`, `--surface-glass`, `--code-bg`, `--bg-user`, `--border`, `--border-subtle`, `--border-strong`.
- **Text hierarchy**: `--text`, `--text-muted`, `--text-soft`.
- **Status roles**: `--accent` (`--accent-soft`, `--accent-text`, `--accent-fg`), `--ok-*`, `--warn-*`, `--danger-*`, `--info-*`.
- **Topic palette**: `[data-topic-tone='0'..'9']` sets `--topic-accent` and `--topic-text` deterministically per topic ID unless overridden.
- **Typography**: `--font-sans` for UI prose and `h2`–`h4`; `--font-mono` (`JetBrains Mono Variable` bundled via `@fontsource-variable/jetbrains-mono`) for `.fn-brand` (`> fleet()`), `.fn-heading` (`$ Title()` on `<h1>` page headers only, with optional `data-fn-args` live counts), code, IDs, IPs, counts, and timestamps.
- **Shared Component Scale (aligned with `big-boi`)**: `8px` radius on buttons/inputs/tabs (`.btn*`), `10px` on alerts (`.alert-*` / `AlertBanner`), `12px` on cards (`.ui-card` / `Card`), pill radius on badges (`.badge-*`), and unified semantic triplets (`ok`, `warn`, `danger`, `info`).
- **Z-index scale**: `--z-base` (`1`), `--z-sticky` (`25`), `--z-drawer` (`30`), `--z-popover` (`35`), `--z-floating` (`40`), `--z-modal` (`50`), `--z-toast` (`80`), `--z-skip` (`100`).

Do **not** reintroduce standalone stylesheet files or static inline `style="..."` attributes in Svelte templates. Use Tailwind v4 utility classes everywhere and reserve dynamic `style={...}` strictly for runtime measurements (such as widget iframe heights).

## 2. Responsive & Mobile Standards

- **Breakpoints**:
  - `max-sm:` (`< 640px`): compact header/composer controls, full-width modal sheets, icon-only secondary pills where appropriate.
  - `max-md:` (`< 768px`): persistent minimalistic left side rail (`SideNav`) on `>= 768px` collapses on `< 768px` to a top-left menu trigger (`ChatTopbar` / `MobileHeader`) opening the shared `NavDrawer`; admin tables transform into stacked `data-label` cards, primary header CTAs expand to full width, form controls maintain `min-h-[42px]` and `text-[16px]` to prevent iOS Safari auto-zoom.
  - `min-[1100px]:`: persistent right-hand chat drawer docking (`360px` wide).
- **Safe areas & virtual keyboard**:
  - Apply `env(safe-area-inset-top|right|bottom|left)` on fixed headers, sidebar/drawer, toast containers, and chat scrolling regions.
  - Chat view tracks `window.visualViewport` into `--vvh`, `--vvt`, and `html.kb-open`.
- **Touch targets & overflow**:
  - Interactive mobile controls (`SubTabs`, `FilterChips`, floating action buttons, modal buttons) must meet `>= 38px–40px` height on `< 768px`.
  - Apply `min-w-0` on flex/grid children that wrap or truncate text to avoid horizontal page overflow.
- **Streaming scroll stability (`web/src/lib/chat/scrollFollow.ts`)**:
  - Scrolling containers that host expanding content (such as `ChatMessageList`) MUST apply `[overflow-anchor:none]` and use `createChatScrollFollow`.
  - Upward user wheel/touch/scroll immediately disengages auto-follow and surfaces the floating `"Jump to latest"` button when scrolled away from the bottom.
  - Live SSE updates (`run.tool`, `run.delta`) call `followIfSticky()`, which re-checks stickiness after `tick()` and never interrupts a user reading history.

## 3. Standard Component Library

Reuse primitives before creating ad-hoc markup or bespoke button/card classes:

### Core UI Primitives (`web/src/components/ui/`)
| Component | Purpose | Key Props |
| --- | --- | --- |
| `Card.svelte` | Surface container (`div`, `article`, `section`) | `as`, `padding`, `className`, `children` |
| `AlertBanner.svelte` | Semantic alert/notice strip (`danger`, `warn`, `info`, `ok`) | `variant`, `role`, `actions`, `children` |
| `EmptyState.svelte` | Dashed empty/loading placeholder with optional actions | `title`, `description`, `actions`, `children` |
| `SubTabs.svelte` | Generic accessible horizontal tab bar (`role="tablist"`) | `tabs`, `active`, `ariaLabel`, `onSelect` |
| `FilterChips.svelte` | Generic pill filter group (`aria-pressed`) | `items`, `active`, `ariaLabel`, `onSelect` |
| `KeyValueList.svelte` | 2-column desktop / stacked mobile `<dl>` metadata grid | `items`, `className` |

### Shared Console Primitives (`web/src/components/`)
- `Section.svelte`: titled page section with optional subtitle and right-aligned action snippet.
- `Badge.svelte`: semantic status/tag pill (`neutral`, `info`, `ok`, `warn`, `danger`).
- `Field.svelte`: label, control `Snippet(id)`, and hint wrapper.
- `ModalHost.svelte`: accessible overlay dialog host driven by `appStore`.
- `CopyButton.svelte`, `SvgIcon.svelte`, `ViewToggle.svelte`, `KanbanBoard.svelte`, `DevicePoolPicker.svelte`, `TrackedPathsBox.svelte`, `UsageCard.svelte`.

### Shared Style Tokens (`web/src/lib/uiClasses.ts` & `web/src/app.css`)
- Use `web/src/lib/uiClasses.ts` constants (`TABLE_WRAP_CLS`, `TABLE_CLS`, `THEAD_CLS`, `TBODY_CLS`, `TABLE_TR_CLS`, `TABLE_TH_CLS`, `TABLE_TD_CLS`, `INPUT_CLS`, `SELECT_CLS`, `TEXTAREA_CLS`, `CODE_PRE_CLS`, etc.) rather than duplicating multi-line utility strings.
- Keep `@layer components` in `web/src/app.css` restricted to global multi-variant classes (`.btn*`, `.badge*`, `.chat-status-dot*`, `.topic-dot*`, `.fn-brand`, `.fn-heading`) and rendered markdown styles (`.chat-md*`, `.offscreen-copy`).

## 4. Svelte 5 & Security Standards

- **Runes only**: use `$state`, `$derived`, `$effect`, `$props`, and `$bindable()`. Legacy Svelte 4 syntax (`export let`, `$:`, `<slot>`, `createEventDispatcher`) is forbidden.
- **Composition**: use typed `Snippet` props instead of slots.
- **Reactivity hygiene**: compute derived values with `$derived` / `$derived.by`, not `$effect`. Reserve `$effect` strictly for DOM lifecycle, timers, and external subscriptions with cleanups.
- **Keyed loops**: always provide a stable key in `{#each items as item (key)}` when rendering components or interactive rows.
- **Strict CSP**: Vite builds static JS/CSS assets with zero inline `<script>` or `<style>`. Never use `innerHTML`, `eval`, or `new Function`, and keep GritQL rules (`no-native-dialogs`, `no-unsafe-json-parse-cast`, `no-await-import`, `no-inner-html`) clean.

## 5. Modularity, Linting & Testing Guardrails

- **File size limits**:
  - `web/tools/check-file-lines.mjs` caps every non-test file under `web/src/**/*.{ts,svelte}` at **`<= 600` raw lines**.
  - `web/.oxlintrc.json` enforces `eslint/max-lines` at **`<= 500` code lines** (blank lines and comments excluded; `*.test.ts` capped at `1200`).
- **Static checks (`make web-lint`)**: Biome (`biome check . --error-on-warnings`), Oxlint (`--type-aware`, `@interfere/landmines`, `anti-slop`), `node web/tools/check-file-lines.mjs`, `svelte-check`, and `tsc --noEmit`.
- **Integration tests (`make web-test`)**: prefer co-located MSW-backed Vitest integration tests (`web/src/**/*.test.ts`) exercising user workflows against mock HTTP/SSE boundaries over fragmented unit tests.
