package workbench

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// #1860: Explorer requests DELETE even when no document in the project is open.
func TestWindowsSharedProjectRootCanBeRemovedOrMoved(t *testing.T) {
	for _, operation := range []string{"remove", "move"} {
		t.Run(operation, func(t *testing.T) {
			parent := t.TempDir()
			project := filepath.Join(parent, "demo")
			if err := os.Mkdir(project, 0700); err != nil {
				t.Fatal(err)
			}
			outer, _ := startTestProjectShare(t, parent)
			inner, done := startTestProjectShare(t, project)
			if _, err := inner.Stat(project); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{parent, project} {
				name, err := windows.UTF16PtrFromString(dir)
				if err != nil {
					t.Fatal(err)
				}
				h, err := windows.CreateFile(name, windows.DELETE,
					windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
					nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
				if err != nil {
					t.Fatalf("shared directory %s blocks Explorer DELETE access: %v", dir, err)
				}
				windows.CloseHandle(h)
			}
			note := filepath.Join(project, "note.txt")
			if err := os.WriteFile(note, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if operation == "remove" {
				// CI supplies a second drive. Keep all writes in our own new folder.
				dest, err := os.MkdirTemp(os.Getenv("CAGE_TEST_STORAGE_VOLUME"), "project-copy-*")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.RemoveAll(dest) })
				if err := os.CopyFS(dest, os.DirFS(project)); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(project); err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(filepath.Join(dest, "note.txt")); err != nil || string(data) != "original" {
					t.Fatalf("unshared copy changed: %q, %v", data, err)
				}
			} else {
				moved := filepath.Join(t.TempDir(), "renamed")
				if err := os.Rename(project, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(project, 0700); err != nil {
					t.Fatal(err)
				}
				// An old grant must not follow a rename or adopt a replacement.
				if err := os.WriteFile(note, []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
				if f, err := inner.Open(note); err == nil {
					f.Close()
					t.Fatal("old share still reads a moved or replaced directory")
				}
				if f, err := inner.Create(filepath.Join(project, "unexpected")); err == nil {
					f.Close()
					t.Fatal("old share still writes to a moved or replaced directory")
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the idle share did not release the displaced directory")
			}
			if operation == "remove" {
				if err := os.Mkdir(project, 0700); err != nil {
					t.Fatalf("deleted directory name still in use: %v", err)
				}
			}
			if _, err := outer.Stat(project); err != nil {
				t.Fatalf("unaffected parent share stopped: %v", err)
			}
		})
	}
}

// Windows 11 throttles ssh.exe, a background process without a window, and
// with it every read of a shared file, unless the process is opted out.
func TestWindowsProjectShareProcessIsNotThrottled(t *testing.T) {
	// Stands in for ssh.exe: it waits for input and prints nothing until that ends.
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "sort.exe"))
	share, err := startProjectTransport(cmd, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer share.close()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	// PROCESS_POWER_THROTTLING_STATE, queried as ProcessPowerThrottling (4).
	state := struct{ Version, ControlMask, StateMask uint32 }{Version: 1}
	query := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessInformation")
	if ok, _, err := query.Call(uintptr(h), 4, uintptr(unsafe.Pointer(&state)), unsafe.Sizeof(state)); ok == 0 {
		t.Skipf("this Windows cannot report power throttling: %v", err)
	}
	const executionSpeed = 0x1
	if state.ControlMask&executionSpeed == 0 || state.StateMask&executionSpeed != 0 {
		t.Fatalf("the share's ssh process can be throttled: control %#x, state %#x", state.ControlMask, state.StateMask)
	}
}
