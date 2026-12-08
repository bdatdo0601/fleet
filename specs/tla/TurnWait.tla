------------------------------ MODULE TurnWait ------------------------------
(***************************************************************************)
(* Hub.WaitForNextTurnDigest versus concurrent hub writers.                *)
(*                                                                         *)
(* Code mapped:                                                            *)
(*   WaitForNextTurnDigest ...... internal/agents/sessions.go              *)
(*     subscribe under h.mu ......... sessions.go                          *)
(*     check, unlock, select, relock  sessions.go                          *)
(*   subMap: chan cap 1, non-blocking notify .. internal/agents/agents.go:231-260 *)
(*   writers notify under h.mu ... sessions.go                             *)
(*                                                                         *)
(* Timeouts and ctx cancel are left out on purpose: with them, the waiter  *)
(* always returns, and the property below would hold trivially.            *)
(*                                                                         *)
(* Mutation knob (FALSE = current code; this mechanism did not change):    *)
(*   SubscribeLate: subscribe after the first check and unlock. A deliberate*)
(*                  bug, used to show the property can fail.               *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS MaxWrites, After, SubscribeLate

States  == {"working", "waiting_permission", "idle", "closed"}

VARIABLES
    state, turn, writes,
    lock,        \* "free" | "waiter" | "writer"
    wpc,         \* waiter program counter
    subscribed, chFull

vars == <<state, turn, writes, lock, wpc, subscribed, chFull>>

TypeOK ==
    /\ state \in States /\ turn \in Nat
    /\ lock \in {"free", "waiter"}
    /\ wpc \in {"start", "check", "wait", "relock", "lateSub", "done"}
    /\ subscribed \in BOOLEAN /\ chFull \in BOOLEAN

Init ==
    /\ state = "working" /\ turn = After /\ writes = 0
    /\ lock = "free" /\ wpc = "start"
    /\ subscribed = FALSE /\ chFull = FALSE

Ready == (turn > After /\ state = "idle") \/ state \in {"closed", "waiting_permission"}

(* h.mu.Lock(); ch := subscribe() *)
WStart ==
    /\ wpc = "start" /\ lock = "free"
    /\ lock' = "waiter"
    /\ subscribed' = ~SubscribeLate
    /\ wpc' = "check"
    /\ UNCHANGED <<state, turn, writes, chFull>>

(* Read the row; return, or unlock and block in select. *)
WCheck ==
    /\ wpc = "check"
    /\ IF Ready
         THEN wpc' = "done" /\ lock' = "free"
         ELSE /\ wpc' = (IF subscribed THEN "wait" ELSE "lateSub")
              /\ lock' = "free"
    /\ UNCHANGED <<state, turn, writes, subscribed, chFull>>

(* Mutant only: subscribe after the check, outside h.mu. *)
WLateSub ==
    /\ wpc = "lateSub"
    /\ subscribed' = TRUE
    /\ wpc' = "wait"
    /\ UNCHANGED <<state, turn, writes, lock, chFull>>

(* case <-ch *)
WWake ==
    /\ wpc = "wait" /\ chFull
    /\ chFull' = FALSE
    /\ wpc' = "relock"
    /\ UNCHANGED <<state, turn, writes, lock, subscribed>>

WRelock ==
    /\ wpc = "relock" /\ lock = "free"
    /\ lock' = "waiter"
    /\ wpc' = "check"
    /\ UNCHANGED <<state, turn, writes, subscribed, chFull>>

(* Any hub write for the session: one critical section that updates the *)
(* row and calls turnSubs.notify (non-blocking send to a cap-1 chan).    *)
Write(s, bump) ==
    /\ lock = "free"
    /\ writes < MaxWrites
    /\ state # "closed"
    /\ writes' = writes + 1
    /\ state' = s
    /\ turn' = IF bump THEN turn + 1 ELSE turn
    /\ chFull' = IF subscribed THEN TRUE ELSE chFull
    /\ UNCHANGED <<lock, wpc, subscribed>>

Next ==
    \/ WStart \/ WCheck \/ WLateSub \/ WWake \/ WRelock
    \/ \E s \in States, b \in BOOLEAN : Write(s, b)

Spec == Init /\ [][Next]_vars /\ WF_vars(WStart) /\ WF_vars(WCheck) /\ WF_vars(WLateSub)
                             /\ WF_vars(WWake) /\ WF_vars(WRelock)

-----------------------------------------------------------------------------
(* Liveness: if the row becomes ready and stays ready, the waiter returns  *)
(* without a timeout. (A row that is ready only briefly, for example idle *)
(* then working again before the waiter rechecks, is outside this claim:  *)
(* the code waits for the next ready state by design.)                    *)
NoLostWakeup == (<>[]Ready) => <>(wpc = "done")

(* Safety: the waiter returns only when the row is ready (or became ready *)
(* and then moved on, which the caller sees as the newer state).          *)
ReturnsOnlyWhenReady == [][(wpc # "done" /\ wpc' = "done") => Ready]_vars
=============================================================================
