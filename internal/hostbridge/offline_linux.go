package hostbridge

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// A network namespace alone still exposes filesystem sockets, including
// resolvers and service managers. Block socket creation and calls that can
// reach named peers through a socketpair. Keep pipes and local pairs usable.
func offlineFilter() ([]unix.SockFilter, error) {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return nil, errors.New("offline commands require Linux amd64 or arm64")
	}
	deny := unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)}
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4}, // seccomp_data.arch
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: arch, Jt: 1}, deny,
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},                        // seccomp_data.nr
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: 0x40000000, Jf: 1}, deny, // x32
	}
	for _, nr := range []uint32{unix.SYS_SOCKET, unix.SYS_CONNECT, unix.SYS_SENDTO, unix.SYS_SENDMSG, unix.SYS_SENDMMSG, unix.SYS_IO_URING_SETUP} {
		filter = append(filter, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr, Jf: 1}, deny)
	}
	return append(filter, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW}), nil
}

// bubblewrap exits before exec if namespace or filter setup fails.
func sandboxCommand(project, program, command string) (*exec.Cmd, error) {
	filter, err := offlineFilter()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// The fixed filter is smaller than PIPE_BUF. No writer goroutine survives
	// cancellation or a launcher that is missing from the host.
	err = binary.Write(w, binary.NativeEndian, filter)
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	cmd := exec.Command("/usr/bin/bwrap", "--unshare-all", "--die-with-parent", "--new-session",
		"--cap-drop", "ALL", "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev",
		"--tmpfs", "/run", "--bind", project, project, "--seccomp", "3", "--", program, "-c", command)
	cmd.ExtraFiles = []*os.File{r}
	return cmd, nil
}
