package plugins

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name  string
	isDir bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 1 }
func (f fakeFileInfo) Mode() os.FileMode  { return 0o644 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.isDir }
func (f fakeFileInfo) Sys() any           { return nil }

func TestManifestPrerequisitesValidationAndNormalization(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "prereq-demo",
  "version": "1.0.0",
  "prerequisites": [
    {
      "id": "Signal-CLI",
      "kind": "BINARY",
      "name": "signal-cli",
      "os": ["Darwin", "linux"],
      "optional": true,
      "brew_formula": "signal-cli",
      "help": "Install with brew install signal-cli"
    },
    {
      "id": "imessage-fda",
      "kind": "macos_full_disk_access",
      "optional": true
    },
    {
      "id": "imessage-auto",
      "kind": "macos_automation",
      "app": "Messages",
      "optional": true
    }
  ]
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "prereq-demo", valid, false))
	if err != nil {
		t.Fatalf("expected valid prerequisites manifest to install, got %v", err)
	}
	if len(inst.Manifest.Prerequisites) != 3 {
		t.Fatalf("expected 3 prerequisites, got %+v", inst.Manifest.Prerequisites)
	}
	p0 := inst.Manifest.Prerequisites[0]
	if p0.ID != "signal-cli" || p0.Kind != PrereqKindBinary || len(p0.OS) != 2 {
		t.Fatalf("unexpected normalized prerequisite[0]: %+v", p0)
	}
	p1 := inst.Manifest.Prerequisites[1]
	if p1.ProbePath != defaultIMessageProbePath || !slices.Equal(p1.OS, []string{"darwin"}) {
		t.Fatalf("unexpected normalized prerequisite[1]: %+v", p1)
	}
	p2 := inst.Manifest.Prerequisites[2]
	if p2.App != "Messages" || !slices.Equal(p2.OS, []string{"darwin"}) {
		t.Fatalf("unexpected normalized prerequisite[2]: %+v", p2)
	}

	invalid := []string{
		`{"name":"bad-id","version":"1.0.0","prerequisites":[{"id":"Bad Id!","kind":"binary","name":"foo"}]}`,
		`{"name":"dup-id","version":"1.0.0","prerequisites":[{"id":"a","kind":"binary","name":"foo"},{"id":"A","kind":"binary","name":"bar"}]}`,
		`{"name":"bad-kind","version":"1.0.0","prerequisites":[{"id":"a","kind":"shell_exec"}]}`,
		`{"name":"bad-bin","version":"1.0.0","prerequisites":[{"id":"a","kind":"binary","name":"foo; rm -rf /"}]}`,
		`{"name":"bad-brew","version":"1.0.0","prerequisites":[{"id":"a","kind":"binary","name":"foo","brew_formula":"foo && evil"}]}`,
		`{"name":"bad-fda","version":"1.0.0","prerequisites":[{"id":"a","kind":"macos_full_disk_access","probe_path":"../etc/passwd"}]}`,
		`{"name":"bad-app","version":"1.0.0","prerequisites":[{"id":"a","kind":"macos_automation","app":"Messages\"; evil"}]}`,
	}
	for i, raw := range invalid {
		dir := writeSamplePluginDir(t, srcRoot, "inv-pr-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid prerequisites manifest #%d to fail: %s", i, raw)
		}
	}
}

