import { type JsonObject, readErrorMessage } from '../decode';
import {
  actionPopoverFromExecuteResponse,
  actionPopoverFromPrepareResponse,
  type ComposerActionPopoverState,
  type ComposerAssistState,
  type ComposerFastPathHint,
  type createComposerAssistController,
  executeComposerAction,
  prepareComposerAction,
  resolveEffectiveDeliveryMode,
  resolveEffectiveFastPath,
  type SubmitPhase,
  slotArgsFromFastPath,
} from './composerAssist';
import type { ComposerDraftState } from './composerMedia';

export interface StandaloneActionResult {
  closePopover?: boolean;
  popover?: ComposerActionPopoverState;
  fallbackToChat?: boolean;
  fallbackDraft?: ComposerDraftState;
}

export function submitPhaseLabel(phase: SubmitPhase) {
  if (phase === 'preparing') {
    return 'Preparing…';
  }

  if (phase === 'executing') {
    return 'Running…';
  }

  return 'Sending…';
}

export function stripFastPathOverride(draft: ComposerDraftState) {
  return {
    ...draft,
    assist: draft.assist ? { ...draft.assist, fastPath: undefined } : undefined,
  } satisfies ComposerDraftState;
}

export async function prepareActionPopoverState(opts: {
  fp: ComposerFastPathHint;
  channel: string;
  focusedTopicId: string;
  draft: ComposerDraftState;
  timezone: string;
}) {
  const res = await prepareComposerAction({
    action_id: opts.fp.action_id || opts.fp.kind,
    channel: opts.channel,
    topic_id: opts.focusedTopicId || opts.draft.replyTarget?.topicId || opts.draft.assist?.topicId,
    focused_topic_id: opts.focusedTopicId,
    content: opts.draft.rawText,
    args: slotArgsFromFastPath(opts.fp),
    timezone: opts.timezone,
  });

  return actionPopoverFromPrepareResponse(res, opts.draft, opts.fp);
}

export async function executeStandaloneComposerAction(opts: {
  fp: ComposerFastPathHint;
  channel: string;
  focusedTopicId: string;
  draft: ComposerDraftState;
  timezone: string;
  clearAfterSend: (d: ComposerDraftState) => void;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
}) {
  const res = await executeComposerAction({
    action_id: opts.fp.action_id || opts.fp.kind,
    channel: opts.channel,
    topic_id: opts.focusedTopicId || opts.draft.replyTarget?.topicId || opts.draft.assist?.topicId,
    focused_topic_id: opts.focusedTopicId,
    force_new_topic: opts.draft.assist?.forceNewTopic,
    content: opts.draft.rawText,
    args: slotArgsFromFastPath(opts.fp),
    timezone: opts.timezone,
  });

  if (res.status === 'executed' && res.handled) {
    opts.clearAfterSend(opts.draft);

    if (res.summary) {
      opts.onToast(res.summary, 'ok');
    }

    return { closePopover: true } satisfies StandaloneActionResult;
  }

  if (res.status === 'needs_input' || res.status === 'needs_confirm') {
    const popover = actionPopoverFromExecuteResponse(res, opts.draft, opts.fp);

    if (popover) {
      return { popover } satisfies StandaloneActionResult;
    }
  }

  return {
    fallbackToChat: true,
    fallbackDraft: stripFastPathOverride(opts.draft),
  } satisfies StandaloneActionResult;
}

export async function submitStandalonePopoverForm(opts: {
  popover: ComposerActionPopoverState;
  submittedData: JsonObject;
  channel: string;
  focusedTopicId: string;
  timezone: string;
  clearAfterSend: (d: ComposerDraftState) => void;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
}) {
  const res = await executeComposerAction({
    action_id: opts.popover.actionId,
    channel: opts.channel,
    topic_id:
      opts.focusedTopicId ||
      opts.popover.draft.replyTarget?.topicId ||
      opts.popover.draft.assist?.topicId,
    focused_topic_id: opts.focusedTopicId,
    force_new_topic: opts.popover.draft.assist?.forceNewTopic,
    content: opts.popover.draft.rawText,
    args: { ...opts.popover.args, ...opts.submittedData },
    skip_extract: true,
    confirmed: true,
    timezone: opts.timezone,
  });

  if (res.status === 'executed' && res.handled) {
    opts.clearAfterSend(opts.popover.draft);

    if (res.summary) {
      opts.onToast(res.summary, 'ok');
    }

    return { closePopover: true } satisfies StandaloneActionResult;
  }

  if (res.status === 'needs_input' || res.status === 'needs_confirm') {
    const next = actionPopoverFromExecuteResponse(res, opts.popover.draft, opts.popover.fastPath);

    return (next ? { popover: next } : { closePopover: true }) satisfies StandaloneActionResult;
  }

  return {
    closePopover: true,
    fallbackToChat: true,
    fallbackDraft: stripFastPathOverride(opts.popover.draft),
  } satisfies StandaloneActionResult;
}

