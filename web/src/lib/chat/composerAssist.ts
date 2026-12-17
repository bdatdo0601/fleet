import { api } from '../api';
import { type JsonObject, toJsonValue } from '../decode';
import {
  actionPopoverFromExecuteResponse,
  actionPopoverFromPrepareResponse,
  type ComposerActionExecuteResponse,
  type ComposerActionPopoverState,
  type ComposerActionPrepareResponse,
  type ComposerActionUISurface,
  executeComposerAction,
  prepareComposerAction,
  type SubmitPhase,
  slotArgsFromFastPath,
} from './composerActionTypes';
import {
  applyAssistToPayload,
  type ComposerAssistResponse,
  type ComposerAssistScheduleInput,
  type ComposerAssistSendOverrides,
  type ComposerAssistSlotOverrides,
  type ComposerAssistState,
  type ComposerAssistTopicOverride,
  type ComposerDeliveryHint,
  type ComposerFastPathHint,
  type ComposerFastPathResult,
  type ComposerModelTierHint,
  type ComposerNudge,
  type ComposerOption,
  type ComposerSpawnPrefill,
  type ComposerTopicPrediction,
  decodeComposerAssistResponse,
  executeComposerFastPath,
  hasLikelySecretText,
  resolveEffectiveDeliveryMode,
} from './composerAssistTypes';

export {
  actionPopoverFromExecuteResponse,
  actionPopoverFromPrepareResponse,
  applyAssistToPayload,
  type ComposerActionExecuteResponse,
  type ComposerActionPopoverState,
  type ComposerActionPrepareResponse,
  type ComposerActionUISurface,
  type ComposerAssistResponse,
  type ComposerAssistScheduleInput,
  type ComposerAssistSendOverrides,
  type ComposerAssistSlotOverrides,
  type ComposerAssistState,
  type ComposerAssistTopicOverride,
  type ComposerDeliveryHint,
  type ComposerFastPathHint,
  type ComposerFastPathResult,
  type ComposerModelTierHint,
  type ComposerNudge,
  type ComposerOption,
  type ComposerSpawnPrefill,
  type ComposerTopicPrediction,
  decodeComposerAssistResponse,
  executeComposerAction,
  executeComposerFastPath,
  hasLikelySecretText,
  prepareComposerAction,
  resolveEffectiveDeliveryMode,
  type SubmitPhase,
  slotArgsFromFastPath,
};

export function createInitialAssistState() {
  const initial: ComposerAssistState = {
    loading: false,
    response: null,
    topicOverride: null,
    modelTierOverride: null,
    fastPathDismissed: false,
    slotOverrides: {},
  };

  return initial;
}

export function resolveEffectiveTopic(state: ComposerAssistState) {
  if (state.topicOverride) {
    return {
      mode: state.topicOverride.mode,
      topic_id: state.topicOverride.topicId,
      topic_slug: state.topicOverride.topicSlug,
      topic_title: state.topicOverride.topicTitle,
      briefing_digest_id: state.topicOverride.briefingDigestId,
      briefing_title: state.topicOverride.briefingTitle,
      confidence: 1,
      is_compound_split: state.topicOverride.mode === 'split',
      referenced_topic_ids: state.response?.topic?.referenced_topic_ids,
    } satisfies ComposerTopicPrediction;
  }

  return state.response?.topic ?? null;
}

export function resolveEffectiveFastPath(state: ComposerAssistState) {
  if (state.fastPathDismissed || !state.response?.fast_path) {
    return null;
  }

  const base = state.response.fast_path;
  const slots = state.slotOverrides;

  const merged: ComposerFastPathHint = {
    ...base,
    device: slots.device ?? base.device,
    repo_path: slots.repoPath ?? base.repo_path,
    peer_session_id: slots.peerSessionId ?? base.peer_session_id,
    peer_handle: slots.peerHandle ?? base.peer_handle,
  };

  if (merged.kind === 'spawn_session') {
    const dev = merged.device ? ` on ${merged.device}` : '';
    merged.label = `Spawn ${merged.harness || 'claude'}${dev}`;
  } else if (merged.kind === 'follow_up_peer' && merged.peer_handle) {
    merged.label = `Send to @${merged.peer_handle}`;
  }

  if (
    merged.kind === 'follow_up_peer' &&
    merged.peer_session_id &&
    (base.confidence ?? 0) >= 0.86
  ) {
    merged.auto_execute = true;
  }

  return merged;
}

