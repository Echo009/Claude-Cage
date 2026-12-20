//go:build !darwin && !linux

package hostbridge

import (
	"errors"
	"os/exec"
)

// Windows process groups account for child lifetime, not network access.
// Do not start an ordinary shell when no isolation backend is available.
func offlineCommand(_, _, _ string) (*exec.Cmd, error) {
	return nil, errors.New("offline host commands are unavailable on this platform; use built-in Bash")
}
