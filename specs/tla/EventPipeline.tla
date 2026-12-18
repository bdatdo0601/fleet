--------------------------- MODULE EventPipeline ---------------------------
(***************************************************************************)
(* Unified Single-Path Event -> Digest -> Triage -> Split Briefing Protocol *)
(*                                                                         *)
(* Models:                                                                 *)
(*   1. Raw Events log (fleet.event.v1) with independent durable cursors:  *)
(*      - Plugin Consumer (pluginCursor)                                   *)
(*      - Event Router / Filter Stream (filterCursor)                      *)
(*   2. Poison-pill isolation via Dead Events (DLQ) after MaxAttempts so   *)
(*      a failing event advances the stalled consumer's cursor.            *)
(*   3. Single-path Event -> Digest ingestion (NO ingress noise/escalate   *)
(*      bypasses): non-audit events append to a collecting Digest packet,  *)
(*      updating monotonic trust (AND) and bounded settle_until.           *)
(*   4. Seal-on-Consume Triage over immutable sealed Digest packets:       *)
(*      - Packet states: collecting -> triaging -> deferred -> triaged     *)
(*      - Claiming seals the packet; concurrent events start a new packet. *)
(*      - Actions: noise | defer | create_or_update_briefing |             *)
(*        resolve_briefing | research_briefing | escalate_topic.           *)
(*   5. Split Briefing state (assistant_briefing_items + digest links)     *)
(*      mutated strictly by Triage, plus Targeted HITL over 4 EffectClasses*)
(*   6. Crash/restart recovery preserving cursors, packets, briefing,      *)
(*      inbox, DLQ, and Decision Trace.                                    *)
(*                                                                         *)
(* Knobs (all TRUE in current design; set FALSE in mutant configs):        *)
(*   GuardedCommit:        SealOnConsume (sealed packets never accept raw  *)
(*                         events; new events open a new collecting pkt)   *)
(*   StampTrustAtIngress:  Ingress stamps ev.trusted monotonically         *)
(*   BoundHolds:           Triage caps consecutive defers at MaxHolds      *)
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
    rawLog,                   \* Seq([id, trusted, audit, poison])
    pluginCursor,             \* 0..Len(rawLog)
    pluginAttempts,           \* 0..MaxAttempts
    filterCursor,             \* 0..Len(rawLog)
    filterAttempts,           \* 0..MaxAttempts
    packets,                  \* Seq([id, state, eventIDs, trusted, firstAt, settleUntil, deferUntil, deferCount, outcome])
    triagedEvents,            \* Set of eventIDs reviewed when sealing/triaging packets
    triagePC,                 \* "idle" | "llm" | "commit"
    snapPacketID,             \* 0..Len(packets)
    snapTrusted,              \* Trust captured on sealed packet
    snapEvents,               \* Event IDs captured on sealed packet
    snapAction,               \* Decision chosen in TriageDecide
    briefing,                 \* Split durable Briefing item state + linked digest IDs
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
    packets, triagedEvents, triagePC, snapPacketID, snapTrusted, snapEvents, snapAction,
    briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
    deadEvents, decisions, now, restarts
>>

PoisonModes == {"none", "plugin", "filter"}
PacketStates == {"collecting", "triaging", "deferred", "triaged"}
TriageOutcomes == {"none", "noise", "surfaced", "updated_briefing", "resolved_briefing", "escalated", "deferred"}
TriageActions == {"noise", "defer", "surface_or_update", "resolve_briefing", "escalate_or_research"}
BriefingStates == {"none", "active", "needs_input", "watching", "investigating", "resolved"}
EffectClasses == {"read_only", "internal_write", "external_effect", "host_privileged"}

NoBriefing == [
    present   |-> FALSE,
    state     |-> "none",
    digestIDs |-> {},
    trusted   |-> TRUE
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

CollectingPacketIdx ==
    IF \E i \in 1..Len(packets) : packets[i].state = "collecting"
    THEN CHOOSE i \in 1..Len(packets) : packets[i].state = "collecting"
    ELSE 0

MutableFallbackIdx ==
    IF CollectingPacketIdx > 0
    THEN CollectingPacketIdx
    ELSE IF ~GuardedCommit /\ \E i \in 1..Len(packets) : packets[i].state = "triaging"
         THEN CHOOSE i \in 1..Len(packets) : packets[i].state = "triaging"
         ELSE 0

TypeOK ==
    /\ Len(rawLog) \in 0..MaxEvents
    /\ pluginCursor \in 0..Len(rawLog)
    /\ pluginAttempts \in 0..MaxAttempts
    /\ filterCursor \in 0..Len(rawLog)
    /\ filterAttempts \in 0..MaxAttempts
    /\ Len(packets) <= MaxEvents
    /\ \A i \in 1..Len(packets) :
         /\ packets[i].id = i
         /\ packets[i].state \in PacketStates
         /\ packets[i].eventIDs \subseteq (1..MaxEvents)
         /\ packets[i].trusted \in BOOLEAN
         /\ packets[i].firstAt \in 0..MaxTime
         /\ packets[i].settleUntil \in 0..MaxTime
         /\ packets[i].deferUntil \in 0..MaxTime
         /\ packets[i].deferCount \in Nat
         /\ packets[i].outcome \in TriageOutcomes
    /\ triagedEvents \subseteq (1..MaxEvents)
    /\ triagePC \in {"idle", "llm", "commit"}
    /\ snapPacketID \in 0..Len(packets)
    /\ snapTrusted \in BOOLEAN
    /\ snapEvents \subseteq (1..MaxEvents)
    /\ snapAction \in TriageActions
    /\ briefing.present \in BOOLEAN
    /\ briefing.state \in BriefingStates
    /\ briefing.digestIDs \subseteq (1..Len(packets))
    /\ briefing.trusted \in BOOLEAN
    /\ now \in 0..MaxTime
    /\ restarts \in 0..MaxRestarts

Init ==
    /\ rawLog = <<>>
    /\ pluginCursor = 0
    /\ pluginAttempts = 0
    /\ filterCursor = 0
    /\ filterAttempts = 0
    /\ packets = <<>>
    /\ triagedEvents = {}
    /\ triagePC = "idle"
    /\ snapPacketID = 0
    /\ snapTrusted = TRUE
    /\ snapEvents = {}
    /\ snapAction = "noise"
    /\ briefing = NoBriefing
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
    /\ \E tr \in BOOLEAN, ps \in PoisonModes :
         rawLog' = Append(rawLog, [id |-> Len(rawLog) + 1, trusted |-> tr, audit |-> FALSE, poison |-> ps])
    /\ UNCHANGED <<
        pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        packets, triagedEvents, triagePC, snapPacketID, snapTrusted, snapEvents, snapAction,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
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
        packets, triagedEvents, triagePC, snapPacketID, snapTrusted, snapEvents, snapAction,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        decisions, now, restarts
       >>

(* 3. Single-path Event Router: stamps trust & appends into a collecting Digest packet (or opens a new one when sealed). *)
FilterStep ==
    /\ filterCursor < Len(rawLog)
    /\ LET ev == rawLog[filterCursor + 1]
           evTrusted == IF StampTrustAtIngress THEN ev.trusted ELSE TRUE
       IN
       IF ev.poison = "filter"
       THEN
         /\ IF filterAttempts + 1 < MaxAttempts
            THEN
              /\ filterAttempts' = filterAttempts + 1
              /\ UNCHANGED <<filterCursor, deadEvents, decisions, packets>>
            ELSE
              IF EnableDLQ
              THEN
                /\ filterCursor' = filterCursor + 1
                /\ filterAttempts' = 0
                /\ deadEvents' = deadEvents \cup {[consumer |-> "filter", eventID |-> ev.id]}
                /\ decisions' = AppendDecision({ev.id}, "consumer", "dlq", "dlq:max_attempts")
                /\ UNCHANGED packets
              ELSE
                /\ filterAttempts' = MaxAttempts
                /\ UNCHANGED <<filterCursor, deadEvents, decisions, packets>>
       ELSE
         /\ filterCursor' = filterCursor + 1
         /\ filterAttempts' = 0
         /\ UNCHANGED deadEvents
         /\ LET targetIdx == MutableFallbackIdx
                boundedSettle == Min(now + Debounce, MaxTime)
            IN
            IF targetIdx > 0
            THEN
              LET old == packets[targetIdx]
                  newSettle == Min(Min(now + Debounce, old.firstAt + MaxWait), MaxTime)
              IN
              /\ packets' = [packets EXCEPT ![targetIdx] = [old EXCEPT
                    !.eventIDs    = @ \cup {ev.id},
                    !.trusted     = @ /\ evTrusted,
                    !.settleUntil = newSettle]]
              /\ decisions' = AppendDecision({ev.id}, "digest", "coalesced", "system:digest_generator")
            ELSE
              LET newPkt == [
                    id          |-> Len(packets) + 1,
                    state       |-> "collecting",
                    eventIDs    |-> {ev.id},
                    trusted     |-> evTrusted,
                    firstAt     |-> now,
                    settleUntil |-> boundedSettle,
                    deferUntil  |-> 0,
                    deferCount  |-> 0,
                    outcome     |-> "none"
                  ]
              IN
              /\ packets' = Append(packets, newPkt)
              /\ decisions' = AppendDecision({ev.id}, "digest", "coalesced", "system:digest_generator")
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts,
        triagedEvents, triagePC, snapPacketID, snapTrusted, snapEvents, snapAction,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        now, restarts
       >>

