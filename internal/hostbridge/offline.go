package hostbridge

import (
	"errors"
	"os/exec"
	"strings"
)

// Offline is chosen at registration, never from MCP input. Prepare the process
// before queueing it so a job cannot lose its policy or prepare twice.
func (c Command) prepare(command, shell, dir, project string, extra map[string]string) (*exec.Cmd, error) {
	if !c.Offline {
		cmd, err := shellCommand(command, shell)
		if err != nil {
			return nil, err
		}
		cmd.Env = mergeEnv(cmd.Env, extra)
		cmd.Dir = dir
		return cmd, nil
	}
	if project == "" {
		return nil, errors.New("offline commands require a shared project directory; use built-in Bash for other tasks")
	}
	// Do not run a login shell to discover PATH before entering the sandbox.
	// The launcher itself must not load code supplied via the command environment.
	env := []string{}
	for _, pair := range baseEnv() {
		key, _, _ := strings.Cut(pair, "=")
		switch key {
		case "HOME", "USER", "LOGNAME", "PATH", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TMPDIR", "SHELL":
			env = append(env, pair)
		}
	}
	for k := range extra {
		if strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_") || strings.HasPrefix(k, "_RLD") || k == "GCONV_PATH" || k == "GLIBC_TUNABLES" || k == "LOCPATH" || k == "NLSPATH" {
			return nil, errors.New("loader settings are unavailable for offline commands")
		}
	}
	cmd, err := offlineCommand(command, shell, project)
	if err != nil {
		return nil, err
	}
	cmd.Dir = dir
	cmd.Env = mergeEnv(env, extra)
	return cmd, nil
}
