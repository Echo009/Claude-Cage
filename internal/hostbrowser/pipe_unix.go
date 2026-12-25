//go:build !windows

package hostbrowser

import (
	"os"
	"os/exec"
)

// Juggler uses descriptor 3 for input and 4 for output on macOS and Linux.
func startWithPipes(cmd *exec.Cmd, read, write *os.File) error {
	cmd.ExtraFiles = []*os.File{read, write}
	return cmd.Start()
}
