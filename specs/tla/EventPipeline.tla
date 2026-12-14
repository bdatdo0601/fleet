--------------------------- MODULE EventPipeline ---------------------------
(***************************************************************************)
(* Simplified Fleet Event Filter Stream, Provenance, Targeted HITL & DLQ.  *)
(*                                                                         *)
(* Models:                                                                 *)
(*   1. Raw Events log (fleet.event.v1) with independent durable cursors:  *)
(*      - Plugin Consumer (pluginCursor)                                   *)
(*      - Event Filter Stream (filterCursor)                               *)
(*   2. Poison-pill isolation via Dead Events (DLQ) after MaxAttempts so   *)
(*      a failing event advances the stalled consumer's cursor.            *)
(*   3. Deterministic ingress routing into 3 outcomes:                     *)
(*      - noise (dropped with Decision Trace; no Digest row)               *)
(*      - digest (0-LLM coalescing + monotonic trust + EDF + rev bump)     *)
(*      - escalate (idempotent enqueue into Assistant Inbox)               *)
(*   4. Two-phase EDF Triage (Start -> LLM -> Commit) with revision CAS    *)
(*      and bounded holds (MaxHolds).                                      *)
(*   5. Targeted HITL Gate over 4 Tool Effect Classes:                     *)
(*      - read_only: autonomous even on untrusted turns                    *)
(*      - internal_write / external_effect: ask when untrusted             *)
(*      - host_privileged: deny on background/event turns                  *)
(*   6. Crash/restart recovery preserving cursors, digest, inbox, DLQ,     *)
(*      and Decision Trace.                                                *)
(*                                                                         *)
(* Knobs (all TRUE in current design; set FALSE in mutant configs):        *)
(*   GuardedCommit:        TriageCommit checks rev = snapRev (CAS)         *)
(*   StampTrustAtIngress:  Ingress stamps ev.trusted on ALL routes         *)
(*   BoundHolds:           Triage caps consecutive holds at MaxHolds       *)
(*   EnableDLQ:            Poison events move to deadEvents after retries  *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    MaxEvents,
    MaxRestarts,
    MaxHolds,
    MaxAttempts,
    MaxTime,
    Debounce,
    MaxWait,
    GuardedCommit,
    StampTrustAtIngress,
    BoundHolds,
    EnableDLQ

VARIABLES
    rawLog,                   \* Seq([id, trusted, route, poison])
    pluginCursor,             \* 0..Len(rawLog)
    pluginAttempts,           \* 0..MaxAttempts
    filterCursor,             \* 0..Len(rawLog)
    filterAttempts,           \* 0..MaxAttempts
    digest,                   \* Coalescing open/active digest slot
    triagePC,                 \* "idle" | "llm" | "commit"
    snapRev,                  \* Revision captured at TriageStart
    snapTrusted,              \* Trust captured at TriageStart
    snapEvents,               \* Event IDs captured at TriageStart
    snapAction,               \* Decision chosen in TriageDecide
    inbox,                    \* Seq([key, eventIDs, trusted, origin])
    doneKeys,                 \* Set of inbox keys finished autonomously
    hitlPausedKeys,           \* Set of inbox keys paused for HITL approval
    deniedKeys,               \* Set of inbox keys denied by HITL gate
    autonomousSideEffectKeys, \* Set of inbox keys that performed non-readonly writes
    deadEvents,               \* Set of [consumer, eventID]
    decisions,                \* Set of [eventID, stage, outcome, actor]
    now,                      \* Logical clock 0..MaxTime
    restarts                  \* Restart counter 0..MaxRestarts

vars == <<
    rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
    digest, triagePC, snapRev, snapTrusted, snapEvents, snapAction,
    inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
    deadEvents, decisions, now, restarts
>>

Routes == {"noise", "digest", "escalate"}
PoisonModes == {"none", "plugin", "filter"}
TriageActions == {"direct_notify", "investigate", "hold", "handled", "noise"}
DigestStatuses == {"none", "open", "notified", "investigating", "handled", "noise"}
EffectClasses == {"read_only", "internal_write", "external_effect", "host_privileged"}

NoDigest == [
    present         |-> FALSE,
    status          |-> "none",
    rev             |-> 0,
    reviewedRev     |-> 0,
    eventIDs        |-> {},
    trusted         |-> TRUE,
    firstUnreviewed |-> 0,
    settleUntil     |-> 0,
    holdUntil       |-> 0,
    holdCount       |-> 0
]

Min(a, b) == IF a < b THEN a ELSE b
Max(a, b) == IF a > b THEN a ELSE b

EventTrust(eid) == rawLog[eid].trusted

SetAllTrusted(eids) == \A eid \in eids : EventTrust(eid)

InboxKeys == {inbox[i].key : i \in 1..Len(inbox)}

AppendDecision(eids, stage, outcome, actor) ==
    decisions \cup {[eventID |-> eid, stage |-> stage, outcome |-> outcome, actor |-> actor] : eid \in eids}

EnqueueInbox(key, eids, trusted, origin) ==
    IF key \in InboxKeys
    THEN inbox
    ELSE Append(inbox, [key |-> key, eventIDs |-> eids, trusted |-> trusted, origin |-> origin])

TypeOK ==
    /\ Len(rawLog) \in 0..MaxEvents
    /\ pluginCursor \in 0..Len(rawLog)
    /\ pluginAttempts \in 0..MaxAttempts
    /\ filterCursor \in 0..Len(rawLog)
    /\ filterAttempts \in 0..MaxAttempts
    /\ digest.present \in BOOLEAN
    /\ digest.status \in DigestStatuses
    /\ digest.rev \in Nat
    /\ digest.reviewedRev \in Nat
    /\ digest.eventIDs \subseteq (1..MaxEvents)
    /\ digest.trusted \in BOOLEAN
    /\ digest.firstUnreviewed \in 0..MaxTime
    /\ digest.settleUntil \in 0..MaxTime
    /\ digest.holdUntil \in 0..MaxTime
    /\ digest.holdCount \in Nat
    /\ triagePC \in {"idle", "llm", "commit"}
    /\ snapRev \in Nat
    /\ snapTrusted \in BOOLEAN
    /\ snapEvents \subseteq (1..MaxEvents)
    /\ snapAction \in TriageActions
    /\ now \in 0..MaxTime
    /\ restarts \in 0..MaxRestarts

Init ==
    /\ rawLog = <<>>
    /\ pluginCursor = 0
    /\ pluginAttempts = 0
    /\ filterCursor = 0
    /\ filterAttempts = 0
    /\ digest = NoDigest
    /\ triagePC = "idle"
    /\ snapRev = 0
    /\ snapTrusted = TRUE
    /\ snapEvents = {}
    /\ snapAction = "handled"
    /\ inbox = <<>>
    /\ doneKeys = {}
    /\ hitlPausedKeys = {}
    /\ deniedKeys = {}
    /\ autonomousSideEffectKeys = {}
    /\ deadEvents = {}
    /\ decisions = {}
    /\ now = 0
    /\ restarts = 0

(* 1. Ingestion normalizes and persists a raw event into events.db. *)
EmitRawEvent ==
    /\ Len(rawLog) < MaxEvents
    /\ \E tr \in BOOLEAN, rt \in Routes, ps \in PoisonModes :
         rawLog' = Append(rawLog, [id |-> Len(rawLog) + 1, trusted |-> tr, route |-> rt, poison |-> ps])
    /\ UNCHANGED <<
        pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        digest, triagePC, snapRev, snapTrusted, snapEvents, snapAction,
        inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, now, restarts
       >>

(* 2. Plugin Consumer advances independently; poison pills route to DLQ. *)
PluginConsume ==
    /\ pluginCursor < Len(rawLog)
    /\ LET ev == rawLog[pluginCursor + 1]
       IN
       IF ev.poison = "plugin"
       THEN
         IF pluginAttempts + 1 < MaxAttempts
         THEN
           /\ pluginAttempts' = pluginAttempts + 1
           /\ UNCHANGED <<pluginCursor, deadEvents>>
         ELSE
           IF EnableDLQ
           THEN
             /\ pluginCursor' = pluginCursor + 1
             /\ pluginAttempts' = 0
             /\ deadEvents' = deadEvents \cup {[consumer |-> "plugin", eventID |-> ev.id]}
           ELSE
             /\ pluginAttempts' = MaxAttempts
             /\ UNCHANGED <<pluginCursor, deadEvents>>
       ELSE
         /\ pluginCursor' = pluginCursor + 1
         /\ pluginAttempts' = 0
         /\ UNCHANGED deadEvents
    /\ UNCHANGED <<
        rawLog, filterCursor, filterAttempts,
        digest, triagePC, snapRev, snapTrusted, snapEvents, snapAction,
        inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        decisions, now, restarts
       >>

(* 3. Event Filter Stream consumes raw events via durable filterCursor. *)
FilterStep ==
    /\ filterCursor < Len(rawLog)
    /\ LET ev == rawLog[filterCursor + 1]
           evTrusted == IF StampTrustAtIngress \/ ev.route = "digest"
                        THEN ev.trusted
                        ELSE TRUE
       IN
       IF ev.poison = "filter"
       THEN
         /\ IF filterAttempts + 1 < MaxAttempts
            THEN
              /\ filterAttempts' = filterAttempts + 1
              /\ UNCHANGED <<filterCursor, deadEvents, decisions, digest, inbox>>
            ELSE
              IF EnableDLQ
              THEN
                /\ filterCursor' = filterCursor + 1
                /\ filterAttempts' = 0
                /\ deadEvents' = deadEvents \cup {[consumer |-> "filter", eventID |-> ev.id]}
                /\ decisions' = AppendDecision({ev.id}, "consumer", "dlq", "dlq:max_attempts")
                /\ UNCHANGED <<digest, inbox>>
              ELSE
                /\ filterAttempts' = MaxAttempts
                /\ UNCHANGED <<filterCursor, deadEvents, decisions, digest, inbox>>
       ELSE
         /\ filterCursor' = filterCursor + 1
         /\ filterAttempts' = 0
         /\ UNCHANGED deadEvents
         /\ CASE ev.route = "noise" ->
              /\ decisions' = AppendDecision({ev.id}, "ingress", "noise", "rule:ingress")
              /\ UNCHANGED <<digest, inbox>>
            [] ev.route = "escalate" ->
              /\ inbox' = EnqueueInbox(<<"ingress", ev.id>>, {ev.id}, evTrusted, "ingress_escalate")
              /\ decisions' = AppendDecision({ev.id}, "ingress", "escalate", "rule:ingress")
              /\ UNCHANGED digest
            [] ev.route = "digest" ->
              /\ LET isNewDigest == ~digest.present \/ digest.status # "open"
                     firstAt == IF isNewDigest THEN now ELSE digest.firstUnreviewed
                     rawSettle == Min(now + Debounce, firstAt + MaxWait)
                     boundedSettle == Min(rawSettle, MaxTime)
                     newIDs == IF isNewDigest THEN {ev.id} ELSE digest.eventIDs \cup {ev.id}
                     newTrusted == IF isNewDigest THEN evTrusted ELSE (digest.trusted /\ evTrusted)
                 IN
                 /\ digest' = [
                      present         |-> TRUE,
                      status          |-> "open",
                      rev             |-> digest.rev + 1,
                      reviewedRev     |-> digest.reviewedRev,
                      eventIDs        |-> newIDs,
                      trusted         |-> newTrusted,
                      firstUnreviewed |-> firstAt,
                      settleUntil     |-> boundedSettle,
                      holdUntil       |-> 0,
                      holdCount       |-> IF isNewDigest THEN 0 ELSE digest.holdCount
                    ]
                 /\ decisions' = AppendDecision({ev.id}, "ingress", "digest", "digest_gen")
                 /\ UNCHANGED inbox
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts,
        triagePC, snapRev, snapTrusted, snapEvents, snapAction,
        doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        now, restarts
       >>

(* 4. EDF Triage Start: inspects settled open cards or expired holds. *)
TriageStart ==
    /\ triagePC = "idle"
    /\ digest.present
    /\ digest.status = "open"
    /\ \/ (digest.rev > digest.reviewedRev /\ now >= digest.settleUntil /\ now >= digest.holdUntil)
       \/ (digest.holdUntil > 0 /\ now >= digest.holdUntil)
    /\ triagePC' = "llm"
    /\ snapRev' = digest.rev
    /\ snapTrusted' = digest.trusted
    /\ snapEvents' = digest.eventIDs
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        digest, snapAction,
        inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, now, restarts
       >>

(* 5. Triage LLM chooses a disposition (holds bounded by MaxHolds when enabled). *)
TriageDecide ==
    /\ triagePC = "llm"
    /\ \E act \in TriageActions :
         /\ (act = "hold") => (~BoundHolds \/ digest.holdCount < MaxHolds)
         /\ snapAction' = act
    /\ triagePC' = "commit"
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        digest, snapRev, snapTrusted, snapEvents,
        inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, now, restarts
       >>

(* 6. Triage Commit: revision CAS prevents closing over concurrent coalesced events. *)
TriageCommit ==
    /\ triagePC = "commit"
    /\ triagePC' = "idle"
    /\ IF GuardedCommit /\ digest.rev # snapRev
       THEN
         /\ digest' = [digest EXCEPT !.reviewedRev = Max(@, snapRev)]
         /\ decisions' = AppendDecision(snapEvents, "triage", "stale_rearm", "triage:cas")
         /\ UNCHANGED inbox
       ELSE
         /\ CASE snapAction = "hold" ->
              /\ digest' = [digest EXCEPT
                    !.status = "open",
                    !.reviewedRev = IF BoundHolds THEN snapRev ELSE @,
                    !.holdUntil = Min(now + 1, MaxTime),
                    !.holdCount = IF BoundHolds THEN @ + 1 ELSE @]
              /\ decisions' = AppendDecision(snapEvents, "triage", "hold", "triage:llm")
              /\ UNCHANGED inbox
            [] snapAction = "investigate" ->
              /\ digest' = [digest EXCEPT !.status = "investigating", !.reviewedRev = snapRev, !.holdUntil = 0]
              /\ inbox' = EnqueueInbox(<<"triage", snapRev>>, snapEvents, snapTrusted, "triage_investigate")
              /\ decisions' = AppendDecision(snapEvents, "triage", "investigate", "triage:llm")
            [] snapAction = "direct_notify" ->
              /\ digest' = [digest EXCEPT !.status = "notified", !.reviewedRev = snapRev, !.holdUntil = 0]
              /\ decisions' = AppendDecision(snapEvents, "triage", "direct_notify", "triage:llm")
              /\ UNCHANGED inbox
            [] snapAction \in {"handled", "noise"} ->
              /\ digest' = [digest EXCEPT !.status = snapAction, !.reviewedRev = snapRev, !.holdUntil = 0]
              /\ decisions' = AppendDecision(snapEvents, "triage", snapAction, "triage:llm")
              /\ UNCHANGED inbox
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        snapRev, snapTrusted, snapEvents, snapAction,
        doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, now, restarts
       >>