function applyTopicToSendOverrides(
  out: ComposerAssistSendOverrides,
  effTopic: ComposerTopicPrediction | null
) {
  if (!effTopic) {
    return;
  }

  if (effTopic.mode === 'existing' && effTopic.topic_id) {
    out.topicId = effTopic.topic_id;
  } else if (effTopic.mode === 'new') {
    out.forceNewTopic = true;
  } else if (effTopic.mode === 'briefing' && effTopic.briefing_digest_id) {
    out.briefingDigestId = effTopic.briefing_digest_id;
  } else if (effTopic.mode === 'split') {
    out.splitCompound = true;
  }

  if (effTopic.referenced_topic_ids && effTopic.referenced_topic_ids.length > 0) {
    out.referencedTopicIds = effTopic.referenced_topic_ids;
  }
}

function applyTierToSendOverrides(
  out: ComposerAssistSendOverrides,
  tierHint: ComposerModelTierHint | undefined,
  overrideTier: 'balanced' | 'frontier' | null
) {
  if (!tierHint) {
    return;
  }

  out.precomputedFrontierProb = tierHint.frontier_prob;

  if (overrideTier === 'frontier' && tierHint.frontier_model) {
    out.modelOverride = tierHint.frontier_model;
  } else if (overrideTier === 'balanced' && tierHint.balanced_model) {
    out.modelOverride = tierHint.balanced_model;
  }
}

