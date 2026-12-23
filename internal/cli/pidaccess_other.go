//go:build !windows

package cli

// unmanageable has no integrity levels to compare outside Windows; a sudo
// session mixed with a user session is a different shape and stays out of
// scope here.
func unmanageable(pid int) bool {
	return false
}
