// Package mcp implements the stateless stdio-to-node.sock MCP bridge for agent harnesses.
package mcp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/hooks"
	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	maxMCPRequestBytes     = 4 * 1024 * 1024
	maxConcurrentToolCalls = 16
	defaultBridgeRetry     = 2500 * time.Millisecond
)

// BridgeOpts configures RunBridge.
type BridgeOpts struct {
	Harness      string
	SocketPath   string
	Stdin        io.Reader
	Stdout       io.Writer
	CWD          string
	PPID         int
	RetryTimeout time.Duration
}

type rpcEnvelope struct {
	ID any `json:"id"`
}

type rpcErrorResp struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func makeBridgeErrorResp(id any, code int, msg string) []byte {
	resp := rpcErrorResp{
		JSONRPC: "2.0",
		ID:      id,
		Error: &struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: code, Message: msg},
	}
	b, _ := json.Marshal(resp)
	return b
}

func readLineBounded(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			return nil, true, err
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, false, err
		}
	}
}

func forwardToNodeSocket(ctx context.Context, hc *http.Client, payload []byte, opts BridgeOpts, retryTimeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(retryTimeout)
	backoff := 50 * time.Millisecond
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node/mcp/rpc", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Fleet-Harness", opts.Harness)
		req.Header.Set("X-Fleet-CWD", opts.CWD)
		req.Header.Set("X-Fleet-PPID", strconv.Itoa(opts.PPID))

		resp, err := hc.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxMCPRequestBytes+1))
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode < 500 {
				return bytes.TrimSpace(body), nil
			}
			if readErr != nil {
				err = readErr
			} else {
				err = fmt.Errorf("fleet node returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil, err
		}
		wait := min(backoff, rem)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		backoff = min(backoff*2, 400*time.Millisecond)
	}
}

// RunBridge forwards newline-delimited MCP JSON-RPC requests from stdin to `fleet node` over node.sock.
func RunBridge(opts BridgeOpts) (int, error) {
	if !paths.ValidHarness(opts.Harness) {
		return 1, fmt.Errorf("unknown harness %q", opts.Harness)
	}
	stdin := cmp.Or(opts.Stdin, io.Reader(os.Stdin))
	stdout := cmp.Or(opts.Stdout, io.Writer(os.Stdout))
	sockPath := cmp.Or(strings.TrimSpace(opts.SocketPath), paths.NodeSocketPath())
	if opts.PPID <= 0 {
		if opts.Harness == "claude" {
			opts.PPID = hooks.ClaudeProcessPID()
		} else {
			opts.PPID = os.Getppid()
		}
	}
	if opts.CWD == "" {
		opts.CWD, _ = os.Getwd()
	}
	retryTimeout := opts.RetryTimeout
	if retryTimeout <= 0 {
		retryTimeout = defaultBridgeRetry
	}

	hc := &http.Client{
		Timeout: 135 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		},
	}

	var writeMu sync.Mutex
	writeLine := func(b []byte) {
		if len(b) == 0 {
			return
		}
		writeMu.Lock()
		_, _ = stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup

	br := bufio.NewReader(stdin)
	for {
		line, tooLong, err := readLineBounded(br, maxMCPRequestBytes)
		if tooLong {
			writeLine(makeBridgeErrorResp(nil, -32700, "request exceeds maximum line size"))
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var env rpcEnvelope
			if json.Unmarshal(trimmed, &env) != nil {
				writeLine(makeBridgeErrorResp(nil, -32700, "parse error"))
			} else if env.ID != nil {
				payload := append([]byte(nil), trimmed...)
				select {
				case sem <- struct{}{}:
					wg.Add(1)
					go func(reqBytes []byte, id any) {
						defer wg.Done()
						defer func() { <-sem }()
						respBytes, fwdErr := forwardToNodeSocket(ctx, hc, reqBytes, opts, retryTimeout)
						if fwdErr != nil {
							writeLine(makeBridgeErrorResp(id, -32000, fmt.Sprintf("fleet node unavailable (%s): %v", sockPath, fwdErr)))
							return
						}
						writeLine(respBytes)
					}(payload, env.ID)
				case <-ctx.Done():
				}
			}
		}
		if err != nil {
			break
		}
	}
	wg.Wait()
	return 0, nil
}
