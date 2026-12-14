package assistant

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func localCodeSecretNames() []string {
	return []string{
		"rpc.token",
		"assistant.db",
		"assistant.db-wal",
		"assistant.db-shm",
		"assistant.db-journal",
		"assistant.json",
		"assistant-policy.json",
		"agents.json",
		"slacker.json",
		"slacker.db",
		"slacker.db-wal",
		"slacker.db-shm",
		"slacker.db-journal",
		"agents.db",
		"agents.db-wal",
		"agents.db-shm",
		"agents.db-journal",
		"memory.db",
		"memory.db-wal",
		"memory.db-shm",
		"memory.db-journal",
		"events.db",
		"events.db-wal",
		"events.db-shm",
		"events.db-journal",
		"op-service-account.token",
		"admin.token",
		"edge.token",
		"assistant-approval.key",
		"assistant-rpc.token",
		"ca.key",
		"identity.key",
		"edge-session.key",
		"ssh-user-ca",
		"ssh-user-ca.pub",
		"auth.json",
		"proxy.json",
		"fleet.db",
		"fleet.db-wal",
		"fleet.db-shm",
		"fleet.db-journal",
		"sandbox.sock",
		"assistant.sock",
		"fleet-rpc.sock",
	}
}

func localCodeSecretSubdirs() []string {
	return []string{"pki", "tls", "plugins"}
}

func isWorkDirInside(workDir, dir string) bool {
	if strings.TrimSpace(workDir) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	wdClean, wdResolved := canonicalizeHostPath(workDir)
	dClean, dResolved := canonicalizeHostPath(dir)
	return isPathEqualOrUnder(wdClean, dClean) ||
		(wdResolved != "" && dResolved != "" && isPathEqualOrUnder(wdResolved, dResolved))
}

func appendLocalCodeSecretShield(b *strings.Builder, opts LocalExecOpts) {
	// Secret Shield: always prevent scripts from reading or mutating sensitive state/tokens/sockets/ssh keys.
	var deniedLiterals []string
	var deniedSubpaths []string
	if strings.TrimSpace(opts.StateRoot) != "" {
		for _, name := range localCodeSecretNames() {
			deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(opts.StateRoot, name))
		}
		for _, sub := range localCodeSecretSubdirs() {
			deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, filepath.Join(opts.StateRoot, sub))
		}
	}
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, sock)
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(filepath.Dir(sock), "assistant.sock"))
	}
	for _, home := range []string{paths.HomeForUser(""), func() string { h, _ := os.UserHomeDir(); return h }()} {
		if h := strings.TrimSpace(home); h != "" && h != "/" {
			deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, filepath.Join(h, ".ssh"))
			deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, filepath.Join(h, ".gnupg"))
			homeFleet := filepath.Join(h, ".fleet")
			if !isWorkDirInside(opts.WorkDir, homeFleet) {
				deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, homeFleet)
			}
		}
	}
	b.WriteString("(deny file-read* file-write* (with no-report)\n")
	for _, p := range deniedLiterals {
		fmt.Fprintf(b, "  (literal %s)\n", sbQuote(p))
	}
	for _, d := range deniedSubpaths {
		fmt.Fprintf(b, "  (subpath %s)\n", sbQuote(d))
	}
	b.WriteString("  (regex #\"/(assistant|fleet-rpc|sandbox)\\.sock$\")\n")
	b.WriteString("  (regex #\"/\\.(ssh|gnupg)(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.fleet(-assistant)?/(op-service-account\\.token|admin\\.token|edge\\.token|assistant-approval\\.key|assistant-rpc\\.token|rpc\\.token|slacker\\.json|ca\\.key|identity\\.key|edge-session\\.key|ssh-user-ca(\\.pub)?|auth\\.json|proxy\\.json|assistant-policy\\.json|agents\\.json|(fleet|assistant|slacker|agents|memory|events)\\.db(-wal|-shm|-journal)?|assistant\\.json|sandbox\\.sock|(pki|tls|plugins)(/.*)?)$\")\n")
	b.WriteString(")\n")
}
