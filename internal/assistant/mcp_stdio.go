package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func mcpHostPathEnv(basePath, home string) string {
	var extra []string
	if home != "" {
		extra = append(extra,
			filepath.Join(home, ".local", "bin"),
			"/opt/homebrew/bin",
			"/usr/local/bin",
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".asdf", "shims"),
			filepath.Join(home, "Library", "pnpm"),
			filepath.Join(home, ".npm-global", "bin"),
		)
		for _, glob := range []string{
			filepath.Join(home, ".nvm", "versions", "node", "*", "bin"),
			filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin"),
		} {
			if matches, err := filepath.Glob(glob); err == nil && len(matches) > 0 {
				sort.Strings(matches)
				extra = append(extra, matches[len(matches)-1])
			}
		}
	}
	return paths.MergePathEnv(basePath, strings.Join(extra, string(os.PathListSeparator)), paths.StandardPathEnv)
}

func resolveMCPCommand(command, pathEnv string) string {
	if strings.ContainsRune(command, os.PathSeparator) {
		return command
	}
	for dir := range strings.SplitSeq(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, command)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return cand
		}
	}
	return command
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func mcpAllowedParentEnvKey(key string) bool {
	switch key {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TERM", "COLORTERM", "LANG",
		"TMPDIR", "TEMP", "TMP", "PWD", "SHLVL",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy":
		return true
	}
	return strings.HasPrefix(key, "LC_") ||
		strings.HasPrefix(key, "XDG_") ||
		strings.HasPrefix(key, "GO_WANT_") ||
		strings.HasPrefix(key, "TEST_MCP_")
}

func filteredMCPParentEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if ok && mcpAllowedParentEnvKey(k) {
			out = append(out, kv)
		}
	}
	return out
}

func (c *mcpClientConn) startStdioLocked(ctx context.Context, opReader OPReaderFunc) error {
	if strings.TrimSpace(c.cfg.Command) == "" {
		return errors.New("MCP command is empty")
	}
	home, _ := os.UserHomeDir()
	effectivePath := mcpHostPathEnv(os.Getenv("PATH"), home)
	if customPath := strings.TrimSpace(c.cfg.Env["PATH"]); customPath != "" {
		effectivePath = paths.MergePathEnv(customPath, effectivePath)
	}
	resolvedCmd := resolveMCPCommand(c.cfg.Command, effectivePath)
	cmd := exec.Command(resolvedCmd, c.cfg.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := setEnvVar(filteredMCPParentEnv(), "PATH", effectivePath)
	for k, v := range c.cfg.Env {
		if k == "PATH" {
			continue
		}
		env = setEnvVar(env, k, v)
	}
	for k, ref := range c.cfg.EnvRefs {
		val, err := opReader(ctx, ref)
		if err != nil {
			return fmt.Errorf("resolve %s for MCP %s: %w", k, c.cfg.Name, err)
		}
		env = setEnvVar(env, k, val)
	}
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stdout = wPipe
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = rPipe.Close()
		_ = wPipe.Close()
		return err
	}
	_ = wPipe.Close()
	c.cmd = cmd
	c.stdin = stdin
	c.stdout = rPipe
	c.reader = bufio.NewReader(rPipe)
	c.started = true
	return nil
}

func (c *mcpClientConn) writeFrameLocked(payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = c.stdin.Write(b)
	return err
}

func (c *mcpClientConn) notifyLocked(ctx context.Context, opReader OPReaderFunc, method string) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if c.cfg.Transport == "http" {
		_, err := c.httpPostLocked(ctx, opReader, msg, 0, nil)
		return err
	}
	return c.writeFrameLocked(msg)
}

type stdioReadResult struct {
	line []byte
	err  error
}

func readBoundedStdioLine(reader *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := reader.ReadSlice('\n')
		if len(buf) == 0 && err == nil {
			out := make([]byte, len(frag))
			copy(out, frag)
			return out, nil
		}
		if len(buf)+len(frag) > maxBytes {
			return nil, fmt.Errorf("MCP stdio message exceeded %d bytes", maxBytes)
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

func (c *mcpClientConn) readStdioLineLocked(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		c.resetStdioLocked()
		return nil, err
	}
	reader := c.reader
	if reader == nil {
		c.resetStdioLocked()
		return nil, errors.New("MCP stdio reader closed")
	}
	ch := make(chan stdioReadResult, 1)
	go func() {
		line, err := readBoundedStdioLine(reader, mcpMaxStdioLineBytes)
		ch <- stdioReadResult{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		c.terminateStdioHandlesLocked()
		<-ch
		c.finishStdioWaitLocked()
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			c.resetStdioLocked()
			return nil, res.err
		}
		return res.line, nil
	}
}
