//go:build windows

package hostbridge

import (
	"os/exec"
	"strconv"

	"github.com/sylvinus/agent-vm/internal/host"
)

func shellCommand(command string) *exec.Cmd {
	cmd := exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command)
	host.HideCommandWindow(cmd)
	return cmd
}

// userEnv is the environment for programs run on the user's behalf, without
// the application's own variables. Windows gives a desktop application the
// same PATH as a terminal.
func userEnv() []string { return baseEnv() }

// lookProgram leaves name for exec to find: programs get this process's own
// PATH here, so the two agree.
func lookProgram(name string, _ []string) string { return name }

// hideWindow keeps a console program from opening a window of its own: the
// application has no console for it to share.
func hideWindow(cmd *exec.Cmd) {
	host.HideCommandWindow(cmd)
}

func killTreeCommand(pid int) *exec.Cmd {
	kill := exec.Command("taskkill.exe", "/T", "/F", "/PID", strconv.Itoa(pid))
	host.HideCommandWindow(kill)
	return kill
}

func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if killTreeCommand(cmd.Process.Pid).Run() != nil {
		_ = cmd.Process.Kill()
	}
}