(* 4. Triage Claim & Seal: atomically transitions one due packet into 'triaging'. *)
TriageStart ==
    /\ triagePC = "idle"
    /\ \E idx \in 1..Len(packets) :
         /\ \/ (packets[idx].state = "collecting" /\ now >= packets[idx].settleUntil)
            \/ (packets[idx].state = "deferred" /\ now >= packets[idx].deferUntil)
         /\ packets' = [packets EXCEPT ![idx] = [@ EXCEPT
               !.state       = "triaging",
               !.firstAt     = 0,
               !.settleUntil = 0,
               !.deferUntil  = 0]]
         /\ triagePC' = "llm"
         /\ snapPacketID' = idx
         /\ snapTrusted' = packets[idx].trusted
         /\ snapEvents' = packets[idx].eventIDs
         /\ triagedEvents' = triagedEvents \cup packets[idx].eventIDs
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts, snapAction,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, now, restarts
       >>

(* 5. Triage Decision: Stage 0 Rules or Stage 2 LLM chooses explicit action. *)
TriageDecide ==
    /\ triagePC = "llm"
    /\ snapPacketID \in 1..Len(packets)
    /\ LET pkt == packets[snapPacketID]
       IN
       \E act \in TriageActions :
         /\ (act = "defer") => (~BoundHolds \/ pkt.deferCount < MaxHolds)
         /\ (act = "resolve_briefing") => (briefing.present /\ briefing.state # "resolved")
         /\ snapAction' = act
    /\ triagePC' = "commit"
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        packets, triagedEvents, snapPacketID, snapTrusted, snapEvents,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, now, restarts
       >>

(* 6. Triage Commit: stamps Digest outcome and mutates Split Briefing & Inbox cleanly. *)
TriageCommit ==
    /\ triagePC = "commit"
    /\ snapPacketID \in 1..Len(packets)
    /\ triagePC' = "idle"
    /\ snapPacketID' = 0
    /\ snapTrusted' = TRUE
    /\ snapEvents' = {}
    /\ snapAction' = "noise"
    /\ LET pkt == packets[snapPacketID]
           nextBState ==
             CASE snapAction = "surface_or_update" -> "active"
               [] snapAction = "escalate_or_research" -> "investigating"
               [] snapAction = "resolve_briefing" -> "resolved"
               [] OTHER -> briefing.state
       IN
       /\ CASE snapAction = "defer" ->
            /\ packets' = [packets EXCEPT ![snapPacketID] = [@ EXCEPT
                  !.state      = "deferred",
                  !.outcome    = "deferred",
                  !.deferUntil = Min(now + 1, MaxTime),
                  !.deferCount = IF BoundHolds THEN @ + 1 ELSE @]]
            /\ decisions' = AppendDecision(pkt.eventIDs, "triage", "deferred", "triage:llm")
            /\ UNCHANGED <<briefing, inbox>>
          [] snapAction = "noise" ->
            /\ packets' = [packets EXCEPT ![snapPacketID] = [@ EXCEPT !.state = "triaged", !.deferCount = 0, !.outcome = "noise"]]
            /\ decisions' = AppendDecision(pkt.eventIDs, "triage", "noise", "triage:rule")
            /\ UNCHANGED <<briefing, inbox>>
          [] snapAction = "resolve_briefing" ->
            /\ packets' = [packets EXCEPT ![snapPacketID] = [@ EXCEPT !.state = "triaged", !.deferCount = 0, !.outcome = "resolved_briefing"]]
            /\ briefing' = [briefing EXCEPT
                  !.state     = "resolved",
                  !.digestIDs = @ \cup {snapPacketID},
                  !.trusted   = @ /\ snapTrusted]
            /\ decisions' = AppendDecision(pkt.eventIDs, "triage", "resolved_briefing", "triage:rule")
            /\ UNCHANGED inbox
          [] snapAction = "surface_or_update" ->
            /\ LET oc == IF briefing.present /\ briefing.state # "resolved" THEN "updated_briefing" ELSE "surfaced"
               IN
               /\ packets' = [packets EXCEPT ![snapPacketID] = [@ EXCEPT !.state = "triaged", !.deferCount = 0, !.outcome = oc]]
               /\ briefing' = [
                    present   |-> TRUE,
                    state     |-> nextBState,
                    digestIDs |-> briefing.digestIDs \cup {snapPacketID},
                    trusted   |-> IF briefing.present THEN (briefing.trusted /\ snapTrusted) ELSE snapTrusted
                  ]
               /\ decisions' = AppendDecision(pkt.eventIDs, "triage", oc, "triage:llm")
               /\ UNCHANGED inbox
          [] snapAction = "escalate_or_research" ->
            /\ packets' = [packets EXCEPT ![snapPacketID] = [@ EXCEPT !.state = "triaged", !.deferCount = 0, !.outcome = "escalated"]]
            /\ briefing' = [
                 present   |-> TRUE,
                 state     |-> "investigating",
                 digestIDs |-> briefing.digestIDs \cup {snapPacketID},
                 trusted   |-> IF briefing.present THEN (briefing.trusted /\ snapTrusted) ELSE snapTrusted
               ]
            /\ inbox' = EnqueueInbox(<<"escalate", snapPacketID>>, pkt.eventIDs, snapTrusted, "triage_escalate")
            /\ decisions' = AppendDecision(pkt.eventIDs, "triage", "escalated", "triage:llm")
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        triagedEvents,
        doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, now, restarts
       >>

