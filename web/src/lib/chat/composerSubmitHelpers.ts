import { type JsonObject, readErrorMessage } from '../decode';
import {
  actionPopoverFromPrepareResponse,
  type ComposerActionPopoverState,
  type ComposerAssistState,
  type ComposerFastPathHint,
  type createComposerAssistController,
  prepareComposerAction,
  resolveEffectiveDeliveryMode,
  resolveEffectiveFastPath,
  type SubmitPhase,
  slotArgsFromFastPath,
} from './composerAssist';
import type { ComposerDraftState } from './composerMedia';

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
    topic_id: opts.focusedTopicId || opts.draft.replyTarget?.topicId || '',
    focused_topic_id: opts.focusedTopicId,
    reply_to_id: opts.draft.replyTarget?.msgId || undefined,
    content: opts.draft.rawText,
    args: slotArgsFromFastPath(opts.fp),
    timezone: opts.timezone,
  });

  return actionPopoverFromPrepareResponse(res, opts.draft, opts.fp);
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
  const runFastPath = deps.getOnRunFastPath();

  if (runFastPath) {
    deps.setSubmitPhase('executing');
    await runFastPath(draft, resolvedFp);

    return;
  }

  deps.setSubmitPhase('sending');
  await deps.getOnSend()?.(stripFastPathOverride(draft));
}

async function runPopoverFormSubmit(
  deps: ComposerSubmitDeps,
  popover: ComposerActionPopoverState,
  submittedData: JsonObject
) {
  const executeForm = deps.getOnExecuteActionForm();

  if (!executeForm) {
    deps.setPopover(null);
    deps.setSubmitPhase('sending');
    await deps.getOnSend()?.(stripFastPathOverride(popover.draft));

    return;
  }

  const res = await executeForm(popover, submittedData);

  if (res.updatedPopover) {
    deps.setPopover(res.updatedPopover);
  } else if (res.close) {
    deps.setPopover(null);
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
