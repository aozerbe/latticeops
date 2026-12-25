package mcp

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxStderrBytes = 8192

type stderrBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *stderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > maxStderrBytes {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-maxStderrBytes:]...)
	}
	return len(p), nil
}

func (b *stderrBuffer) Tail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

// stdioCloser shuts down a spawned MCP server process group and its pipes.
type stdioCloser struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stdin  io.Closer
	waitCh chan struct{}
}

func (s *stdioCloser) Close() error {
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		killProcessGroup(s.cmd.Process)
	}
	if s.waitCh != nil {
		select {
		case <-s.waitCh:
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

func mergeEnv(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return nil
	}
	normKey := func(k string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(k)
		}
		return k
	}
	order := make([]string, 0, len(base)+len(overrides))
	vals := make(map[string]string, len(base)+len(overrides))
	rawKeys := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		nk := normKey(k)
		if _, seen := vals[nk]; !seen {
			order = append(order, nk)
			rawKeys[nk] = k
		}
		vals[nk] = v
	}
	overrideKeys := make([]string, 0, len(overrides))
	for k := range overrides {
		overrideKeys = append(overrideKeys, k)
	}
	sort.Strings(overrideKeys)
	for _, k := range overrideKeys {
		nk := normKey(k)
		if _, seen := vals[nk]; !seen {
			order = append(order, nk)
		}
		rawKeys[nk] = k
		vals[nk] = overrides[k]
	}
	out := make([]string, 0, len(order))
	for _, nk := range order {
		out = append(out, rawKeys[nk]+"="+vals[nk])
	}
	return out
}

// NewStdioClient spawns an MCP server as a subprocess, performs the handshake,
// and returns a connected Client (FR-10.1). Call Close to terminate it.
//
// env holds extra environment variables (e.g. API tokens an MCP server needs)
// applied on top of the parent process environment; pass nil for none.
func NewStdioClient(ctx context.Context, server, command string, env map[string]string, args ...string) (*Client, error) {
	procCtx, procCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, command, args...)
	setProcessGroup(cmd)
	if merged := mergeEnv(os.Environ(), env); merged != nil {
		cmd.Env = merged
	}
	stderr := &stderrBuffer{}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		procCancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		procCancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		procCancel()
		return nil, err
	}
	waitCh := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitCh)
	}()
	conn := newConn(stdout, stdin)
	conn.stderr = stderr.Tail
	c := &Client{
		server: server,
		conn:   conn,
		closer: &stdioCloser{cmd: cmd, cancel: procCancel, stdin: stdin, waitCh: waitCh},
	}
	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		if tail := stderr.Tail(); tail != "" {
			return nil, fmt.Errorf("%w (stderr: %s)", err, tail)
		}
		return nil, err
	}
	return c, nil
}

// newClientWithConn builds a Client over an arbitrary transport (used by tests).
func newClientWithConn(ctx context.Context, server string, r io.Reader, w io.Writer, closer io.Closer) (*Client, error) {
	c := &Client{server: server, conn: newConn(r, w), closer: closer}
	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}
