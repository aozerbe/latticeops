//go:build windows

package mcpcodemode

import (
	"os"
	"os/exec"
)

func sandboxEnv(tmpDir string) []string {
	env := []string{
		"NODE_OPTIONS=",
		"TEMP=" + tmpDir,
		"TMP=" + tmpDir,
	}
	if path := os.Getenv("PATH"); path != "" {
		env = append(env, "PATH="+path)
	}
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		env = append(env, "SystemRoot="+sysRoot)
	}
	return env
}

func setSandboxSysProcAttr(_ *exec.Cmd) {}

func killSandboxProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