export function createComposerAssistController(opts: {
  debounceMs?: number;
  onStateChange: (next: ComposerAssistState) => void;
  onWarmLocation?: () => void;
}) {
  const debounceMs = opts.debounceMs ?? 350;
  let state: ComposerAssistState = createInitialAssistState();
  let timer: ReturnType<typeof setTimeout> | null = null;
  let abortCtrl: AbortController | null = null;
  let lastKey = '';
  let settledKey = '';
  let reqSeq = 0;

  const emit = () => {
    opts.onStateChange({
      loading: state.loading,
      response: state.response,
      topicOverride: state.topicOverride,
      modelTierOverride: state.modelTierOverride,
      fastPathDismissed: state.fastPathDismissed,
      slotOverrides: { ...state.slotOverrides },
    });
  };

  const clearTimerAndAbort = () => {
    if (timer) {
      clearTimeout(timer);
      timer = null;
    }

    abortCtrl?.abort();
    abortCtrl = null;
  };

  const schedule = (input: ComposerAssistScheduleInput) => {
    const trimmed = input.draft.trim();
    const disabled = input.isEventsFeed || trimmed.length < 6 || trimmed.startsWith('/');

    if (disabled) {
      clearTimerAndAbort();
      lastKey = '';
      settledKey = '';

      if (state.loading || state.response !== null) {
        state.loading = false;
        state.response = null;
        emit();
      }

      return;
    }

    const key = JSON.stringify([
      input.channel,
      trimmed,
      input.focusedTopicId,
      input.replyToId,
      input.pendingFileCount,
      input.hasActiveRun,
      input.canSteerActiveRun,
      input.selectedModel,
      input.sandboxMode,
      input.locationActive,
      input.hasVaultGrant,
    ]);

    if (key === lastKey) {
      return;
    }

    lastKey = key;
    settledKey = '';
    clearTimerAndAbort();
    state.loading = true;
    emit();

    const seq = ++reqSeq;
    timer = setTimeout(() => {
      timer = null;
      const ctrl = new AbortController();
      abortCtrl = ctrl;

      const body: JsonObject = {
        channel: input.channel,
        draft: trimmed,
        focused_topic_id: input.focusedTopicId,
        reply_to_id: input.replyToId,
        pending_file_count: input.pendingFileCount,
        pending_file_names: toJsonValue(input.pendingFileNames),
        has_active_run: input.hasActiveRun,
        can_steer_active_run: input.canSteerActiveRun,
        active_run_headline: input.activeRunHeadline,
        selected_model: input.selectedModel,
        sandbox_mode: input.sandboxMode,
        location_active: input.locationActive,
        has_vault_grant: input.hasVaultGrant,
      };

      void api('POST', '/v1/assistant/composer/assist', body, { signal: ctrl.signal })
        .then((raw) => {
          if (seq !== reqSeq || ctrl.signal.aborted) {
            return;
          }

          const decoded = decodeComposerAssistResponse(raw);
          settledKey = key;
          state.response = decoded.enabled ? decoded : null;
          state.loading = false;
          emit();

          const needsLoc = decoded.nudges.some(
            (n) => n.kind === 'needs_location' && (n.confidence ?? 0) >= 0.75
          );

          if (needsLoc) {
            opts.onWarmLocation?.();
          }
        })
        .catch(() => {
          if (seq === reqSeq && !ctrl.signal.aborted) {
            settledKey = '';
            state.response = null;
            state.loading = false;
            emit();
          }
        });
    }, debounceMs);
  };

  const isSettled = () =>
    !state.loading && settledKey !== '' && settledKey === lastKey && state.response !== null;

  const cancelPending = () => {
    const wasUnsettled = !isSettled();
    clearTimerAndAbort();
    reqSeq += 1;
    settledKey = '';
    let changed = false;

    if (state.loading) {
      state.loading = false;
      changed = true;
    }

    if (wasUnsettled && state.response !== null) {
      state.response = null;
      changed = true;
    }

    if (changed) {
      emit();
    }
  };

  const reset = () => {
    clearTimerAndAbort();
    lastKey = '';
    settledKey = '';
    reqSeq += 1;
    state = createInitialAssistState();
    emit();
  };

  const setTopicOverride = (override: ComposerAssistTopicOverride | null) => {
    state.topicOverride = override;
    emit();
  };

  const toggleModelTier = () => {
    const cur =
      state.modelTierOverride ?? state.response?.model_tier?.recommended_tier ?? 'balanced';

    state.modelTierOverride = cur === 'frontier' ? 'balanced' : 'frontier';
    emit();
  };

  const dismissFastPath = () => {
    state.fastPathDismissed = true;
    emit();
  };

  const applySlotOption = (kind: string, option: ComposerOption) => {
    if (kind === 'pick_device') {
      state.slotOverrides.device = option.value || undefined;
    } else if (kind === 'pick_repo') {
      state.slotOverrides.repoPath = option.value || undefined;
    } else if (kind === 'pick_peer') {
      state.slotOverrides.peerSessionId = option.value;
      state.slotOverrides.peerHandle = option.label;
    }

    emit();
  };

  const getSendOverrides = (focusedTopicId: string) => {
    const out: ComposerAssistSendOverrides = {};
    const effTopic = focusedTopicId ? null : resolveEffectiveTopic(state);
    applyTopicToSendOverrides(out, effTopic);
    applyTierToSendOverrides(out, state.response?.model_tier, state.modelTierOverride);

    const fp = isSettled() ? resolveEffectiveFastPath(state) : null;

    if (fp) {
      out.fastPath = fp;
    }

    if (state.response?.delivery?.mode === 'cancel_replace') {
      out.cancelBeforeSend = true;
    }

    return out;
  };

  return {
    schedule,
    reset,
    dispose: clearTimerAndAbort,
    isSettled,
    cancelPending,
    setTopicOverride,
    toggleModelTier,
    dismissFastPath,
    applySlotOption,
    getSendOverrides,
  };
}
