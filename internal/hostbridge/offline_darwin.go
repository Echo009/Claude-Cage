package hostbridge

import "os/exec"

// The shell and descendants inherit the profile. Keep the path out of the
// profile source, including when it contains quotes or parentheses.
const offlineProfile = `(version 1)
(allow default)
(deny network*)
(deny mach-lookup)
(deny appleevent-send)
(deny process-exec (literal "/usr/bin/open"))
(deny file-write*)
(allow file-write* (subpath (param "PROJECT")) (literal "/dev/null"))`

func sandboxCommand(project, program, command string) (*exec.Cmd, error) {
	return exec.Command("/usr/bin/sandbox-exec", "-D", "PROJECT="+project, "-p", offlineProfile, program, "-c", command), nil
}
