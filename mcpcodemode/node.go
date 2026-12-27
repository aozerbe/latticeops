package mcpcodemode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	EnvNodeBin     = "LATTICEOPS_MCP_NODE_BIN"
	MinNodeMajor   = 26
	nodeProbeLimit = 3 * time.Second
)

// ResolveNodeBinary finds a Node.js >= 26 executable for the --permission
// sandbox. It checks LATTICEOPS_MCP_NODE_BIN first (fail-closed if set to an
// invalid or <26 binary), then /usr/bin/node, then PATH entries while skipping
// older runtimes such as /opt/node22/bin/node (v22.23.5).
func ResolveNodeBinary(ctx context.Context) (string, string, error) {
	if explicit := strings.TrimSpace(os.Getenv(EnvNodeBin)); explicit != "" {
		ver, major, err := probeNodeVersion(ctx, explicit)
		if err != nil {
			return "", "", fmt.Errorf("%s=%q is unusable: %w", EnvNodeBin, explicit, err)
		}
		if major < MinNodeMajor {
			return "", "", fmt.Errorf("%s=%q is %s (major %d < %d required for --permission net/fs sandbox)",
				EnvNodeBin, explicit, ver, major, MinNodeMajor)
		}
		return explicit, ver, nil
	}

	candidates := []string{"/usr/bin/node"}
	if pathEnv := os.Getenv("PATH"); pathEnv != "" {
		for _, dir := range filepath.SplitList(pathEnv) {
			if dir == "" {
				continue
			}
			candidates = append(candidates, filepath.Join(dir, "node"))
		}
	}

	seen := map[string]bool{}
	var skipped []string
	for _, cand := range candidates {
		cleaned := filepath.Clean(cand)
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
			cleaned = resolved
		}
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		info, err := os.Stat(cleaned)
		if err != nil || info.IsDir() {
			continue
		}
		ver, major, err := probeNodeVersion(ctx, cleaned)
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s (%v)", cand, err))
			continue
		}
		if major < MinNodeMajor {
			skipped = append(skipped, fmt.Sprintf("%s (%s < v%d)", cand, ver, MinNodeMajor))
			continue
		}
		return cleaned, ver, nil
	}

	if len(skipped) == 0 {
		return "", "", fmt.Errorf("no Node.js >= v%d binary found in /usr/bin/node or PATH; set %s", MinNodeMajor, EnvNodeBin)
	}
	return "", "", fmt.Errorf("no Node.js >= v%d binary found for mcp_exec --permission sandbox (skipped: %s); set %s",
		MinNodeMajor, strings.Join(skipped, ", "), EnvNodeBin)
}

func probeNodeVersion(ctx context.Context, bin string) (string, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pctx, cancel := context.WithTimeout(ctx, nodeProbeLimit)
	defer cancel()
	out, err := exec.CommandContext(pctx, bin, "--version").Output()
	if err != nil {
		return "", 0, err
	}
	ver := strings.TrimSpace(string(out))
	major, err := parseNodeMajor(ver)
	if err != nil {
		return ver, 0, err
	}
	return ver, major, nil
}

func parseNodeMajor(ver string) (int, error) {
	s := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	if i := strings.IndexByte(s, '.'); i > 0 {
		s = s[:i]
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("unrecognized node version %q", ver)
	}
	return n, nil
}
