---------------------------- MODULE CurationQueue ----------------------------
(***************************************************************************)
(* Memory curation job queue for one memory item and one curator worker.   *)
(*                                                                         *)
(* Code mapped:                                                            *)
(*   enqueueJobTx (upsert to pending, attempts 0) .. internal/memory/jobs.go *)
(*     called on memory writes ................... internal/memory/items.go:205-210 *)
(*   ClaimNextJob (pending | failed<3 -> running) .. internal/memory/jobs.go *)
(*   CompleteJob / FailJob ............ internal/memory/jobs.go            *)
(*     current: WHERE status='running' AND updated_at=<claim time>         *)
(*     pre-fix (66d6d1d): WHERE id only                                    *)
(*   drainQueueLocked (claim, read, LLM, apply) .... internal/memory/curator.go *)
(*   stale revision -> "keep", nil error ........... internal/memory/curator.go *)
(*     revision CAS ................................ internal/memory/jobs.go *)
(*   startup reset running -> pending .............. internal/memory/store.go:376 *)
(*   one worker (drainMu) .......................... internal/memory/curator.go *)
(*                                                                         *)
(* Knob (TRUE = current code, FALSE = pre-fix):                            *)
(*   GuardedFinish: CompleteJob and FailJob touch the row only if it is    *)
(*                  still the claimed run. A re-enqueue resets the row to  *)
(*                  pending, which the guard sees.                         *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS MaxWrites, MaxRestarts, MaxAttempts, GuardedFinish

VARIABLES
    rev,          \* memory revision written by users/agents
    reviewed,     \* newest revision the curator has judged
    job,          \* [present, status, attempts, gen]
    wpc,          \* worker: "idle" | "read" | "llm" | "complete"
    candRev,      \* revision the worker read with GetByID
    claimGen,     \* generation of the row the worker claimed
    writes, restarts

vars == <<rev, reviewed, job, wpc, candRev, claimGen, writes, restarts>>

NoJob == [present |-> FALSE, status |-> "none", attempts |-> 0, gen |-> 0]

TypeOK ==
    /\ rev \in Nat /\ reviewed \in Nat
    /\ job.status \in {"none", "pending", "running", "failed"}
    /\ wpc \in {"idle", "read", "llm", "complete"}

Init ==
    /\ rev = 0 /\ reviewed = 0
    /\ job = NoJob
    /\ wpc = "idle" /\ candRev = 0 /\ claimGen = 0
    /\ writes = 0 /\ restarts = 0

Claimable == job.present /\ (job.status = "pending" \/ (job.status = "failed" /\ job.attempts < MaxAttempts))
GaveUp    == job.present /\ job.status = "failed" /\ job.attempts >= MaxAttempts

(* A memory write that queues curation: new revision + enqueueJobTx upsert. *)
(* `gen` stands for the row's updated_at, which changes on every upsert.    *)
Write ==
    /\ writes < MaxWrites
    /\ writes' = writes + 1
    /\ rev' = rev + 1
    /\ job' = [present |-> TRUE, status |-> "pending", attempts |-> 0, gen |-> writes + 1]
    /\ UNCHANGED <<reviewed, wpc, candRev, claimGen, restarts>>

Claim ==
    /\ wpc = "idle" /\ Claimable
    /\ job' = [job EXCEPT !.status = "running", !.attempts = @ + 1]
    /\ claimGen' = job.gen
    /\ wpc' = "read"
    /\ UNCHANGED <<rev, reviewed, candRev, writes, restarts>>

(* GetByID after the claim. *)
Read ==
    /\ wpc = "read"
    /\ candRev' = rev
    /\ wpc' = "llm"
    /\ UNCHANGED <<rev, reviewed, job, claimGen, writes, restarts>>

ClaimedRun == job.present /\ job.status = "running" /\ job.gen = claimGen

(* LLM call or apply returns an error -> FailJob. *)
LLMFail ==
    /\ wpc = "llm"
    /\ job' = IF job.present /\ (~GuardedFinish \/ ClaimedRun)
                THEN [job EXCEPT !.status = "failed"] ELSE job
    /\ wpc' = "idle"
    /\ UNCHANGED <<rev, reviewed, candRev, claimGen, writes, restarts>>

(* Decision applied. "keep" has no CAS; an update CASes on the revision and *)
(* turns into "keep" with a nil error when stale. Either way the worker     *)
(* calls CompleteJob next.                                                 *)
Apply ==
    /\ wpc = "llm"
    /\ \E action \in {"keep", "update"} :
         reviewed' = IF action = "keep" \/ candRev = rev
                       THEN IF candRev > reviewed THEN candRev ELSE reviewed
                       ELSE reviewed
    /\ wpc' = "complete"
    /\ UNCHANGED <<rev, job, candRev, claimGen, writes, restarts>>

Complete ==
    /\ wpc = "complete"
    /\ job' = IF ~GuardedFinish \/ ClaimedRun
                THEN NoJob ELSE job
    /\ wpc' = "idle"
    /\ UNCHANGED <<rev, reviewed, candRev, claimGen, writes, restarts>>

(* Daemon restart: in-flight work is lost; Open() resets running -> pending. *)
Restart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ wpc' = "idle"
    /\ job' = IF job.status = "running" THEN [job EXCEPT !.status = "pending"] ELSE job
    /\ UNCHANGED <<rev, reviewed, candRev, claimGen, writes>>

Next == Write \/ Claim \/ Read \/ LLMFail \/ Apply \/ Complete \/ Restart

Spec == Init /\ [][Next]_vars
        /\ WF_vars(Claim) /\ WF_vars(Read) /\ WF_vars(Apply) /\ WF_vars(Complete)

-----------------------------------------------------------------------------
(* Safety: when the worker is idle, the newest revision is reviewed, still *)
(* queued for a retry, or marked as given up (curator_failed event).       *)
NoLostReview == wpc = "idle" => (reviewed = rev \/ Claimable \/ GaveUp)

(* Liveness: every revision is reviewed or given up. *)
EventuallyReviewed == <>[](reviewed = rev \/ GaveUp)
=============================================================================
