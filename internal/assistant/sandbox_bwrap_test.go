package assistant

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildLocalCodeBwrapArgsSecretShieldAndNet(t *testing.T) {
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "assistant-state")
	workDir := filepath.Join(stateRoot, "sandbox", "general", "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rpcTok := filepath.Join(stateRoot, "rpc.token")
	rpcSock := filepath.Join(tmp, "fleet-rpc.sock")
	assistantSock := filepath.Join(tmp, "assistant.sock")
	for _, p := range []string{
		rpcTok,
		filepath.Join(stateRoot, "identity.key"),
		filepath.Join(stateRoot, "edge-session.key"),
		filepath.Join(stateRoot, "ssh-user-ca"),
		filepath.Join(stateRoot, "auth.json"),
		filepath.Join(stateRoot, "proxy.json"),
		filepath.Join(stateRoot, "ca.key"),
		filepath.Join(stateRoot, "fleet.db"),
		rpcSock,
		assistantSock,
	} {
		if err := os.WriteFile(p, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	offlineArgs, err := BuildLocalCodeBwrapArgs(LocalExecOpts{
		WorkDir:      workDir,
		Command:      []string{"python3", "run.py"},
		Offline:      true,
		StateRoot:    stateRoot,
		FleetRPCSock: rpcSock,
	}, "", nil, "", true)
	if err != nil {
		t.Fatalf("BuildLocalCodeBwrapArgs offline failed: %v", err)
	}
	joinedOff := strings.Join(offlineArgs, " ")
	for _, want := range []string{
		"--unshare-net",
		"--bind " + workDir + " " + workDir,
		"--ro-bind /dev/null " + rpcTok,
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "identity.key"),
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "edge-session.key"),
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "ssh-user-ca"),
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "auth.json"),
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "proxy.json"),
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "ca.key"),
		"--ro-bind /dev/null " + filepath.Join(stateRoot, "fleet.db"),
		"--ro-bind /dev/null " + rpcSock,
		"--ro-bind /dev/null " + assistantSock,
		"-- python3 run.py",
	} {
		if !strings.Contains(joinedOff, want) {
			t.Fatalf("expected %q in offline args: %s", want, joinedOff)
		}
	}

	onlineArgs, err := BuildLocalCodeBwrapArgs(LocalExecOpts{
		WorkDir:      workDir,
		Command:      []string{"python3", "run.py"},
		Offline:      false,
		StateRoot:    stateRoot,
		FleetRPCSock: rpcSock,
	}, "", nil, "", false)
	if err != nil {
		t.Fatalf("BuildLocalCodeBwrapArgs online failed: %v", err)
	}
	if slices.Contains(onlineArgs, "--unshare-net") {
		t.Fatalf("did not expect --unshare-net when unshareNet=false: %v", onlineArgs)
	}
}

func TestExtractLocalhostProxyPorts(t *testing.T) {
	env := []string{
		"FLEET_TOOL_BRIDGE_URL=http://127.0.0.1:41234",
		"HTTP_PROXY=http://fleet:secret@localhost:50001",
		"HTTPS_PROXY=http://10.0.0.1:8080",
		"OTHER=http://127.0.0.1:9999",
	}
	ports := extractLocalhostProxyPorts(env)
	want := []int{41234, 50001}
	if !slices.Equal(ports, want) {
		t.Fatalf("extractLocalhostProxyPorts = %v, want %v", ports, want)
	}
	if !hasLocalhostHTTPProxy(env) {
		t.Fatal("expected hasLocalhostHTTPProxy = true")
	}
	if hasLocalhostHTTPProxy([]string{"FLEET_TOOL_BRIDGE_URL=http://127.0.0.1:41234"}) {
		t.Fatal("expected hasLocalhostHTTPProxy = false when only bridge URL is set")
	}
}

func TestUnixTCPBridgeAndRelayListenerEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "relay-ok")
	}))
	defer srv.Close()

	targetAddr := strings.TrimPrefix(srv.URL, "http://")
	sockDir, err := os.MkdirTemp("", "fr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "b.sock")
	stopBridge, err := startUnixTCPBridge(sockPath, targetAddr)
	if err != nil {
		t.Fatalf("startUnixTCPBridge failed: %v", err)
	}
	defer stopBridge()

	// Pick a free ephemeral localhost port to simulate the isolated netns relay listener.
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayPort := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	stopRelay, err := startRelayTCPListener(relayForward{port: relayPort, sockPath: sockPath})
	if err != nil {
		t.Fatalf("startRelayTCPListener failed: %v", err)
	}
	defer stopRelay()

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/ping", relayPort))
	if err != nil {
		t.Fatalf("GET via relay failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "relay-ok" {
		t.Fatalf("relay response = %q, want relay-ok", string(body))
	}
}