(* 7. Assistant Inbox Worker: targeted HITL over 4 Tool Effect Classes. *)
AssistantRun ==
    /\ \E i \in 1..Len(inbox) :
         LET turn == inbox[i]
             k == turn.key
         IN
         /\ k \notin (doneKeys \cup hitlPausedKeys \cup deniedKeys)
         /\ \E eff \in EffectClasses :
              CASE eff = "read_only" ->
                /\ doneKeys' = doneKeys \cup {k}
                /\ decisions' = AppendDecision(turn.eventIDs, "assistant", "completed", "assistant:read_only")
                /\ UNCHANGED <<hitlPausedKeys, deniedKeys, autonomousSideEffectKeys>>
              [] eff \in {"internal_write", "external_effect"} ->
                IF ~turn.trusted
                THEN
                  /\ hitlPausedKeys' = hitlPausedKeys \cup {k}
                  /\ decisions' = AppendDecision(turn.eventIDs, "hitl", "hitl_ask", "policy:" \o eff)
                  /\ UNCHANGED <<doneKeys, deniedKeys, autonomousSideEffectKeys>>
                ELSE
                  /\ doneKeys' = doneKeys \cup {k}
                  /\ autonomousSideEffectKeys' = autonomousSideEffectKeys \cup {k}
                  /\ decisions' = AppendDecision(turn.eventIDs, "assistant", "completed", "assistant:" \o eff)
                  /\ UNCHANGED <<hitlPausedKeys, deniedKeys>>
              [] eff = "host_privileged" ->
                /\ deniedKeys' = deniedKeys \cup {k}
                /\ decisions' = AppendDecision(turn.eventIDs, "hitl", "hitl_deny", "policy:direct_chat_only")
                /\ UNCHANGED <<doneKeys, hitlPausedKeys, autonomousSideEffectKeys>>
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        digest, triagePC, snapRev, snapTrusted, snapEvents, snapAction,
        inbox, deadEvents, now, restarts
       >>