func TestCheckAndSetupPrerequisitesPassiveAndInteractive(t *testing.T) {
	t.Parallel()
	inst := InstalledPlugin{
		Dir: "/tmp/plugins/big-boi",
		Manifest: Manifest{
			Name: "big-boi",
			Service: &ServiceConfig{
				Upstream: "http://127.0.0.1:7810",
				Command:  []string{"./runtime/big-boi", "serve"},
			},
			Prerequisites: []PrerequisiteSpec{
				{
					ID:          "signal-cli",
					Kind:        PrereqKindBinary,
					Name:        "signal-cli",
					OS:          []string{"darwin", "linux"},
					Optional:    true,
					BrewFormula: "signal-cli",
				},
				{
					ID:        "imessage-fda",
					Kind:      PrereqKindMacOSFullDiskAccess,
					OS:        []string{"darwin"},
					Optional:  true,
					ProbePath: "~/Library/Messages/chat.db",
				},
				{
					ID:       "imessage-auto",
					Kind:     PrereqKindMacOSAutomation,
					OS:       []string{"darwin"},
					Optional: true,
					App:      "Messages",
				},
			},
		},
	}

	// 1. On Linux: macOS prerequisites are skipped, signal-cli missing.
	linuxRes := CheckPrerequisites(t.Context(), inst, PrereqCheckOpts{
		GOOS:    "linux",
		Passive: true,
		LookPath: func(string) (string, error) {
			return "", errors.New("not found")
		},
		StatPath: func(string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		},
	})
	if len(linuxRes) != 3 || linuxRes[0].Status != PrereqStatusMissing || linuxRes[1].Status != PrereqStatusSkipped || linuxRes[2].Status != PrereqStatusSkipped {
		t.Fatalf("unexpected linux prerequisite results: %+v", linuxRes)
	}

	// 2. Passive macOS check: does NOT invoke osascript even when Messages.app exists.
	var cmds [][]string
	passiveMac := CheckPrerequisites(t.Context(), inst, PrereqCheckOpts{
		GOOS:    "darwin",
		Passive: true,
		LookPath: func(name string) (string, error) {
			if name == "brew" {
				return "/opt/homebrew/bin/brew", nil
			}
			return "", errors.New("not found")
		},
		StatPath: func(p string) (os.FileInfo, error) {
			if strings.HasSuffix(p, "Messages.app") {
				return fakeFileInfo{name: "Messages.app", isDir: true}, nil
			}
			if strings.HasSuffix(p, "chat.db") {
				return fakeFileInfo{name: "chat.db"}, nil
			}
			return nil, os.ErrNotExist
		},
		OpenRead: func(string) error {
			return os.ErrPermission
		},
		Runner: func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
			cmds = append(cmds, append([]string{name}, args...))
			return nil, nil, nil
		},
	})
	if len(cmds) != 0 {
		t.Fatalf("passive check must not execute osascript/brew, ran %+v", cmds)
	}
	if passiveMac[0].Status != PrereqStatusMissing || !passiveMac[0].CanAutoInstall {
		t.Fatalf("expected missing auto-installable signal-cli, got %+v", passiveMac[0])
	}
	if passiveMac[1].Status != PrereqStatusMissing || !strings.Contains(passiveMac[1].Detail, filepath.Join(inst.Dir, "runtime", "big-boi")) {
		t.Fatalf("expected FDA missing detail naming runtime binary, got %+v", passiveMac[1])
	}
	if passiveMac[2].Status != PrereqStatusOK {
		t.Fatalf("expected passive automation check to report ok when Messages.app exists, got %+v", passiveMac[2])
	}

	// 3. Interactive setup: prompts to brew install signal-cli and open System Settings for FDA.
	var signalInstalled, fdaGranted bool
	var outBuf bytes.Buffer
	in := strings.NewReader("y\nYES\n\n")
	checkOpts := PrereqCheckOpts{
		GOOS:    "darwin",
		Passive: false,
		LookPath: func(name string) (string, error) {
			if name == "brew" {
				return "/opt/homebrew/bin/brew", nil
			}
			if name == "signal-cli" && signalInstalled {
				return "/opt/homebrew/bin/signal-cli", nil
			}
			return "", errors.New("not found")
		},
		StatPath: func(p string) (os.FileInfo, error) {
			if strings.HasSuffix(p, "Messages.app") {
				return fakeFileInfo{name: "Messages.app", isDir: true}, nil
			}
			if strings.HasSuffix(p, "chat.db") {
				return fakeFileInfo{name: "chat.db"}, nil
			}
			return nil, os.ErrNotExist
		},
		OpenRead: func(string) error {
			if fdaGranted {
				return nil
			}
			return os.ErrPermission
		},
		Runner: func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
			cmds = append(cmds, append([]string{name}, args...))
			if name == "brew" && len(args) >= 2 && args[0] == "install" && args[1] == "signal-cli" {
				signalInstalled = true
			}
			if name == "open" && len(args) >= 1 && strings.Contains(args[0], "Privacy_AllFiles") {
				fdaGranted = true
			}
			return []byte("1"), nil, nil
		},
	}
	setupRes, err := SetupPrerequisites(t.Context(), inst, PrereqSetupOpts{
		PrereqCheckOpts: checkOpts,
		Interactive:     true,
		In:              in,
		Out:             &outBuf,
	})
	if err != nil {
		t.Fatalf("SetupPrerequisites failed: %v", err)
	}
	for _, r := range setupRes {
		if r.Status != PrereqStatusOK {
			t.Fatalf("expected all prerequisites ok after interactive setup, got %+v\nout=%s", setupRes, outBuf.String())
		}
	}
	if !strings.Contains(outBuf.String(), "Install signal-cli via Homebrew") || !strings.Contains(outBuf.String(), "Open macOS Full Disk Access settings now") {
		t.Fatalf("expected interactive prompts in output, got %q", outBuf.String())
	}
}