(* 7. Assistant Inbox / Evidence Worker: targeted HITL over 4 Tool Effect Classes. *)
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
        packets, triagedEvents, triagePC, snapPacketID, snapTrusted, snapEvents, snapAction,
        briefing, inbox, deadEvents, now, restarts
       >>

(* 8. Clock tick when waiting for packet settleUntil or deferUntil. *)
Tick ==
    /\ now < MaxTime
    /\ \E i \in 1..Len(packets) :
         \/ (packets[i].state = "collecting" /\ now < packets[i].settleUntil)
         \/ (packets[i].state = "deferred" /\ now < packets[i].deferUntil)
    /\ now' = now + 1
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        packets, triagedEvents, triagePC, snapPacketID, snapTrusted, snapEvents, snapAction,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
        deadEvents, decisions, restarts
       >>

(* 9. Crash/Restart: volatile triagePC resets and reclaims stuck 'triaging' packets back to 'collecting'. *)
Restart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ triagePC' = "idle"
    /\ snapPacketID' = 0
    /\ snapTrusted' = TRUE
    /\ snapEvents' = {}
    /\ snapAction' = "noise"
    /\ packets' = [i \in 1..Len(packets) |->
         IF packets[i].state = "triaging"
         THEN [packets[i] EXCEPT !.state = "collecting", !.firstAt = now, !.settleUntil = now]
         ELSE packets[i]]
    /\ UNCHANGED <<
        rawLog, pluginCursor, pluginAttempts, filterCursor, filterAttempts,
        triagedEvents,
        briefing, inbox, doneKeys, hitlPausedKeys, deniedKeys, autonomousSideEffectKeys,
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

