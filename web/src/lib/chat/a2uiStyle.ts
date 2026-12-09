import type { A2UIComponent } from './a2ui';

export const HEADING_TAGS = ['h1', 'h2', 'h3', 'h4', 'h5', 'h6'] as const;

export const A2UI_EMPTY_CLS =
  'px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center';

export const A2UI_INPUT_CLS =
  'w-full min-w-0 min-h-[38px] max-md:min-h-[42px] px-2.5 py-2 max-md:px-3 max-md:py-[9px] rounded-[8px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-surface text-text font-[inherit] text-[13.5px] max-md:text-[16px] transition-[border-color,box-shadow] duration-150 hover:border-border-strong focus:border-accent focus:shadow-[var(--focus-ring)] focus:outline-none';

export const A2UI_CHECKBOX_LABEL_CLS =
  "inline-flex items-center gap-2.5 min-h-[36px] max-md:min-h-[40px] py-[3px] pr-1.5 pl-0.5 rounded-[8px] text-[13.5px] max-md:text-[14px] cursor-pointer transition-colors duration-150 hover:bg-[color-mix(in_srgb,var(--surface)_60%,transparent)] [&_input[type='checkbox']]:w-[18px] [&_input[type='checkbox']]:h-[18px] max-md:[&_input[type='checkbox']]:w-5 max-md:[&_input[type='checkbox']]:h-5 [&_input[type='checkbox']]:flex-none [&_input[type='checkbox']]:accent-accent [&_input[type='checkbox']]:cursor-pointer";

export const A2UI_TABLE_CLS =
  'w-full border-collapse text-[13px] [&_th]:text-left [&_th]:px-3 [&_th]:py-[9px] [&_th]:border-b [&_th]:border-border-subtle [&_th]:align-middle [&_th]:min-w-[72px] [&_th]:text-[11.5px] [&_th]:font-semibold [&_th]:uppercase [&_th]:tracking-[0.03em] [&_th]:text-text-muted [&_th]:bg-surface-alt [&_th]:whitespace-nowrap [&_td]:text-left [&_td]:px-3 [&_td]:py-[9px] [&_td]:border-b [&_td]:border-border-subtle [&_td]:align-middle [&_td]:min-w-[72px] [&_td]:text-text [&_td]:wrap-break-word [&_td]:break-normal [&_td]:max-w-[320px] max-[480px]:[&_td]:max-w-[220px] [&_tbody_tr:last-child_td]:border-b-0 [&_tbody_tr:hover_td]:bg-[color-mix(in_srgb,var(--surface-alt)_55%,transparent)]';

export const A2UI_SLIDER_CLS =
  'appearance-none w-full min-h-[32px] max-md:min-h-[40px] bg-transparent accent-accent cursor-pointer focus-visible:outline-none [&::-webkit-slider-runnable-track]:h-1.5 [&::-webkit-slider-runnable-track]:rounded-full [&::-webkit-slider-runnable-track]:bg-border-subtle [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:w-[18px] [&::-webkit-slider-thumb]:h-[18px] [&::-webkit-slider-thumb]:-mt-1.5 [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:bg-accent [&::-webkit-slider-thumb]:border-2 [&::-webkit-slider-thumb]:border-surface [&::-webkit-slider-thumb]:shadow-btn [&::-webkit-slider-thumb]:transition-[transform,box-shadow] [&::-webkit-slider-thumb]:duration-100 focus-visible:[&::-webkit-slider-thumb]:shadow-[var(--focus-ring)] [&::-moz-range-track]:h-1.5 [&::-moz-range-track]:rounded-full [&::-moz-range-track]:bg-border-subtle [&::-moz-range-thumb]:w-[18px] [&::-moz-range-thumb]:h-[18px] [&::-moz-range-thumb]:rounded-full [&::-moz-range-thumb]:bg-accent [&::-moz-range-thumb]:border-2 [&::-moz-range-thumb]:border-surface [&::-moz-range-thumb]:shadow-btn';

export const A2UI_SURFACE_CARD_CLS =
  'mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words flex flex-col gap-3 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px] [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere';

export function tabButtonClassFor(selected: boolean) {
  return `appearance-none flex-none whitespace-nowrap min-h-[34px] max-md:min-h-[40px] border rounded-[7px] px-3 py-1.5 max-md:px-3.5 max-md:py-2 font-[inherit] text-[12.5px] max-md:text-[13px] cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
    selected
      ? 'bg-surface border-[color-mix(in_srgb,var(--accent)_40%,var(--border))] text-accent-text font-semibold shadow-btn'
      : 'border-transparent bg-transparent text-text-muted font-medium hover:text-text hover:bg-[color-mix(in_srgb,var(--surface)_55%,transparent)]'
  }`;
}