func TestCheckPrerequisitesFindsSbinAndLoginShellBinaries(t *testing.T) {
	t.Parallel()
	const nvmBin = "/Users/tester/.config/nvm/versions/node/v26.13.1/bin"
	notFound := errors.New("not found")

	// 1. Binary in /opt/homebrew/sbin is found without calling ShellPath or looking up brew.
	sbinInst := InstalledPlugin{
		Manifest: Manifest{
			Name: "big-boi-home",
			Prerequisites: []PrerequisiteSpec{
				{ID: "mosquitto", Kind: PrereqKindBinary, Name: "mosquitto", OS: []string{"darwin"}, BrewFormula: "mosquitto"},
				{ID: "uv", Kind: PrereqKindBinary, Name: "uv", OS: []string{"darwin"}, BrewFormula: "uv"},
			},
		},
	}
	var shellCalls, brewCalls int
	res := CheckPrerequisites(t.Context(), sbinInst, PrereqCheckOpts{
		GOOS:    "darwin",
		Passive: true,
		LookPath: func(name string) (string, error) {
			if name == "brew" {
				brewCalls++
			}
			if name == "uv" {
				return "/Users/tester/.local/bin/uv", nil
			}
			return "", notFound
		},
		StatPath: func(p string) (os.FileInfo, error) {
			if p == "/opt/homebrew/sbin/mosquitto" {
				return fakeFileInfo{name: "mosquitto"}, nil
			}
			return nil, os.ErrNotExist
		},
		ShellPath: func(context.Context) (string, error) {
			shellCalls++
			return nvmBin, nil
		},
	})
	if len(res) != 2 || res[0].Status != PrereqStatusOK || res[0].Detail != "/opt/homebrew/sbin/mosquitto" || res[1].Status != PrereqStatusOK {
		t.Fatalf("unexpected sbin results: %+v", res)
	}
	if shellCalls != 0 || brewCalls != 0 {
		t.Fatalf("expected no shell or brew probes when binaries found in LookPath/sbin, got shell=%d brew=%d", shellCalls, brewCalls)
	}

	// 2. Multiple binaries missing from LookPath and static dirs fall back to ShellPath once.
	shellInst := InstalledPlugin{
		Manifest: Manifest{
			Name: "big-boi-home",
			Prerequisites: []PrerequisiteSpec{
				{ID: "mosquitto", Kind: PrereqKindBinary, Name: "mosquitto", OS: []string{"darwin"}},
				{ID: "node", Kind: PrereqKindBinary, Name: "node", OS: []string{"darwin"}},
				{ID: "npm", Kind: PrereqKindBinary, Name: "npm", OS: []string{"darwin"}},
			},
		},
	}
	res = CheckPrerequisites(t.Context(), shellInst, PrereqCheckOpts{
		GOOS:    "darwin",
		Passive: true,
		LookPath: func(string) (string, error) {
			return "", notFound
		},
		StatPath: func(p string) (os.FileInfo, error) {
			switch p {
			case "/opt/homebrew/sbin/mosquitto", nvmBin + "/node", nvmBin + "/npm":
				return fakeFileInfo{name: filepath.Base(p)}, nil
			default:
				return nil, os.ErrNotExist
			}
		},
		ShellPath: func(context.Context) (string, error) {
			shellCalls++
			return " " + nvmBin + " :/other/bin", nil
		},
	})
	if len(res) != 3 ||
		res[0].Status != PrereqStatusOK || res[0].Detail != "/opt/homebrew/sbin/mosquitto" ||
		res[1].Status != PrereqStatusOK || res[1].Detail != nvmBin+"/node" ||
		res[2].Status != PrereqStatusOK || res[2].Detail != nvmBin+"/npm" {
		t.Fatalf("unexpected shell fallback results: %+v", res)
	}
	if shellCalls != 1 {
		t.Fatalf("expected ShellPath to be called once, got %d", shellCalls)
	}
}
