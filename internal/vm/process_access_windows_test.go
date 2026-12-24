package vm

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
	"golang.org/x/sys/windows"
)

// #1945: restrict only our disposable child. A limited query can still tell
// when it started, while os.FindProcess cannot open the full process handle.
func TestProcessAccessUsesInspectedOwner(t *testing.T) {
	if os.Args[len(os.Args)-1] == "wait-for-input" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessAccessUsesInspectedOwner$", "--", "wait-for-input")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	h, err := windows.OpenProcess(windows.WRITE_DAC, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	// Only the owner may query limited information and wait for exit.
	sd, err := windows.SecurityDescriptorFromString("D:P(D;;0x0400;;;WD)(A;;0x00101000;;;OW)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("LIMA_HOME", home)
	dir := filepath.Join(home, "restricted")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, filenames.LimaYAML)
	const yaml = "vmType: qemu\nimages:\n- location: /test-image\n"
	if err := os.WriteFile(config, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, filenames.HostAgentPID)
	if err := store.WritePIDFile(pidFile, cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	// An elevated test runner may have SeDebugPrivilege enabled, in which
	// case OpenProcess ignores the DACL. Drop privileges only on a private
	// copy of this thread's token, never on the runner or the child.
	runtime.LockOSThread()
	if err := windows.ImpersonateSelf(windows.SecurityImpersonation); err != nil {
		runtime.UnlockOSThread()
		t.Fatal(err)
	}
	defer func() {
		if err := windows.RevertToSelf(); err != nil {
			t.Error(err)
			return // Let the runtime retire the still-locked thread.
		}
		runtime.UnlockOSThread()
	}()
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES, true, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	if err := windows.AdjustTokenPrivileges(token, true, nil, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	if proc, err := os.FindProcess(cmd.Process.Pid); !errors.Is(err, os.ErrPermission) {
		if proc != nil {
			_ = proc.Release()
		}
		t.Fatalf("fixture must deny a full process query, got %v", err)
	}

	l := &Lima{}
	if err := l.Edit(t.Context(), "restricted", Settings{CPUs: 2}); !errors.Is(err, ErrProcessAccessDenied) {
		t.Fatalf("unmanageable process did not protect the instance: %v", err)
	}
	if got, err := os.ReadFile(config); err != nil || string(got) != yaml {
		t.Fatalf("config changed: %q, %v", got, err)
	}
	// The same PID in an older marker belongs to a different process.
	old := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(pidFile, old, old); err != nil {
		t.Fatal(err)
	}
	if err := l.Edit(t.Context(), "restricted", Settings{}); err != nil {
		t.Fatalf("reused PID still blocked startup: %v", err)
	}
}