AllInboxEventIDs == UNION {inbox[i].eventIDs : i \in 1..Len(inbox)}
AllPacketEventIDs == UNION {packets[i].eventIDs : i \in 1..Len(packets)}
FilterDLQIDs == {d.eventID : d \in {x \in deadEvents : x.consumer = "filter"}}

(* Single-path guarantee: every consumed non-poison event is persisted in a Digest packet; poison pills enter DLQ. *)
NoSilentEventLoss ==
    \A eid \in 1..filterCursor :
        \/ eid \in AllPacketEventIDs
        \/ eid \in AllInboxEventIDs
        \/ eid \in FilterDLQIDs

(* One untrusted raw event keeps its Digest packet, split Briefing, and Inbox turn untrusted. *)
MonotonicTrustTaint ==
    /\ \A i \in 1..Len(packets) : (~SetAllTrusted(packets[i].eventIDs)) => ~packets[i].trusted
    /\ (briefing.present /\ \E did \in briefing.digestIDs : ~SetAllTrusted(packets[did].eventIDs)) => ~briefing.trusted
    /\ \A i \in 1..Len(inbox) : ~SetAllTrusted(inbox[i].eventIDs) => ~inbox[i].trusted

(* Untrusted turns never execute autonomous internal_write/external_effect/host_privileged actions. *)
NoAutonomousSideEffectWhenUntrusted ==
    \A k \in autonomousSideEffectKeys :
        \E i \in 1..Len(inbox) : inbox[i].key = k /\ SetAllTrusted(inbox[i].eventIDs)

