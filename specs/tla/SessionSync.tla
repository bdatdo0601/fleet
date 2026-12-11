---------------------------- MODULE SessionSync ----------------------------
(***************************************************************************)
(* One agent session, from harness lifecycle hooks, through the fleet node *)
(* daemon, over the node WebSocket, into the hub session row.              *)
(*                                                                         *)
(* Code mapped (current code):                                             *)
(*   ProcessHook ............ internal/node/daemon.go (ProcessHook)        *)
(*     phase 1: lock, beginHookUpdate, bump hookSeq only on emitting hooks,*)
(*              unlock, then git/digest work (fast-path returns early)     *)
(*     phase 2: relock, verify cur.hookSeq == mySeq, toSnapshot,           *)
(*              enqueueHookEventLocked, unlock                             *)
(*   reconcileOne ........... internal/node/reconciler.go (reconcileOne)   *)
(*   closeTrackedSession .... internal/node/reconciler.go                  *)
(*   ordered outbox ......... internal/node/outbox.go                      *)
(*     dropped while offline; each connection starts with a full snapshot  *)
(*   heartbeat touch ........ internal/node/daemon.go (sendHeartbeat)      *)
(*     hub: TouchDeviceSessions refreshes updated_at of listed live rows   *)
(*   hub frame loop (FIFO) .. internal/server/node_ws.go                   *)
(*   hub upsert + guard ..... internal/agents/sessions.go (upsertSnapshotLocked) *)
(*     snapshots never reopen a closed row, except one closed by the sweep *)
(*   full-sync close ........ internal/agents/sessions.go (ApplyNodeSnapshot) *)
(*   stale sweep ............ internal/agents/sessions.go (SweepStaleSessions) *)
(*                                                                         *)
(* Every node "event" frame has a non-empty EventKind, so the hub applies  *)
(* it even to a closed row. Only "snapshot" frames hit the closed guard.   *)
(*                                                                         *)
(* Knobs. TRUE = current code; FALSE = pre-fix code at 66d6d1d.            *)
(*   SendUnderLock: frames are enqueued in the critical section that       *)
(*                  builds them (pre-fix: sendFrame after d.mu.Unlock()).  *)
(*   Heartbeat:     the node sends a touch frame for its tracked sessions  *)
(*                  faster than the hub TTL (pre-fix: no refresh).         *)
(*   StaleReopen:   a snapshot reopens a row closed by the stale sweep     *)
(*                  (pre-fix: the closed guard blocks every snapshot).     *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    Procs,            \* concurrent ProcessHook goroutines (UDS HTTP handlers)
    MaxHooks,         \* bound on lifecycle hooks the harness emits
    MaxRecPushes,     \* bound on reconcile artifact/diff pushes
    MaxDisconnects,   \* bound on node WS disconnects
    EnableClose,      \* SessionEnd / process exit can close the session
    EnableSweep,      \* hub runs SweepStaleSessions and time can pass the TTL
    SendUnderLock, Heartbeat, StaleReopen

HookStates == {"working", "waiting_permission", "waiting_question", "idle"}
Waiting    == {"waiting_permission", "waiting_question"}
HubStates  == HookStates \cup {"closed", "none"}
NodeStates == HookStates \cup {"none"}
Msg        == [t : {"event", "snapshot", "touch"}, st : HookStates \cup {"closed", "none"}]

VARIABLES
    nodeTracked,  \* d.sessions[rawID] exists
    nodeState,    \* ts.state
    nodeHookSeq,  \* ts.hookSeq (bumped only on non-fast-path, non-suppressed hooks)
    pc,           \* per hook goroutine: "free" | "build" | "send"
    hookSt,       \* state carried by the hook envelope
    hookExists,   \* `exists` captured in phase 1
    hookPrev,     \* `prevState` captured in phase 1
    hookSeq,      \* phase.mySeq captured in phase 1
    hookSuppressed, \* suppressWaiting captured in phase 1
    snapSt,       \* state inside the snapshot built in phase 2 (pre-fix only)
    recPc, recSnap, recLeft,
    closePc,      \* "free" | "send" | "done"
    ended,        \* SessionEnd (or process exit) happened
    hooksLeft, disconnects,
    online,       \* node has a live WS connection
    chan,         \* frames in flight on the WS, FIFO
    hubState,     \* sessions.state on the hub ("none" = no row)
    hubFresh,     \* updated_at is within the TTL
    staleClosed,  \* the hub row was closed by the stale sweep
    hubSawClose   \* the hub applied the node's own "closed" event

hookVars == <<pc, hookSt, hookExists, hookPrev, hookSeq, hookSuppressed, snapSt, hooksLeft>>
recVars  == <<recPc, recSnap, recLeft>>
nodeVars == <<nodeTracked, nodeState, nodeHookSeq, closePc, ended>>
netVars  == <<disconnects, online, chan>>
hubVars  == <<hubState, hubFresh, staleClosed, hubSawClose>>
vars     == <<hookVars, recVars, nodeVars, netVars, hubVars>>

TypeOK ==
    /\ nodeTracked \in BOOLEAN
    /\ nodeState \in NodeStates
    /\ nodeHookSeq \in Nat
    /\ pc \in [Procs -> {"free", "build", "send"}]
    /\ hookSt \in [Procs -> HookStates]
    /\ hookExists \in [Procs -> BOOLEAN]
    /\ hookPrev \in [Procs -> NodeStates]
    /\ hookSeq \in [Procs -> Nat]
    /\ hookSuppressed \in [Procs -> BOOLEAN]
    /\ snapSt \in [Procs -> NodeStates]
    /\ recPc \in {"free", "send"} /\ recSnap \in NodeStates
    /\ closePc \in {"free", "send", "done"}
    /\ ended \in BOOLEAN /\ online \in BOOLEAN
    /\ chan \in Seq(Msg)
    /\ hubState \in HubStates
    /\ hubFresh \in BOOLEAN /\ staleClosed \in BOOLEAN /\ hubSawClose \in BOOLEAN

Init ==
    /\ nodeTracked = FALSE
    /\ nodeState = "none"
    /\ nodeHookSeq = 0
    /\ pc = [p \in Procs |-> "free"]
    /\ hookSt = [p \in Procs |-> "working"]
    /\ hookExists = [p \in Procs |-> FALSE]
    /\ hookPrev = [p \in Procs |-> "none"]
    /\ hookSeq = [p \in Procs |-> 0]
    /\ hookSuppressed = [p \in Procs |-> FALSE]
    /\ snapSt = [p \in Procs |-> "none"]
    /\ recPc = "free" /\ recSnap = "none" /\ recLeft = MaxRecPushes
    /\ closePc = "free"
    /\ ended = FALSE
    /\ hooksLeft = MaxHooks
    /\ disconnects = 0
    /\ online = TRUE
    /\ chan = <<>>
    /\ hubState = "none"
    /\ hubFresh = TRUE
    /\ staleClosed = FALSE
    /\ hubSawClose = FALSE

Event(s) == [t |-> "event", st |-> s]
SnapshotMsg == [t |-> "snapshot", st |-> IF nodeTracked THEN nodeState ELSE "none"]

(* A frame reaches the wire only while connected (outbox drops while offline; *)
(* pre-fix sendFrame dropped when d.conn was nil).                            *)
Send(m) == IF online THEN Append(chan, m) ELSE chan

(* No handler is mid-way and no frame is on the wire. *)
Idle ==
    /\ \A p \in Procs : pc[p] = "free"
    /\ recPc = "free"
    /\ closePc # "send"
    /\ chan = <<>>

Quiescent == Idle /\ online

(* Phase 1 of ProcessHook. The harness issues hooks one at a time and phase *)
(* 1 runs right after the request is decoded, so phase-1 steps keep hook    *)
(* order. Fast-path intermediate working hooks return immediately without   *)
(* bumping hookSeq; suppressed waiting hooks likewise leave hookSeq intact  *)
(* so an in-flight hook's commit is not invalidated.                        *)
FastPath(s) == nodeTracked /\ nodeState = "working" /\ s = "working"

StartHook(p, s) ==
    /\ pc[p] = "free"
    /\ hooksLeft > 0
    /\ ~ended
    /\ hooksLeft' = hooksLeft - 1
    /\ IF FastPath(s)
         THEN UNCHANGED <<pc, hookSt, hookExists, hookPrev, hookSeq, hookSuppressed, nodeTracked, nodeState, nodeHookSeq>>
         ELSE \E sup \in (IF nodeTracked /\ s \in Waiting /\ nodeState \in Waiting THEN BOOLEAN ELSE {FALSE}) :
                /\ hookSuppressed' = [hookSuppressed EXCEPT ![p] = sup]
                /\ IF sup
                     THEN UNCHANGED <<nodeState, nodeHookSeq, hookSeq>>
                     ELSE /\ nodeHookSeq' = nodeHookSeq + 1
                          /\ hookSeq' = [hookSeq EXCEPT ![p] = nodeHookSeq + 1]
                          /\ nodeState' = s
                /\ hookSt' = [hookSt EXCEPT ![p] = s]
                /\ hookExists' = [hookExists EXCEPT ![p] = nodeTracked]
                /\ hookPrev' = [hookPrev EXCEPT ![p] = nodeState]
                /\ nodeTracked' = TRUE
                /\ pc' = [pc EXCEPT ![p] = "build"]
    /\ UNCHANGED <<snapSt, recVars, closePc, ended, netVars, hubVars>>

(* ProcessHook edge filter (idle assumes a non-nil digest). *)
Emits(p) ==
    /\ ~hookSuppressed[p]
    /\ ( \/ hookSt[p] = "idle"
         \/ ~hookExists[p]
         \/ hookPrev[p] # hookSt[p]
         \/ hookSt[p] \in Waiting )

(* Phase 2: relock, bail if untracked or superseded (cur.hookSeq != mySeq), *)
(* snapshot `cur`, which reflects the LATEST ts.state.                      *)
BuildSnap(p) ==
    /\ pc[p] = "build"
    /\ IF ~nodeTracked \/ ~Emits(p) \/ hookSeq[p] # nodeHookSeq
         THEN /\ pc' = [pc EXCEPT ![p] = "free"]
              /\ UNCHANGED <<snapSt, chan>>
         ELSE IF SendUnderLock
                THEN /\ chan' = Send(Event(nodeState))
                     /\ pc' = [pc EXCEPT ![p] = "free"]
                     /\ UNCHANGED snapSt
                ELSE /\ snapSt' = [snapSt EXCEPT ![p] = nodeState]
                     /\ pc' = [pc EXCEPT ![p] = "send"]
                     /\ UNCHANGED chan
    /\ UNCHANGED <<hookSt, hookExists, hookPrev, hookSeq, hookSuppressed, hooksLeft,
                   recVars, nodeVars, disconnects, online, hubVars>>

(* Pre-fix phase 3: sendFrame after d.mu.Unlock(). *)
SendHook(p) ==
    /\ pc[p] = "send"
    /\ chan' = Send(Event(snapSt[p]))
    /\ pc' = [pc EXCEPT ![p] = "free"]
    /\ UNCHANGED <<hookSt, hookExists, hookPrev, hookSeq, hookSuppressed, snapSt, hooksLeft,
                   recVars, nodeVars, disconnects, online, hubVars>>

(* reconcileOne artifact/diff push. *)
RecBuild ==
    /\ recPc = "free" /\ recLeft > 0 /\ nodeTracked
    /\ recLeft' = recLeft - 1
    /\ IF SendUnderLock
         THEN /\ chan' = Send(Event(nodeState)) /\ UNCHANGED <<recPc, recSnap>>
         ELSE /\ recSnap' = nodeState /\ recPc' = "send" /\ UNCHANGED chan
    /\ UNCHANGED <<hookVars, nodeVars, disconnects, online, hubVars>>

RecSend ==
    /\ recPc = "send"
    /\ chan' = Send(Event(recSnap))
    /\ recPc' = "free"
    /\ UNCHANGED <<hookVars, recSnap, recLeft, nodeVars, disconnects, online, hubVars>>

(* closeTrackedSession, from the SessionEnd hook or process exit. *)
CloseBuild ==
    /\ EnableClose
    /\ closePc = "free" /\ nodeTracked /\ ~ended
    /\ ended' = TRUE
    /\ nodeTracked' = FALSE
    /\ nodeState' = "none"
    /\ nodeHookSeq' = 0
    /\ IF SendUnderLock
         THEN chan' = Send(Event("closed")) /\ closePc' = "done"
         ELSE closePc' = "send" /\ UNCHANGED chan
    /\ UNCHANGED <<hookVars, recVars, disconnects, online, hubVars>>

CloseSend ==
    /\ closePc = "send"
    /\ chan' = Send(Event("closed"))
    /\ closePc' = "done"
    /\ UNCHANGED <<hookVars, recVars, nodeTracked, nodeState, nodeHookSeq, ended, disconnects,
                   online, hubVars>>

(* The connection drops; frames on the dead connection are lost. *)
Disconnect ==
    /\ online /\ disconnects < MaxDisconnects
    /\ disconnects' = disconnects + 1
    /\ online' = FALSE
    /\ chan' = <<>>
    /\ UNCHANGED <<hookVars, recVars, nodeVars, hubVars>>

(* The node reconnects; the new stream starts with a FullSync snapshot. *)
Reconnect ==
    /\ ~online
    /\ online' = TRUE
    /\ chan' = <<SnapshotMsg>>
    /\ UNCHANGED <<hookVars, recVars, nodeVars, disconnects, hubVars>>

(* Heartbeat touch: lists the tracked session (ids read under d.mu, then  *)
(* queued in the ordered outbox). It refreshes liveness, never state.    *)
HeartbeatSend ==
    /\ Heartbeat /\ online /\ chan = <<>> /\ ~hubFresh /\ nodeTracked
    /\ chan' = <<[t |-> "touch", st |-> nodeState]>>
    /\ UNCHANGED <<hookVars, recVars, nodeVars, disconnects, online, hubVars>>

ApplyState(s) ==
    /\ hubState' = s
    /\ hubFresh' = TRUE
    /\ staleClosed' = FALSE

(* Hub applies frames in order. *)
HubRecv ==
    /\ chan # <<>>
    /\ LET m == Head(chan) IN
         /\ chan' = Tail(chan)
         /\ hubSawClose' = (hubSawClose \/ m = Event("closed"))
         /\ IF m.t = "touch"
              THEN /\ hubFresh' = (hubFresh \/ hubState \in HookStates)  \* state != 'closed'
                   /\ UNCHANGED <<hubState, staleClosed>>
            ELSE IF m.t = "event"
              THEN ApplyState(m.st)               \* eventKind != "": no closed guard
              ELSE IF m.st = "none"
                THEN \* FullSync: close rows missing from the snapshot
                     /\ hubState' = IF hubState \in HookStates THEN "closed" ELSE hubState
                     /\ staleClosed' = IF hubState \in HookStates THEN FALSE ELSE staleClosed
                     /\ UNCHANGED hubFresh
                ELSE IF hubState = "closed" /\ ~(StaleReopen /\ staleClosed)
                  THEN UNCHANGED <<hubState, hubFresh, staleClosed>>  \* closed guard
                  ELSE ApplyState(m.st)
    /\ UNCHANGED <<hookVars, recVars, nodeVars, disconnects, online>>

(* Time passes beyond the offline TTL with no non-heartbeat traffic.       *)
(* Without a circular guard on Tick, ~hubFresh is reachable even while       *)
(* online = TRUE, which exercises HeartbeatSend and TouchDeviceSessions.   *)
Tick ==
    /\ EnableSweep
    /\ hubFresh
    /\ Idle
    /\ hubFresh' = FALSE
    /\ UNCHANGED <<hookVars, recVars, nodeVars, netVars, hubState, staleClosed, hubSawClose>>

(* SweepStaleSessions: when Heartbeat is enabled, connected nodes use the   *)
(* 14,400s online TTL (kept alive by the 60s HeartbeatSend) while offline  *)
(* nodes expire at the shorter offline TTL. Pre-fix had no online grace.   *)
Sweep ==
    /\ EnableSweep
    /\ ~hubFresh
    /\ (Heartbeat => ~online)
    /\ hubState \in HookStates
    /\ hubState' = "closed"
    /\ staleClosed' = TRUE
    /\ UNCHANGED <<hookVars, recVars, nodeVars, netVars, hubFresh, hubSawClose>>

Next ==
    \/ \E p \in Procs, s \in HookStates : StartHook(p, s)
    \/ \E p \in Procs : BuildSnap(p) \/ SendHook(p)
    \/ RecBuild \/ RecSend
    \/ CloseBuild \/ CloseSend
    \/ Disconnect \/ Reconnect \/ HeartbeatSend
    \/ HubRecv
    \/ Tick \/ Sweep

Fairness ==
    /\ \A p \in Procs : WF_vars(BuildSnap(p)) /\ WF_vars(SendHook(p))
    /\ WF_vars(RecSend) /\ WF_vars(CloseSend) /\ WF_vars(HubRecv) /\ WF_vars(Sweep)
    /\ WF_vars(Reconnect) /\ WF_vars(HeartbeatSend)

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
(* Properties *)

(* The hub row agrees with the node's tracked session. *)
Consistent ==
    IF nodeTracked THEN hubState = nodeState ELSE hubState \in {"closed", "none"}

(* Safety: once the node is connected and nothing is in flight, the hub matches the node. *)
QuiescentConsistent == Quiescent => Consistent

(* Safety: once the hub has applied the node's own close, the row never    *)
(* reopens. (A row the sweep closed may reopen from an older in-flight     *)
(* frame: that replays the node's real history, and the node's close frame *)
(* follows it on the ordered stream.)                                      *)
NoReopenAfterNodeClose == [][(hubSawClose /\ hubState = "closed") => hubState' = "closed"]_vars

(* Liveness: the hub converges to the node and stays there. *)
EventuallyConsistent == <>[]Consistent
=============================================================================
