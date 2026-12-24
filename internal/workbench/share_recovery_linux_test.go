package workbench

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Exercise the actual preflight on Linux without mounting anything.
func TestRecoveryGuard(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	dir := filepath.Join(t.TempDir(), "empty share")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Restrict the test to its own descriptors so it needs no privileges.
	script := `__name__ = 'test'
` + shareRecoveryGuard + `
check(sys.argv[1], [str(os.getpid())])`
	check := func(path string, want bool, files ...*os.File) {
		t.Helper()
		cmd := exec.Command(python, "-I", "-S", "-B", "-c", script, path)
		cmd.ExtraFiles = files
		out, err := cmd.CombinedOutput()
		if (err == nil) != want {
			t.Fatalf("check(%q) want %v: %v %s", path, want, err, out)
		}
	}
	check(dir, true)
	link := dir + "-link"
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	check(link, false)
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	check(dir, false, f)
	f.Close()
	check(dir, true)
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	check(dir, false)
}