export interface ComposerSubmitDeps {
  getSubmitDisabled: () => boolean;
  getCanSteerActiveRun: () => boolean;
  getChannel: () => string;
  getFocusedTopicId: () => string;
  getTimezone: () => string;
  getDraftState: () => ComposerDraftState;
  getAssistState: () => ComposerAssistState;
  getPopover: () => ComposerActionPopoverState | null;
  setPopover: (next: ComposerActionPopoverState | null) => void;
  setSubmitPhase: (phase: SubmitPhase) => void;
  clearAfterSend: (expected?: ComposerDraftState) => void;
  closeMenus: () => void;
  assistCtrl: ReturnType<typeof createComposerAssistController>;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
  getOnSend: () => ((draft: ComposerDraftState) => Promise<void> | void) | undefined;
  getOnRunFastPath: () =>
    | ((draft: ComposerDraftState, fp: ComposerFastPathHint) => Promise<void> | void)
    | undefined;
  getOnExecuteActionForm: () =>
    | ((
        popover: ComposerActionPopoverState,
        data: JsonObject
      ) =>
        | Promise<{ close: boolean; updatedPopover?: ComposerActionPopoverState }>
        | { close: boolean; updatedPopover?: ComposerActionPopoverState })
    | undefined;
}

async function runFastPathDraft(
  deps: ComposerSubmitDeps,
  draft: ComposerDraftState,
  resolvedFp: ComposerFastPathHint
) {
  deps.setSubmitPhase('executing');
  const runFastPath = deps.getOnRunFastPath();

  if (runFastPath) {
    await runFastPath(draft, resolvedFp);

    return;
  }

  const outcome = await executeStandaloneComposerAction({
    fp: resolvedFp,
    channel: deps.getChannel(),
    focusedTopicId: deps.getFocusedTopicId(),
    draft,
    timezone: deps.getTimezone(),
    clearAfterSend: deps.clearAfterSend,
    onToast: deps.onToast,
  });

  if (outcome.popover) {
    deps.setPopover(outcome.popover);
  } else if (outcome.fallbackDraft) {
    deps.setSubmitPhase('sending');
    await deps.getOnSend()?.(outcome.fallbackDraft);
  }
}

async function runPopoverFormSubmit(
  deps: ComposerSubmitDeps,
  popover: ComposerActionPopoverState,
  submittedData: JsonObject
) {
  const executeForm = deps.getOnExecuteActionForm();

  if (executeForm) {
    const res = await executeForm(popover, submittedData);

    if (res.updatedPopover) {
      deps.setPopover(res.updatedPopover);
    } else if (res.close) {
      deps.setPopover(null);
    }

    return;
  }

  const outcome = await submitStandalonePopoverForm({
    popover,
    submittedData,
    channel: deps.getChannel(),
    focusedTopicId: deps.getFocusedTopicId(),
    timezone: deps.getTimezone(),
    clearAfterSend: deps.clearAfterSend,
    onToast: deps.onToast,
  });

  deps.setPopover(outcome.popover ?? null);

  if (outcome.fallbackDraft) {
    deps.setSubmitPhase('sending');
    await deps.getOnSend()?.(outcome.fallbackDraft);
  }
}

