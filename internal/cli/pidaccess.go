package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// unmanageableVMPIDs lists the VM's recorded process IDs that are alive but
// cannot be managed by this context: ha.pid and qemu.pid in the instance's
// Lima directory.
func unmanageableVMPIDs(limaHome, name string) []int {
	var pids []int
	for _, base := range []string{"ha.pid", "qemu.pid"} {
		b, err := os.ReadFile(filepath.Join(limaHome, name, base))
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 0 {
			continue
		}
		if unmanageable(pid) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func pidList(pids []int) string {
	parts := make([]string, len(pids))
	for i, pid := range pids {
		parts[i] = strconv.Itoa(pid)
	}
	return strings.Join(parts, ", ")
}
