package cli

import (
	"errors"

	"golang.org/x/sys/windows"
)

// unmanageable reports whether the process pid is alive but cannot be opened
// for termination by this context. A same-user limited query always opens, so
// the stronger open denied while the limited one works is the integrity-level
// gap of a tree a higher-privilege terminal left behind. Lima's start stops
// such a tree first and dies on it with a bare "OpenProcess: Access is
// denied.", so the start path asks here before it lets Lima try.
func unmanageable(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// Another account or a protected process: just as unmanageable, and
		// not a dead PID (an exited one reports INVALID_PARAMETER or opens).
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil || code != 259 { // STILL_ACTIVE
		return false
	}
	strong, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	windows.CloseHandle(strong)
	return false
}