(* 8. Clock tick when waiting for EDF settleUntil or holdUntil. *)
Tick ==
    /\ now < MaxTime
    /\ digest.present
    /\ digest.status = "open"
    /\ (now < digest.settleUntil \/ now < digest.holdUntil)
    /\ now' = now + 1
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        digest, triagePC, snapRev, snapTrusted, snapEvents, snapAction,
        inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, restarts
       >>

(* 9. Crash/Restart: volatile triagePC resets; durable cursor/digest/inbox/DLQ survive. *)
Restart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ triagePC' = "idle"
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        digest, snapRev, snapTrusted, snapEvents, snapAction,
        inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, now
       >>

Next ==
    \/ EmitRawEvent
    \/ PluginConsume
    \/ FilterStep
    \/ TriageStart
    \/ TriageDecide
    \/ TriageCommit
    \/ AssistantRun
    \/ Tick
    \/ Restart

Fairness ==
    /\ WF_vars(PluginConsume)
    /\ WF_vars(FilterStep)
    /\ WF_vars(TriageStart)
    /\ WF_vars(TriageDecide)
    /\ WF_vars(TriageCommit)
    /\ WF_vars(AssistantRun)
    /\ WF_vars(Tick)

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
(* Safety Properties *)

AllInboxEventIDs     == UNION {inbox[i].eventIDs : i \in 1..Len(inbox)}
NoiseEventIDs        == {d.eventID : d \in {x \in decisions : x.stage = "ingress" /\ x.outcome = "noise"}}
TriagedEventIDs      == {d.eventID : d \in {x \in decisions : x.stage = "triage" /\ x.outcome \in {"direct_notify", "investigate", "handled", "noise"}}}
FilterDLQIDs         == {d.eventID : d \in {x \in deadEvents : x.consumer = "filter"}}
DigestEventIDs       == IF digest.present THEN digest.eventIDs ELSE {}

