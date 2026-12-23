---------------------- MODULE MemoryCompactionReceipts ----------------------
(***************************************************************************)
(* Unified Memory v3 & Two-Axis Receipt Safety Spec                        *)
(*                                                                         *)
(* Properties verified:                                                    *)
(* 1. Outcome x Cleanup monotonicity & EvidencePinned retention safety.    *)
(* 2. Compaction cut monotonicity (discarded candidates never move cut).   *)
(* 3. Observer -> Reflector watermark monotonicity (reflected <= observed).*)
(* 4. Incognito non-interference (no observation, extraction, or recall).  *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS MaxMsg, Topics

Outcomes == {"not_executed", "unknown", "returned"}
Cleanups == {"unconfirmed", "confirmed", "failed"}

OutcomeRank(o) ==
    CASE o = "not_executed" -> 1
      [] o = "unknown"      -> 2
      [] o = "returned"     -> 3

VARIABLES
    outcome, cleanup, evidencePinned, pruned,
    adoptedCut, candidateCut,
    observedCut, reflectedCut,
    incognito, extractedTopics, recalledTopics

vars == <<outcome, cleanup, evidencePinned, pruned,
          adoptedCut, candidateCut,
          observedCut, reflectedCut,
          incognito, extractedTopics, recalledTopics>>

TypeOK ==
    /\ outcome \in Outcomes
    /\ cleanup \in Cleanups
    /\ evidencePinned \in BOOLEAN
    /\ pruned \in BOOLEAN
    /\ adoptedCut \in 0..MaxMsg
    /\ candidateCut \in 0..MaxMsg
    /\ observedCut \in 0..MaxMsg
    /\ reflectedCut \in 0..MaxMsg
    /\ incognito \in [Topics -> BOOLEAN]
    /\ extractedTopics \subseteq Topics
    /\ recalledTopics \subseteq Topics

Init ==
    /\ outcome = "not_executed"
    /\ cleanup = "confirmed"
    /\ evidencePinned = FALSE
    /\ pruned = FALSE
    /\ adoptedCut = 0
    /\ candidateCut = 0
    /\ observedCut = 0
    /\ reflectedCut = 0
    /\ incognito \in [Topics -> BOOLEAN]
    /\ extractedTopics = {}
    /\ recalledTopics = {}

(* Cross into unsafe tool execution: outcome unknown, cleanup unconfirmed, pin evidence. *)
StepStartInFlight ==
    /\ ~pruned
    /\ outcome = "not_executed"
    /\ outcome' = "unknown"
    /\ cleanup' = "unconfirmed"
    /\ evidencePinned' = TRUE
    /\ UNCHANGED <<pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Normal return settles both axes and unpins evidence. *)
StepReturnConfirmed ==
    /\ outcome = "unknown"
    /\ outcome' = "returned"
    /\ cleanup' = "confirmed"
    /\ evidencePinned' = FALSE
    /\ UNCHANGED <<pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Observe external outcome while cleanup may still be unconfirmed or failed. *)
StepObserveOutcome ==
    /\ outcome = "unknown"
    /\ outcome' = "returned"
    /\ evidencePinned' = (cleanup # "confirmed")
    /\ UNCHANGED <<cleanup, pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Cleanup reconciler confirms cleanup; unpin only when outcome is resolved. *)
StepConfirmCleanup ==
    /\ cleanup \in {"unconfirmed", "failed"}
    /\ cleanup' = "confirmed"
    /\ evidencePinned' = (outcome = "unknown")
    /\ UNCHANGED <<outcome, pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Cleanup reconciler hits error and stays pinned. *)
StepFailCleanup ==
    /\ cleanup = "unconfirmed"
    /\ cleanup' = "failed"
    /\ evidencePinned' = TRUE
    /\ UNCHANGED <<outcome, pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Prune only allowed when unpinned, outcome settled, and cleanup confirmed. *)
PruneStep ==
    /\ ~pruned
    /\ ~evidencePinned
    /\ outcome # "unknown"
    /\ cleanup = "confirmed"
    /\ pruned' = TRUE
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Prepare compaction candidate strictly ahead of active adopted cut. *)
PrepareCandidate(m) ==
    /\ m > adoptedCut
    /\ m <= MaxMsg
    /\ candidateCut' = m
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, adoptedCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Adopt candidate monotonically advances cut. *)
AdoptCandidate ==
    /\ candidateCut > adoptedCut
    /\ adoptedCut' = candidateCut
    /\ candidateCut' = 0
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Discard candidate leaves adopted cut unchanged. *)
DiscardCandidate ==
    /\ candidateCut > 0
    /\ candidateCut' = 0
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, adoptedCut, observedCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Observer monotonically appends dated observations up to m. *)
ObserveTo(m) ==
    /\ m > observedCut
    /\ m <= MaxMsg
    /\ observedCut' = m
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, adoptedCut, candidateCut, reflectedCut, incognito, extractedTopics, recalledTopics>>

(* Reflector consolidates observations up to current observedCut (zero approval, never ahead of Observer). *)
ReflectTo(m) ==
    /\ m > reflectedCut
    /\ m <= observedCut
    /\ reflectedCut' = m
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, adoptedCut, candidateCut, observedCut, incognito, extractedTopics, recalledTopics>>

(* Queue memory observation/extraction only for non-incognito topics. *)
EnqueueExtraction(t) ==
    /\ ~incognito[t]
    /\ extractedTopics' = extractedTopics \cup {t}
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, recalledTopics>>

(* Cross-topic recall only returns non-incognito topics. *)
CrossTopicRecall(t) ==
    /\ ~incognito[t]
    /\ recalledTopics' = recalledTopics \cup {t}
    /\ UNCHANGED <<outcome, cleanup, evidencePinned, pruned, adoptedCut, candidateCut, observedCut, reflectedCut, incognito, extractedTopics>>

Next ==
    \/ StepStartInFlight
    \/ StepReturnConfirmed
    \/ StepObserveOutcome
    \/ StepConfirmCleanup
    \/ StepFailCleanup
    \/ PruneStep
    \/ \E m \in 1..MaxMsg : PrepareCandidate(m)
    \/ AdoptCandidate
    \/ DiscardCandidate
    \/ \E m \in 1..MaxMsg : ObserveTo(m)
    \/ \E m \in 1..MaxMsg : ReflectTo(m)
    \/ \E t \in Topics : EnqueueExtraction(t)
    \/ \E t \in Topics : CrossTopicRecall(t)
    \/ (pruned /\ adoptedCut = MaxMsg /\ candidateCut = 0 /\ reflectedCut = MaxMsg /\ UNCHANGED vars)

Spec == Init /\ [][Next]_vars

(* Invariants *)
EvidencePinnedSafety ==
    (outcome = "unknown" \/ cleanup # "confirmed") => evidencePinned

NeverPrunedWhilePinned ==
    pruned => (~evidencePinned /\ outcome # "unknown" /\ cleanup = "confirmed")

ReflectNeverAheadOfObserve ==
    reflectedCut <= observedCut

IncognitoNeverExtracted ==
    \A t \in extractedTopics : ~incognito[t]

IncognitoNeverRecalled ==
    \A t \in recalledTopics : ~incognito[t]

(* Action properties *)
OutcomeMonotonic ==
    [][OutcomeRank(outcome') >= OutcomeRank(outcome)]_vars

CompactionCutMonotonic ==
    [][adoptedCut' >= adoptedCut]_vars

ObserverWatermarkMonotonic ==
    [][observedCut' >= observedCut /\ reflectedCut' >= reflectedCut]_vars
=============================================================================
