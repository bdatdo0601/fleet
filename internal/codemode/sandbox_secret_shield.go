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

func sensitiveHomeSubdirs() []string {
	return []string{
		".ssh",
		".gnupg",
		".aws",
		".kube",
		".docker",
		".fleet",
		".fleet-assistant",
		filepath.Join(".config", "gh"),
		filepath.Join(".config", "gcloud"),
		filepath.Join(".config", "op"),
	}
}

func sensitiveHomeFiles() []string {
	return []string{
		".netrc",
		".git-credentials",
		".npmrc",
		".pypirc",
	}
}

func candidateHomeDirs(stateRoot string) []string {
	var raw []string
	if h := strings.TrimSpace(paths.HomeForUser("")); h != "" && h != "/" {
		raw = append(raw, h)
	}
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" && h != "/" {
		raw = append(raw, h)
	}
	if sr := strings.TrimSpace(stateRoot); sr != "" {
		base := filepath.Base(filepath.Clean(sr))
		if strings.HasPrefix(base, ".fleet") {
			if parent := filepath.Dir(filepath.Clean(sr)); parent != "" && parent != "/" && parent != "." {
				raw = append(raw, parent)
			}
		}
	}
	var out []string
	for _, h := range raw {
		out = appendResolvedPathVariants(out, h)
	}
	return out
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
	for _, h := range candidateHomeDirs(opts.StateRoot) {
		for _, sub := range sensitiveHomeSubdirs() {
			p := filepath.Join(h, sub)
			if !isWorkDirInside(opts.WorkDir, p) {
				deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, p)
			}
		}
		for _, name := range sensitiveHomeFiles() {
			deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(h, name))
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
	b.WriteString("  (regex #\"/\\.(ssh|gnupg|aws|kube|docker)(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.config/(gh|gcloud|op)(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.(netrc|git-credentials|npmrc|pypirc)$\")\n")
	b.WriteString("  (regex #\"/\\.fleet(-assistant)?/(op-service-account\\.token|admin\\.token|edge\\.token|assistant-approval\\.key|assistant-rpc\\.token|rpc\\.token|slacker\\.json|ca\\.key|identity\\.key|edge-session\\.key|ssh-user-ca(\\.pub)?|auth\\.json|proxy\\.json|assistant-policy\\.json|agents\\.json|(fleet|assistant|slacker|agents|memory|events|toolplane)\\.db(-wal|-shm|-journal)?|assistant\\.json|sandbox\\.sock|(pki|tls|plugins|toolplane)(/.*)?)$\")\n")
	b.WriteString(")\n")
}