(* Every consumed raw event is tracked in noise trace, active digest, triaged digest, inbox, or DLQ. *)
NoSilentEventLoss ==
    \A eid \in 1..filterCursor :
        \/ eid \in NoiseEventIDs
        \/ eid \in DigestEventIDs
        \/ eid \in TriagedEventIDs
        \/ eid \in AllInboxEventIDs
        \/ eid \in FilterDLQIDs

(* One untrusted raw event keeps its digest and inbox turn untrusted. *)
MonotonicTrustTaint ==
    /\ (digest.present /\ ~SetAllTrusted(digest.eventIDs)) => ~digest.trusted
    /\ \A i \in 1..Len(inbox) : ~SetAllTrusted(inbox[i].eventIDs) => ~inbox[i].trusted

(* Untrusted turns never execute autonomous internal_write/external_effect/host_privileged actions. *)
NoAutonomousSideEffectWhenUntrusted ==
    \A k \in autonomousSideEffectKeys :
        \E i \in 1..Len(inbox) : inbox[i].key = k /\ SetAllTrusted(inbox[i].eventIDs)

(* Concurrent events coalesced mid-triage cannot be closed without review. *)
NoLostUpdateOnTriageCommit ==
    (triagePC = "idle" /\ digest.present /\ digest.status \in {"notified", "investigating", "handled", "noise"})
        => digest.reviewedRev = digest.rev

(* Every consumed raw event has at least one decision trace entry. *)
DecisionTraceComplete ==
    \A eid \in 1..filterCursor :
        \E d \in decisions : d.eventID = eid

(* Liveness Properties *)

(* All emitted raw events eventually catch up, settle, resolve digest, and finish inbox/HITL. *)
EventuallyResolved ==
    <>[](
        /\ filterCursor = Len(rawLog)
        /\ (~digest.present \/ digest.status # "open")
        /\ \A i \in 1..Len(inbox) : inbox[i].key \in (doneKeys \cup hitlPausedKeys \cup deniedKeys)
    )

(* Plugin raw event consumption never gets starved by the filter/triage stream or poison pills. *)
PluginConsumerIndependence ==
    <>[](pluginCursor = Len(rawLog))

(* Poison pills in one consumer never permanently stall either consumer cursor. *)
NoHeadOfLinePoisonBlock ==
    <>[](pluginCursor = Len(rawLog) /\ filterCursor = Len(rawLog))

=============================================================================