export function rowBaseClassFor(rowKind: string) {
  if (rowKind === 'metrics') {
    return 'grid grid-cols-[repeat(auto-fit,minmax(min(140px,100%),1fr))] max-sm:grid-cols-[repeat(auto-fit,minmax(min(130px,100%),1fr))] max-sm:gap-2 gap-2.5 items-stretch min-w-0 max-w-full';
  }

  if (rowKind === 'actions') {
    return 'flex flex-wrap items-center gap-2 pt-0.5 min-w-0 max-w-full max-[480px]:[&>.btn]:flex-auto';
  }

  return 'flex flex-wrap items-center gap-2.5 min-w-0 max-w-full';
}

export function headingTagFor(comp: A2UIComponent) {
  const rawLevel = Number(comp.level || 0);

  if (rawLevel >= 1 && rawLevel <= 6) {
    return HEADING_TAGS[Math.floor(rawLevel) - 1] ?? 'h2';
  }

  const v = (comp.variant || comp.usageHint || 'h2').toLowerCase();

  return HEADING_TAGS.find((tag) => tag === v) ?? 'h2';
}

export function textVariantClassFor(variant: string) {
  const base = 'leading-normal min-w-0 max-w-full wrap-anywhere';

  switch (variant) {
    case 'h1':
      return `${base} font-semibold text-text text-[17px] leading-[1.3] tracking-[-0.015em]`;
    case 'h2':
      return `${base} font-semibold text-text text-[15.5px] leading-[1.35] tracking-[-0.01em]`;
    case 'h3':
      return `${base} font-semibold text-text text-[14.5px] leading-[1.35]`;
    case 'h4':
    case 'h5':
      return `${base} font-semibold text-text text-[13.5px] leading-[1.4]`;
    case 'caption':
      return `${base} text-[12.5px] leading-[1.45] text-text-soft`;
    case 'body':
      return `${base} max-md:text-[14px] max-md:leading-[1.55]`;
    default:
      return base;
  }
}

export function headingClassFor(comp: A2UIComponent) {
  const rawLevel = Number(comp.level || 0);

  if (rawLevel >= 1 && rawLevel <= 5) {
    return textVariantClassFor(`h${Math.floor(rawLevel)}`);
  }

  const v = (comp.variant || comp.usageHint || 'h2').toLowerCase();

  return textVariantClassFor(v);
}

export function alignClassFor(align: string | undefined) {
  switch ((align || '').toLowerCase()) {
    case 'start':
      return 'items-start';
    case 'end':
      return 'items-end';
    case 'stretch':
      return 'items-stretch';
    default:
      return '';
  }
}

export function justifyClassFor(justify: string | undefined) {
  switch ((justify || '').toLowerCase()) {
    case 'between':
      return 'justify-between';
    case 'end':
      return 'justify-end';
    case 'center':
      return 'justify-center';
    default:
      return '';
  }
}

export function cardToneClassFor(tone: string, isSurfaceRoot: boolean) {
  switch (tone) {
    case 'ok':
      return 'border-l-[3.5px] border-l-ok bg-[color-mix(in_srgb,var(--ok-bg)_32%,var(--surface-alt))]';
    case 'warn':
      return 'border-l-[3.5px] border-l-warn bg-[color-mix(in_srgb,var(--warn-bg)_32%,var(--surface-alt))]';
    case 'danger':
      return 'border-l-[3.5px] border-l-danger bg-[color-mix(in_srgb,var(--danger-bg)_32%,var(--surface-alt))]';
    case 'info':
      return 'border-l-[3.5px] border-l-accent bg-[color-mix(in_srgb,var(--accent-soft)_32%,var(--surface-alt))]';
    default:
      return isSurfaceRoot ? '!p-0 !border-0 !rounded-none !bg-transparent' : '';
  }
}

export function metricToneClassFor(tone: string) {
  switch (tone) {
    case 'ok':
      return 'border-l-[3.5px] border-l-ok bg-[color-mix(in_srgb,var(--ok-bg)_34%,var(--surface-alt))]';
    case 'warn':
      return 'border-l-[3.5px] border-l-warn bg-[color-mix(in_srgb,var(--warn-bg)_34%,var(--surface-alt))]';
    case 'danger':
      return 'border-l-[3.5px] border-l-danger bg-[color-mix(in_srgb,var(--danger-bg)_34%,var(--surface-alt))]';
    case 'info':
      return 'border-l-[3.5px] border-l-accent bg-[color-mix(in_srgb,var(--accent-soft)_34%,var(--surface-alt))]';
    default:
      return '';
  }
}

export function gridClassFor(comp: A2UIComponent) {
  const cols = Number(comp.columns);

  if (Number.isFinite(cols) && cols > 0) {
    switch (Math.min(Math.max(Math.floor(cols), 1), 6)) {
      case 1:
        return 'grid grid-cols-1 gap-2.5';
      case 2:
        return 'grid grid-cols-2 gap-2.5';
      case 3:
        return 'grid grid-cols-3 gap-2.5';
      case 4:
        return 'grid grid-cols-4 gap-2.5';
      case 5:
        return 'grid grid-cols-5 gap-2.5';
      case 6:
        return 'grid grid-cols-6 gap-2.5';
    }
  }

  return 'grid grid-cols-[repeat(auto-fit,minmax(160px,1fr))] gap-2.5';
}
