//go:build !windows

package reversesshfs

import "os"

// KeepFullSpeed does nothing: only Windows throttles processes without a window.
func KeepFullSpeed(*os.Process) {}
