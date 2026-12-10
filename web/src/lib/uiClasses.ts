export const CARD_CLS =
  'bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3';

export const CARD_GRID_CLS = `${CARD_CLS} grid gap-3`;

export const SUBTAB_BAR_CLS =
  'flex gap-1.5 mb-3.5 border-b border-border pb-2 max-md:overflow-x-auto max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden max-md:pb-1';

const SUBTAB_BASE_CLS =
  'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-colors duration-150 max-md:flex-none max-md:whitespace-nowrap';

export function subtabCls(active: boolean) {
  return active
    ? `${SUBTAB_BASE_CLS} bg-accent-soft text-accent-text border-accent/28 font-semibold`
    : `${SUBTAB_BASE_CLS} border-transparent bg-transparent text-text-muted font-medium hover:bg-surface-alt hover:text-text`;
}

const CHIP_BASE_CLS =
  'px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150';

export function chipCls(active: boolean) {
  return active
    ? `${CHIP_BASE_CLS} bg-accent border-accent text-accent-fg shadow-btn`
    : `${CHIP_BASE_CLS} border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text`;
}

export const TABLE_WRAP_CLS =
  'w-full overflow-x-auto bg-surface border border-border-subtle rounded-[12px] shadow-card max-md:bg-transparent max-md:border-0 max-md:shadow-none max-md:overflow-x-visible';

export const TABLE_CLS = 'w-full border-collapse text-left text-[13px] max-md:block max-md:w-full';

export const THEAD_CLS = 'max-md:hidden';

export const TBODY_CLS = 'max-md:flex max-md:flex-col max-md:gap-2.5 max-md:w-full';

export const TABLE_TR_CLS =
  'max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5';

export const TABLE_TH_CLS =
  'px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap';

export const TABLE_TD_CLS =
  'px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5';

export const KV_GRID_CLS =
  'grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] gap-x-3.5 gap-y-1.5 text-[13px] m-0 max-md:grid-cols-1 max-md:gap-x-0 max-md:gap-y-0.5';

export const KV_DT_CLS =
  'text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]';

export const KV_DD_CLS = 'text-text min-w-0 wrap-anywhere break-words m-0';

export const INPUT_CLS =
  'px-2.5 py-[7px] rounded-[6px] border border-border-strong bg-surface text-text [font:inherit] text-[13px] min-w-0 max-md:min-h-[42px] max-md:text-[16px]';

export const SELECT_CLS =
  'px-2.5 py-[7px] rounded-[6px] border border-border-strong bg-surface text-text [font:inherit] text-[13px] min-w-0 max-md:min-h-[42px] max-md:text-[16px]';

export const TEXTAREA_CLS =
  'px-2.5 py-[7px] rounded-[6px] border border-border-strong bg-surface text-text [font:inherit] text-[13px] min-w-0 max-md:text-[16px]';

export const CODE_PRE_CLS =
  'm-0 font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap break-words max-h-[360px] overflow-auto';

export const EMPTY_BOX_CLS =
  'text-center py-6 px-3.5 border border-dashed border-border rounded-[12px] bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-xs';

export const ALERT_DANGER_CLS =
  'flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text';

export const ALERT_WARN_CLS =
  'flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-warn-bg text-warn-text';

export const ALERT_OK_CLS =
  'flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-ok-bg text-ok-text';

export const ALERT_INFO_CLS =
  'flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-info-bg text-info-text';
