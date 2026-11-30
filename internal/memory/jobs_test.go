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