async function dispatchInnerSubmit(
  deps: ComposerSubmitDeps,
  deliveryMode: 'steer' | 'queue' | undefined,
  cancelBeforeSend: boolean,
  fp?: ComposerFastPathHint
) {
  const mode = resolveEffectiveDeliveryMode(
    deps.getCanSteerActiveRun(),
    deps.getAssistState().response?.delivery,
    deliveryMode
  );

  const assist = deps.assistCtrl.getSendOverrides(deps.getFocusedTopicId());

  if (deliveryMode) {
    assist.cancelBeforeSend = cancelBeforeSend;
  }

  if (!(fp || deps.assistCtrl.isSettled())) {
    deps.assistCtrl.cancelPending();
    deps.setSubmitPhase('sending');
    await deps.getOnSend()?.(
      stripFastPathOverride({ ...deps.getDraftState(), deliveryMode: mode, assist })
    );

    return;
  }

  const resolvedFp =
    fp ?? (!deliveryMode && assist.fastPath?.auto_execute ? assist.fastPath : undefined);

  if (fp) {
    assist.fastPath = fp;
  }

  const draft: ComposerDraftState = { ...deps.getDraftState(), deliveryMode: mode, assist };

  if (!resolvedFp) {
    deps.setSubmitPhase('sending');
    await deps.getOnSend()?.(draft);

    return;
  }

  await runFastPathDraft(deps, draft, resolvedFp);
}

export function createComposerSubmitController(deps: ComposerSubmitDeps) {
  let submitInFlight = false;

  const submitSend = async (
    deliveryMode?: 'steer' | 'queue',
    cancelBeforeSend = false,
    fp?: ComposerFastPathHint
  ) => {
    if (submitInFlight || deps.getSubmitDisabled()) {
      return;
    }

    submitInFlight = true;
    deps.closeMenus();
    deps.setPopover(null);

    try {
      await dispatchInnerSubmit(deps, deliveryMode, cancelBeforeSend, fp);
    } catch (err) {
      deps.onToast(readErrorMessage(err, 'Failed to send'), 'error');
    } finally {
      deps.setSubmitPhase('idle');
      submitInFlight = false;
    }
  };

  const openActionForm = async (fp: ComposerFastPathHint) => {
    if (submitInFlight || deps.getSubmitDisabled()) {
      return;
    }

    submitInFlight = true;
    deps.closeMenus();
    deps.setSubmitPhase('preparing');

    try {
      const assist = deps.assistCtrl.getSendOverrides(deps.getFocusedTopicId());
      assist.fastPath = fp;

      const mode = resolveEffectiveDeliveryMode(
        deps.getCanSteerActiveRun(),
        deps.getAssistState().response?.delivery
      );

      const draft: ComposerDraftState = { ...deps.getDraftState(), deliveryMode: mode, assist };

      const popover = await prepareActionPopoverState({
        fp,
        channel: deps.getChannel(),
        focusedTopicId: deps.getFocusedTopicId(),
        draft,
        timezone: deps.getTimezone(),
      });

      if (popover) {
        deps.setPopover(popover);
      } else {
        deps.onToast('No form available for this action', 'info');
      }
    } catch (err) {
      deps.onToast(readErrorMessage(err, 'Failed to load action form'), 'error');
    } finally {
      deps.setSubmitPhase('idle');
      submitInFlight = false;
    }
  };

  const submitActionPopover = async (submittedData: JsonObject) => {
    const popover = deps.getPopover();

    if (submitInFlight || !popover) {
      return;
    }

    submitInFlight = true;
    deps.setSubmitPhase('executing');

    try {
      await runPopoverFormSubmit(deps, popover, submittedData);
    } catch (err) {
      deps.onToast(readErrorMessage(err, 'Failed to run action'), 'error');
    } finally {
      deps.setSubmitPhase('idle');
      submitInFlight = false;
    }
  };

  const askAssistantFromPopover = async () => {
    const popover = deps.getPopover();

    if (submitInFlight || !popover) {
      return;
    }

    submitInFlight = true;
    deps.setPopover(null);
    deps.assistCtrl.dismissFastPath();
    deps.setSubmitPhase('sending');

    try {
      await deps.getOnSend()?.(stripFastPathOverride(popover.draft));
    } catch (err) {
      deps.onToast(readErrorMessage(err, 'Failed to send'), 'error');
    } finally {
      deps.setSubmitPhase('idle');
      submitInFlight = false;
    }
  };

  const handleTabAssist = () => {
    const fp = resolveEffectiveFastPath(deps.getAssistState());

    if (!fp || submitInFlight || deps.getSubmitDisabled()) {
      return false;
    }

    void submitSend(undefined, false, fp);

    return true;
  };

  return {
    submitSend,
    openActionForm,
    submitActionPopover,
    askAssistantFromPopover,
    handleTabAssist,
  };
}
