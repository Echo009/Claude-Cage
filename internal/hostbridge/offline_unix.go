//go:build darwin || linux

package hostbridge

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Resolve the shell inside the sandbox. Do not let a caller-controlled PATH
// select the launcher or a helper that runs before isolation takes effect.
func offlineCommand(command, shell, project string) (*exec.Cmd, error) {
	if project == "/" || !filepath.IsAbs(project) {
		return nil, errors.New("offline commands require a non-root project directory")
	}
	var program string
	switch shell {
	case "":
		program = userShell()
	case "bash", "sh", "zsh":
		program = "/bin/" + shell
	default:
		return nil, errors.New("unsupported offline shell")
	}
	if !filepath.IsAbs(program) {
		return nil, errors.New("offline shell must have an absolute path")
	}
	cmd, err := sandboxCommand(project, program, command)
	if err != nil {
		return nil, err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}
