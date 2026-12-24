package workbench

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Windows CI builds the installer before testing. Use its runtime directory
// explicitly, since the test binary lives in a temporary directory.
func TestBundledConPTYInputResizeAndExit(t *testing.T) {
	dir := windowsBuildConPTYDir(t)
	host, err := terminalConPTYHost(windows.RtlGetVersion().BuildNumber, dir)
	if err != nil || !host.bundled {
		t.Fatalf("packaged terminal did not use OpenConsole: %v", err)
	}
	runWindowsTerminalSession(t, func(cmd *exec.Cmd) (terminalPTY, error) {
		started := time.Now()
		terminal, err := startWindowsTerminal(cmd, 80, 24, host.open)
		if err == nil {
			t.Logf("bundled OpenConsole session opened in %s", time.Since(started))
		}
		return terminal, err
	}, func(terminalPTY) {
		assertBundledOpenConsoleRunning(t, dir)
	})
}

func windowsBuildConPTYDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(moduleRoot(t), "_output", "windows-amd64", "app", "resources", "runtime", "conpty")
	if !conptyBundleReady(dir) {
		t.Fatalf("built runtime/conpty is missing at %s; Windows CI runs this after build-windows.ps1", dir)
	}
	return dir
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find go.mod from the test working directory")
		}
		dir = parent
	}
}

func assertBundledOpenConsoleRunning(t *testing.T, dir string) {
	t.Helper()
	want := filepath.Join(dir, "OpenConsole.exe")
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`(Get-CimInstance Win32_Process -Filter "Name='OpenConsole.exe'").ExecutablePath`)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list OpenConsole.exe: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && strings.EqualFold(filepath.Clean(line), filepath.Clean(want)) {
			return
		}
	}
	t.Fatalf("bundled OpenConsole.exe %s was not running; processes: %q", want, strings.TrimSpace(string(out)))
}

func TestBrokenConPTYBundlePreservesSessionsOnlyWhereMouseTrackingWorks(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"conpty.dll", "OpenConsole.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("invalid"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := terminalConPTYHost(19045, dir); err == nil {
		t.Fatal("Windows 10 would swallow wheel reports")
	}
	if host, err := terminalConPTYHost(20348, dir); err != nil || host.bundled || host.create == nil {
		t.Fatalf("could not use the system host with a damaged bundle: %v", err)
	}
}

// #1948: replay a fullscreen scroll and erase through the packaged terminal.
// A buffer redraw instead of the original controls can leave column one stale.
func TestPackagedTerminalScrollAndErase(t *testing.T) {
	const scroll = "\x1b[1;10r"
	const erase = "\x1b[2K"
	if os.Args[len(os.Args)-1] == "emit-scroll" {
		h := windows.Handle(os.Stdout.Fd())
		var mode uint32
		if err := windows.GetConsoleMode(h, &mode); err != nil {
			t.Fatal(err)
		}
		if err := windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING|windows.ENABLE_PROCESSED_OUTPUT); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(os.Stdout, scroll+"\x1b[10;1H│first\r\n"+erase+"second\x1b[r"); err != nil {
			t.Fatal(err)
		}
		return
	}
	host, err := terminalConPTYHost(windows.RtlGetVersion().BuildNumber, windowsBuildConPTYDir(t))
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestPackagedTerminalScrollAndErase$", "--", "emit-scroll")
	terminal, err := startWindowsTerminal(cmd, 80, 24, host.open)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = terminal.Kill(); _ = terminal.Close() })
	output := make(chan string, 1)
	go func() { b, _ := io.ReadAll(terminal); output <- string(b) }()
	select {
	case text := <-output:
		if err := terminal.Wait(); err != nil {
			t.Fatalf("test child: %v, output %q", err, text)
		}
		for _, part := range []string{scroll, "│first", erase, "second"} {
			if !strings.Contains(text, part) {
				t.Fatalf("missing %q in terminal output %q", part, text)
			}
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ConPTY did not finish scrolling")
	}
}
