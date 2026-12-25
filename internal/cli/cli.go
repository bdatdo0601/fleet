// Package cli implements the `fleet` command-line interface.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/server"
	"github.com/bdatdo0601/fleet/internal/version"
)

func usageText() string {
	return `usage: fleet <command> [options]

Commands:
  init            (lighthouse, once) create CA + registry, start services
  setup           modular 3-layer onboarding (status|core|assistant|plugin)
  join            (new Mac) request to join, then paste the approval
  approve         (admin) approve a pasted join request
  approve-mobile  (admin) issue a Mobile Nebula config or QR/cert for a phone/tablet
  ls              (admin) list devices
  revoke          (admin) revoke a device
  recover         (remote recovery) request, approve, or apply a recovery cert block
  cert            (admin) renew device certs without blocklisting or list expiring certs
  rex             (Passkey-gated) connect to remote Mac Rex terminal over yamux tunnel
  vnc             (Passkey-gated) connect to remote Mac Screen Sharing over leased yamux tunnel
  vnc-agent       (boot LaunchDaemon) serve loopback-only leased VNC tunnels
  isolate-lighthouse (root) set up _fleet-hub/_fleet-plugins users and migrate state
  lockdown        (admin) toggle ssh_vnc_disabled and tls_enforced hardening flags
  auth            configure or inspect core edge OIDC SSO and CLI sessions
  ssh-login       request an ephemeral SSH user certificate from Fleet CA
  set             (admin) change a device's group (re-signs its cert)
  set-profile     (admin) change a device's trust profile (personal|work)
  set-tags        (admin) manage a device's node tags for MCP/skill targeting
  sync            (root, launchd) pull config/certs/revocations and signed binary updates
  sync-owner      (internal) owner half of sync, run by root sync as the machine owner
  release         manage release trust anchor, signing keys, token, check, or CI signing (init-trust|keygen|set-token|sign|check)
  serve           (lighthouse, launchd) run the API
  edge            (lighthouse, root launchd) run HTTPS :443 proxy & private mesh DNS :53
  ddns            (lighthouse) keep the public DNS name pointed at home
  proxy           (lighthouse) manage DDoS-protected Lightsail/WireGuard UDP proxy
  tls             (lighthouse/admin) manage Let's Encrypt HTTPS cert & private mesh DNS
  status          show this machine's fleet status
  node            run or manage the per-Mac fleet node session daemon (install|start|stop|status|logs)
  browser         manage the shared prompt-free agent Chrome supervised by fleet node
  agents          list, inspect, follow-up, ask, spawn, or close AI agent sessions across the fleet
  usage           show quota and usage status across claude, codex, and antigravity
  session         manage detached Claude, Antigravity (agy), and Codex sessions
  events          list, tail, or emit authoritative Fleet events
  assistant       always-on lighthouse personal assistant, vault skills & approvals
  memory          manage shared fleet agent memory and LLM curation
  style           manage and install the shared communication style guide
  mcp             manage skills and lifecycle hooks for claude, codex, and antigravity
  tools           manage Tool Plane Skill Packs, Cedar policies, grants, accounts, and approvals
  plugin          manage installed Fleet plugins (install|list|doctor|remove)
  agent-hook      (internal) handle a harness lifecycle hook
  version         print fleet version
`
}

func dispatchCommand(cmd string, rest []string, cio *IO) (bool, error) {
	if cmd == "version" || cmd == "--version" || cmd == "-V" {
		if err := parseFlagsNoPositional("version", rest); err != nil {
			return true, err
		}
		cio.printf("%s\n", version.String())
		return true, nil
	}
	if cmd == "serve" {
		if err := parseFlagsNoPositional("serve", rest); err != nil {
			return true, err
		}
		return true, server.Serve(paths.APIPort(), "")
	}
	handlers := map[string]func([]string, *IO) error{
		"init":               cmdInit,
		"setup":              cmdSetup,
		"join":               cmdJoin,
		"approve":            cmdApprove,
		"approve-mobile":     cmdApproveMobile,
		"ls":                 cmdLS,
		"revoke":             cmdRevoke,
		"recover":            cmdRecover,
		"cert":               cmdCert,
		"rex":                cmdRex,
		"vnc":                cmdVNC,
		"vnc-agent":          cmdVNCAgent,
		"isolate-lighthouse": cmdIsolateLighthouse,
		"lockdown":           cmdLockdown,
		"auth":               cmdAuth,
		"ssh-login":          cmdSSHLogin,
		"set":                cmdSet,
		"set-profile":        cmdSetProfile,
		"set-tags":           cmdSetTags,
		"sync":               cmdSync,
		"sync-owner":         cmdSyncOwner,
		"release":            cmdRelease,
		"status":             cmdStatus,
		"node":               cmdNode,
		"browser":            cmdBrowser,
		"ddns":               cmdDDNS,
		"proxy":              cmdProxy,
		"tls":                cmdTLS,
		"edge":               cmdEdge,
		"agents":             cmdAgents,
		"events":             cmdEvents,
		"usage":              cmdUsage,
		"statusline":         cmdStatusLine,
		"session":            cmdSession,
		"assistant":          cmdAssistant,
		"memory":             cmdMemory,
		"style":              cmdStyle,
		"mcp":                cmdMCP,
		"tools":              cmdTools,
		"plugin":             cmdPlugin,
		"plugin-runtime":     cmdPluginRuntime,
		"agent-hook":         cmdAgentHook,
	}
	fn, ok := handlers[cmd]
	if !ok {
		return false, nil
	}
	return true, fn(rest, cio)
}

// Run dispatches CLI args using cio and returns an exit code (0 on success).
func Run(args []string, cio *IO) int {
	if cio == nil {
		cio = defaultIO()
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(cio.Stdout, usageText())
		return 0
	}
	if args[0] == "sandbox-relay" {
		return assistant.RunSandboxRelay(args[1:])
	}
	ok, err := dispatchCommand(args[0], args[1:], cio)
	if !ok {
		_, _ = fmt.Fprintf(cio.Stderr, "error: unknown command %q\n\n%s", args[0], usageText())
		return 2
	}
	if err != nil {
		if helpErr, isHelp := errors.AsType[flagHelpError](err); isHelp {
			if helpErr.name != "" {
				_, _ = fmt.Fprintf(cio.Stdout, "usage: fleet %s [options]\n", helpErr.name)
			}
			_, _ = io.WriteString(cio.Stdout, helpErr.defaults)
			return 0
		}
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(cio.Stdout, usageText())
			return 0
		}
		_, _ = fmt.Fprintf(cio.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

// Main is the binary entry point returning the process exit code.
func Main(args []string) int {
	if os.Geteuid() == 0 {
		// A root fleet process must never resolve a command from a user-writable directory
		// (sudo on macOS keeps the caller's PATH, which usually starts with /opt/homebrew/bin).
		_ = os.Setenv("PATH", paths.RootPathEnv)
	}
	return Run(args, defaultIO())
}
