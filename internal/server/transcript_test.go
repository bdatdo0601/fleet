package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/worker"
)

func TestAgentTranscriptLocalRemoteAndFallback(t *testing.T) {
	f, srv, tmp := setupTestServer(t)

	// Seed a remote laptop device for worker RPC testing.
	_, laptopDev := approveTestDevice(t, f, tmp, "laptop", "mac", "admin")

	// 1. Local lighthouse session: direct fast-path disk read.
	lh, err := f.Registry.Lighthouse()
	if err != nil || lh == nil {
		t.Fatalf("lighthouse lookup failed: %v", err)
	}
	localLog := filepath.Join(tmp, "local-claude.jsonl")
	localBody := "LOCAL_START " + strings.Repeat("L", 5000) + " LOCAL_END"
	if err := os.WriteFile(localLog, []byte(
		`{"type":"user","message":{"role":"user","content":"run local audit"}}`+"\n"+
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`+localBody+`"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.Heartbeat(agents.HeartbeatParams{
		Device:         lh.Name,
		Harness:        "claude",
		RawID:          "local-tr-1",
		CWD:            tmp,
		State:          "idle",
		TranscriptPath: localLog,
		Tail:           []agents.TailItem{{Role: "assistant", Text: "short tail"}},
	}); err != nil {
		t.Fatal(err)
	}

	var localResp struct {
		Transcript agents.TranscriptResult `json:"transcript"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/transcript", agents.TranscriptRequest{
		Target:    lh.Name + ":claude:local-tr-1",
		FinalOnly: true,
	}, 10*time.Second, nil, &localResp); err != nil {
		t.Fatalf("local transcript call failed: %v", err)
	}
	if localResp.Transcript.Source != "local_transcript" || len(localResp.Transcript.Items) != 1 || localResp.Transcript.Items[0].Text != localBody {
		t.Fatalf("unexpected local transcript: %+v", localResp.Transcript)
	}

	// 2. Remote laptop session while worker is offline -> tail_fallback with warning.
	remoteLog := filepath.Join(tmp, "remote-agy.jsonl")
	// Exceed MaxBody (256 KiB) to verify the 2 MiB worker receipt body limit!
	bigRemoteBody := "REMOTE_START " + strings.Repeat("R", 300_000) + " REMOTE_END"
	if err := os.WriteFile(remoteLog, []byte(
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\nscan repos\n</USER_REQUEST>"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"`+bigRemoteBody+`"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.Heartbeat(agents.HeartbeatParams{
		Device:         "laptop",
		Harness:        "antigravity",
		RawID:          "remote-tr-2",
		CWD:            "/Users/datdo/workspace",
		State:          "idle",
		TranscriptPath: remoteLog,
		Tail:           []agents.TailItem{{Role: "assistant", Text: "truncated tail only"}},
	}); err != nil {
		t.Fatal(err)
	}

	var offlineResp struct {
		Transcript agents.TranscriptResult `json:"transcript"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/transcript", agents.TranscriptRequest{
		Target:    "laptop:antigravity:remote-tr-2",
		FinalOnly: true,
	}, 10*time.Second, nil, &offlineResp); err != nil {
		t.Fatalf("offline fallback transcript call failed: %v", err)
	}
	if offlineResp.Transcript.Source != "tail_fallback" || !strings.Contains(offlineResp.Transcript.Warning, "offline") {
		t.Fatalf("expected offline tail_fallback, got %+v", offlineResp.Transcript)
	}

	// 3. Remote laptop session with live worker -> full >256KB transcript via worker RPC + transient job cleanup.
	baseHandler := NewHandler(f, false)
	laptopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.RemoteAddr = laptopDev.IP + ":55555"
		baseHandler.ServeHTTP(w, r2)
	}))
	defer laptopSrv.Close()

	wCtx, wCancel := context.WithCancel(t.Context())
	defer wCancel()
	workerErrCh := make(chan error, 1)
	go func() {
		workerErrCh <- worker.RunWorker(wCtx, worker.Opts{
			APIURL:        laptopSrv.URL,
			LocalStateDir: filepath.Join(tmp, "worker-state"),
			PollTimeout:   5.0,
		})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		online, _ := f.Agents.OnlineWorkers(time.Now(), agents.WorkerOnlineWindow)
		if online["laptop"] {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var remoteResp struct {
		Transcript agents.TranscriptResult `json:"transcript"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/transcript", agents.TranscriptRequest{
		Target:    "laptop:antigravity:remote-tr-2",
		FinalOnly: true,
		MaxChars:  400_000,
	}, 15*time.Second, nil, &remoteResp); err != nil {
		t.Fatalf("remote transcript call failed: %v", err)
	}
	wCancel()
	<-workerErrCh

	tr := remoteResp.Transcript
	if tr.Source != "worker_transcript" || len(tr.Items) != 1 || tr.Items[0].Text != bigRemoteBody {
		gotLen := 0
		if len(tr.Items) > 0 {
			gotLen = len(tr.Items[0].Text)
		}
		t.Fatalf("expected full 300KB remote worker transcript, got source=%q items=%d len=%d warn=%q",
			tr.Source, len(tr.Items), gotLen, tr.Warning)
	}
	// Transient transcript RPC job must be deleted and absent from ListJobs.
	jobs, err := f.Agents.ListJobs("laptop", "", "", 50)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("expected 0 visible jobs after transcript RPC, got %+v err=%v", jobs, err)
	}
}
