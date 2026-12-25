package hostbrowser

import (
	"io"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

func testBrowserPipes() (*os.File, *os.File) {
	get := windows.NewLazySystemDLL("ucrtbase.dll").NewProc("_get_osfhandle")
	rd, _, _ := get.Call(3)
	wr, _, _ := get.Call(4)
	return os.NewFile(rd, "read"), os.NewFile(wr, "write")
}

// The Windows Firefox launcher looks up CRT file descriptors 3 and 4 before
// it starts the browser. A second launch can skip this step after a crash.
// Exercise the same CRT calls in a child, without a previously used install.
func TestWindowsBrowserLauncherPipes(t *testing.T) {
	if os.Args[len(os.Args)-1] == "pipe-child" {
		input, output := testBrowserPipes()
		var b [4]byte
		if _, err := io.ReadFull(input, b[:]); err != nil || string(b[:]) != "ping" {
			t.Fatal("launcher cannot read command", err)
		}
		if _, err := output.WriteString("pong"); err != nil {
			t.Fatal(err)
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestWindowsBrowserLauncherPipes$", "-test.timeout=10s", "--", "pipe-child")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + cmd.Dir, "TMP=" + cmd.Dir}
	read, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer read.Close()
	out, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer write.Close()
	if err := startWithPipes(cmd, read, write); err != nil {
		t.Fatal(err)
	}
	read.Close()
	write.Close()
	_, err = in.WriteString("ping")
	in.Close()
	if waitErr := cmd.Wait(); waitErr != nil {
		t.Fatalf("launcher could not use both inherited pipes: %v", waitErr)
	}
	var reply [4]byte
	if _, rerr := io.ReadFull(out, reply[:]); err != nil || rerr != nil || string(reply[:]) != "pong" {
		t.Fatal("missing launcher response", err, rerr)
	}
}
