package codemode

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func secretFileNames() []string {
	return []string{
		"rpc.token",
		"assistant.db", "assistant.db-wal", "assistant.db-shm", "assistant.db-journal",
		"assistant.json", "assistant-policy.json", "agents.json", "slacker.json",
		"slacker.db", "slacker.db-wal", "slacker.db-shm", "slacker.db-journal",
		"agents.db", "agents.db-wal", "agents.db-shm", "agents.db-journal",
		"memory.db", "memory.db-wal", "memory.db-shm", "memory.db-journal",
		"events.db", "events.db-wal", "events.db-shm", "events.db-journal",
		"toolplane.db", "toolplane.db-wal", "toolplane.db-shm", "toolplane.db-journal",
		"op-service-account.token", "admin.token", "edge.token",
		"assistant-approval.key", "assistant-rpc.token",
		"ca.key", "identity.key", "edge-session.key",
		"ssh-user-ca", "ssh-user-ca.pub",
		"auth.json", "proxy.json",
		"fleet.db", "fleet.db-wal", "fleet.db-shm", "fleet.db-journal",
		"sandbox.sock", "assistant.sock", "fleet-rpc.sock", "toolplane.sock",
	}
}

func secretSubdirs() []string {
	return []string{"pki", "tls", "plugins", "toolplane"}
}

func isPathEqualOrUnder(p, base string) bool {
	if p == base {
		return true
	}
	return strings.HasPrefix(p, strings.TrimSuffix(base, string(filepath.Separator))+string(filepath.Separator))
}

func isWorkDirInside(workDir, dir string) bool {
	if strings.TrimSpace(workDir) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	wdClean := filepath.Clean(workDir)
	dClean := filepath.Clean(dir)
	if isPathEqualOrUnder(wdClean, dClean) {
		return true
	}
	wdReal, err1 := filepath.EvalSymlinks(wdClean)
	dReal, err2 := filepath.EvalSymlinks(dClean)
	return err1 == nil && err2 == nil && isPathEqualOrUnder(wdReal, dReal)
}

func appendSecretShield(b *strings.Builder, opts LocalExecOpts) {
	var deniedLiterals []string
	var deniedSubpaths []string
	if strings.TrimSpace(opts.StateRoot) != "" {
		for _, name := range secretFileNames() {
			deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(opts.StateRoot, name))
		}
		for _, sub := range secretSubdirs() {
			subPath := filepath.Join(opts.StateRoot, sub)
			if !isWorkDirInside(opts.WorkDir, subPath) {
				deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, subPath)
			}
		}
	}
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		dir := filepath.Dir(sock)
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, sock)
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(dir, "assistant.sock"))
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(dir, "toolplane.sock"))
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
	b.WriteString("  (regex #\"/(assistant|fleet-rpc|toolplane|sandbox)\\.sock$\")\n")
	b.WriteString("  (regex #\"/\\.(ssh|gnupg)(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.fleet(-assistant)?/(op-service-account\\.token|admin\\.token|edge\\.token|assistant-approval\\.key|assistant-rpc\\.token|rpc\\.token|slacker\\.json|ca\\.key|identity\\.key|edge-session\\.key|ssh-user-ca(\\.pub)?|auth\\.json|proxy\\.json|assistant-policy\\.json|agents\\.json|(fleet|assistant|slacker|agents|memory|events|toolplane)\\.db(-wal|-shm|-journal)?|assistant\\.json|sandbox\\.sock|(pki|tls|plugins|toolplane)(/.*)?)$\")\n")
	b.WriteString(")\n")
}
