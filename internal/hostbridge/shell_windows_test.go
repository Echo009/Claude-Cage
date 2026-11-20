//go:build windows

package hostbridge

import (
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsShellAndKillCommandsHideWindow(t *testing.T) {
	cases := []struct {
		name string
		cmd  *exec.Cmd
	}{
		{name: "shellCommand", cmd: shellCommand("Write-Output ok")},
		{name: "killTreeCommand", cmd: killTreeCommand(1234)},
		{name: "hideWindow", cmd: func() *exec.Cmd {
			c := exec.Command("cmd.exe", "/c", "echo", "ok")
			hideWindow(c)
			return c
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cmd.SysProcAttr == nil || !tc.cmd.SysProcAttr.HideWindow || tc.cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
				t.Fatalf("expected hidden console attributes, got %+v", tc.cmd.SysProcAttr)
			}
		})
	}
}
