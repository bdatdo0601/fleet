----------------------------- MODULE NodePidLock -----------------------------
(***************************************************************************)
(* Single-instance lock for `fleet node`.                                  *)
(*                                                                         *)
(* Code mapped:                                                            *)
(*   AcquirePIDLock ........ internal/node/daemon.go                       *)
(*     current: flock on node.pid; release closes the fd; never unlinked   *)
(*     pre-fix (66d6d1d): ReadFile + pidAlive, then WriteFile (no O_EXCL); *)
(*              release = os.Remove with no owner check                    *)
(*   caller ................ internal/cli/node.go:122-126                  *)
(*   second node steals the UDS ...... internal/node/daemon.go             *)
(*                                                                         *)
(* Knob (TRUE = current code, FALSE = pre-fix):                            *)
(*   Atomic: test-and-set in one step: flock(LOCK_EX|LOCK_NB). The kernel  *)
(*           drops the lock on exit, so a dead holder never blocks a start.*)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Procs, Atomic

None == "none"

VARIABLES file, pc, seen

vars == <<file, pc, seen>>

TypeOK ==
    /\ file \in Procs \cup {None}
    /\ pc \in [Procs -> {"start", "check", "write", "running", "exited", "crashed", "refused"}]
    /\ seen \in [Procs -> Procs \cup {None}]

Init ==
    /\ file = None
    /\ pc = [p \in Procs |-> "start"]
    /\ seen = [p \in Procs |-> None]

Alive(q) == pc[q] \in {"start", "check", "write", "running"}

Blocked(p, v) == v # None /\ v # p /\ Alive(v)

(* os.ReadFile *)
ReadLock(p) ==
    /\ ~Atomic /\ pc[p] = "start"
    /\ seen' = [seen EXCEPT ![p] = file]
    /\ pc' = [pc EXCEPT ![p] = "check"]
    /\ UNCHANGED file

(* pidAlive(pid) *)
CheckLock(p) ==
    /\ pc[p] = "check"
    /\ pc' = [pc EXCEPT ![p] = IF Blocked(p, seen[p]) THEN "refused" ELSE "write"]
    /\ UNCHANGED <<file, seen>>

(* os.WriteFile *)
WriteLock(p) ==
    /\ pc[p] = "write"
    /\ file' = p
    /\ pc' = [pc EXCEPT ![p] = "running"]
    /\ UNCHANGED seen

(* Fixed variant: test-and-set in one step. *)
AtomicAcquire(p) ==
    /\ Atomic /\ pc[p] = "start"
    /\ IF Blocked(p, file)
         THEN pc' = [pc EXCEPT ![p] = "refused"] /\ UNCHANGED file
         ELSE pc' = [pc EXCEPT ![p] = "running"] /\ file' = p
    /\ UNCHANGED seen

(* deferred release(): os.Remove, whoever owns the file now. *)
Release(p) ==
    /\ pc[p] = "running"
    /\ file' = IF Atomic /\ file # p THEN file ELSE None
    /\ pc' = [pc EXCEPT ![p] = "exited"]
    /\ UNCHANGED seen

(* Process crashes unexpectedly (e.g. SIGKILL): the kernel drops flock(2), *)
(* while node.pid keeps the dead PID on disk because it is never unlinked.   *)
Crash(p) ==
    /\ pc[p] \in {"start", "check", "write", "running"}
    /\ pc' = [pc EXCEPT ![p] = "crashed"]
    /\ UNCHANGED <<file, seen>>

Next == \E p \in Procs :
    ReadLock(p) \/ CheckLock(p) \/ WriteLock(p) \/ AtomicAcquire(p) \/ Release(p) \/ Crash(p)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety: at most one `fleet node` runs per state dir. *)
MutualExclusion == Cardinality({p \in Procs : pc[p] = "running"}) <= 1

(* Safety: while a node runs, the lock file names a running node. *)
LockNamesRunner == (\E p \in Procs : pc[p] = "running") => (file # None /\ pc[file] = "running")
=============================================================================