(* Seal-on-consume guarantee: no triaged packet contains raw events not seen at seal time. *)
NoLostUpdateOnTriageCommit ==
    \A i \in 1..Len(packets) :
        packets[i].state = "triaged" => packets[i].eventIDs \subseteq triagedEvents

(* Split Briefing always traces back to at least one triaged Digest packet. *)
SplitBriefingLinked ==
    briefing.present =>
        /\ briefing.digestIDs # {}
        /\ \A did \in briefing.digestIDs : did \in 1..Len(packets) /\ packets[did].state \in {"triaging", "deferred", "triaged"}

(* Every consumed raw event has at least one decision trace entry. *)
DecisionTraceComplete ==
    \A eid \in 1..filterCursor :
        \E d \in decisions : d.eventID = eid

(* Liveness Properties *)

(* All emitted raw events eventually catch up, seal & finish Triage, and finish inbox/HITL. *)
EventuallyResolved ==
    <>[](
        /\ filterCursor = Len(rawLog)
        /\ \A i \in 1..Len(packets) : packets[i].state = "triaged"
        /\ \A i \in 1..Len(inbox) : inbox[i].key \in (doneKeys \cup hitlPausedKeys \cup deniedKeys)
    )

PluginConsumerIndependence ==
    <>[](pluginCursor = Len(rawLog))

NoHeadOfLinePoisonBlock ==
    <>[](pluginCursor = Len(rawLog) /\ filterCursor = Len(rawLog))

=============================================================================
