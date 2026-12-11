package memory

import "testing"

// F5 (specs/tla/CurationQueue.tla): a memory write during a curation run must not be lost
// when the worker finishes or fails the older run.
func TestJobFinishKeepsReenqueuedJob(t *testing.T) {
	for _, finish := range []string{"complete", "fail"} {
		t.Run(finish, func(t *testing.T) {
			st := openTestStore(t)
			write := func(body string) {
				t.Helper()
				if _, err := st.Upsert(UpsertParams{Scope: "global", Key: "k-" + finish, Kind: "preference", Tier: "always", Summary: "s", Body: body, Source: "fleet"}); err != nil {
					t.Fatal(err)
				}
			}
			write("rev1")
			job, err := st.ClaimNextJob()
			if err != nil || job == nil {
				t.Fatalf("claim: %v %v", job, err)
			}
			write("rev2") // edit while the curator's LLM call is in flight

			if finish == "complete" {
				err = st.CompleteJob(job)
			} else {
				err = st.FailJob(job, "llm error")
			}
			if err != nil {
				t.Fatal(err)
			}
			next, err := st.ClaimNextJob()
			if err != nil {
				t.Fatal(err)
			}
			if next == nil || next.MemoryID != job.MemoryID || next.Attempts != 1 {
				t.Fatalf("re-enqueued job lost or retried as old run: %+v", next)
			}

			// Finishing the current run still removes it.
			if err := st.CompleteJob(next); err != nil {
				t.Fatal(err)
			}
			if again, _ := st.ClaimNextJob(); again != nil {
				t.Fatalf("completed job still queued: %+v", again)
			}
		})
	}
}

func TestClaimGenPreventsSameSecondABARace(t *testing.T) {
	st := openTestStore(t)
	if _, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "aba-key", Kind: "preference", Tier: "always",
		Summary: "s", Body: "rev1", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}
	job1, err := st.ClaimNextJob()
	if err != nil || job1 == nil || job1.ClaimGen != 1 {
		t.Fatalf("unexpected initial job: %+v err=%v", job1, err)
	}
	// Force identical 1s UpdatedAt on re-enqueue (simulating two writes in the same wall-clock second).
	sameTS := job1.UpdatedAt
	if _, err := st.db.Exec(
		`UPDATE curation_jobs SET status = 'pending', attempts = 0, claim_gen = claim_gen + 1, updated_at = ? WHERE id = ?`,
		sameTS, job1.ID,
	); err != nil {
		t.Fatal(err)
	}
	// Stale worker finishing old ClaimGen=1 must NOT delete or fail the newer ClaimGen=2 job.
	if err := st.CompleteJob(job1); err != nil {
		t.Fatal(err)
	}
	job2, err := st.ClaimNextJob()
	if err != nil || job2 == nil || job2.ClaimGen <= job1.ClaimGen {
		t.Fatalf("expected newer generation job to survive stale CompleteJob, got %+v err=%v", job2, err)
	}
	if err := st.FailJob(job1, "stale err"); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteJob(job2); err != nil {
		t.Fatal(err)
	}
	if none, _ := st.ClaimNextJob(); none != nil {
		t.Fatalf("expected queue empty after current ClaimGen completion, got %+v", none)
	}
}

func TestVectorCacheInvalidatedOnAllSixWritePaths(t *testing.T) {
	st := openTestStore(t)
	setCache := func() {
		st.embedMu.Lock()
		st.vecCacheValid = true
		st.vecCacheModel = "m"
		st.vecCache = map[int64][]float32{1: {1}}
		st.embedMu.Unlock()
	}
	isCacheValid := func() bool {
		st.embedMu.RLock()
		defer st.embedMu.RUnlock()
		return st.vecCacheValid
	}
	seed := func(scope, key, source string) Item {
		t.Helper()
		res, err := st.Upsert(UpsertParams{
			Scope: scope, Key: key, Kind: "feedback", Tier: "searchable",
			Summary: key, Body: "body-" + key, Source: source, EnqueueCurate: new(false),
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.Item
	}

	c1 := seed("repo:a", "k1", "fleet")
	setCache()
	if _, err := st.ApplyCuratorUpdate(c1.ID, c1.Revision, "feedback", "searchable", "active", "k1-new", "body-k1", "up"); err != nil {
		t.Fatal(err)
	}
	if isCacheValid() {
		t.Fatal("ApplyCuratorUpdate did not invalidate vector cache")
	}

	c2 := seed("repo:a", "k2", "fleet")
	tgt1 := seed("repo:a", "t1", "fleet")
	setCache()
	if _, err := st.ApplyCuratorMerge(c2.ID, c2.Revision, "repo:a", tgt1.Key, "m", "merged", "merge"); err != nil {
		t.Fatal(err)
	}
	if isCacheValid() {
		t.Fatal("ApplyCuratorMerge did not invalidate vector cache")
	}

	c3 := seed("repo:a", "k3", "fleet")
	tgt2 := seed("repo:a", "t2", "fleet")
	setCache()
	if _, err := st.ApplyCuratorSupersede(c3.ID, c3.Revision, "repo:a", tgt2.Key, "feedback", "searchable", "s", "sup", "sup"); err != nil {
		t.Fatal(err)
	}
	if isCacheValid() {
		t.Fatal("ApplyCuratorSupersede did not invalidate vector cache")
	}

	c4 := seed("repo:a", "k4", "fleet")
	setCache()
	if _, err := st.ApplyCuratorPromoteGlobal(c4.ID, c4.Revision, "glob-k4", "preference", "pg", "global body", "pg"); err != nil {
		t.Fatal(err)
	}
	if isCacheValid() {
		t.Fatal("ApplyCuratorPromoteGlobal did not invalidate vector cache")
	}

	prop, err := st.CreateProposal(ProposalParams{
		Action: "update", SourceMemoryID: c1.ID, TargetScope: "repo:a", TargetKey: c1.Key,
		Kind: "feedback", Tier: "searchable", Summary: "p", Body: "prop body", Reason: "r",
	})
	if err != nil {
		t.Fatal(err)
	}
	setCache()
	if _, _, err := st.ResolveProposal(prop.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if isCacheValid() {
		t.Fatal("ResolveProposal did not invalidate vector cache")
	}

	c5 := seed("repo:a", "k5-hard", "fleet")
	setCache()
	if err := st.Delete(c5.Scope, c5.Key, true, "", "", "", "hard"); err != nil {
		t.Fatal(err)
	}
	if isCacheValid() {
		t.Fatal("hard Delete did not invalidate vector cache")
	}
}
