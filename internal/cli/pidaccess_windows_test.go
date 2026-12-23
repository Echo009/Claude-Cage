package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestUnmanageableSaysOwnProcessIsManageable(t *testing.T) {
	if unmanageable(os.Getpid()) {
		t.Fatalf("the test's own process was reported unmanageable")
	}
}

func TestUnmanageableVMPIDsReadsInstancePIDFiles(t *testing.T) {
	dir := t.TempDir()
	if got := unmanageableVMPIDs(dir, "missing"); len(got) != 0 {
		t.Fatalf("a missing instance reported %v", got)
	}
	inst := filepath.Join(dir, "self")
	if err := os.MkdirAll(inst, 0o755); err != nil {
		t.Fatal(err)
	}
	self := strconv.Itoa(os.Getpid())
	for _, base := range []string{"ha.pid", "qemu.pid"} {
		if err := os.WriteFile(filepath.Join(inst, base), []byte(self+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := unmanageableVMPIDs(dir, "self"); len(got) != 0 {
		t.Fatalf("the test's own PID was reported unmanageable: %v", got)
	}
	for _, junk := range []string{"not-a-pid", "0", "-3"} {
		if err := os.WriteFile(filepath.Join(inst, "ha.pid"), []byte(junk), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := unmanageableVMPIDs(dir, "self"); len(got) != 0 {
			t.Fatalf("junk ha.pid %q reported %v", junk, got)
		}
	}
}
