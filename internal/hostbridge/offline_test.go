package hostbridge

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A real listener distinguishes an enforced denial from a closed port.
// No traffic leaves the test machine.
func TestOfflineChild(t *testing.T) {
	addr := os.Getenv("TEST_LOCAL_LISTENER")
	if addr == "" || !strings.HasPrefix(addr, "127.0.0.1:") {
		return
	}
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		conn.Close()
		t.Fatal("reached the host listener")
	}
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err == nil {
		udp.Close()
		t.Fatal("child could open a UDP listener")
	}
	t.Log("child denied")
}

func TestOfflineCommandTree(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no local offline executor")
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/usr/bin/bwrap"); os.IsNotExist(err) {
			t.Skip("bubblewrap unavailable")
		}
	}
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	jobs := NewJobs()
	defer jobs.Close()
	c := Command{Offline: true, AllowAnyDir: true, Dirs: func() []string { return []string{dir} }, Jobs: jobs}
	for _, background := range []bool{false, true} {
		out, err := c.run(context.Background(), commandInput{
			Command: `printf 'local-ok\n' > marker && cat marker && /bin/sh -c '"$TEST_EXE" -test.run=^TestOfflineChild$ -test.v'`,
			Shell:   "sh", Background: background,
			Env: map[string]string{"TEST_LOCAL_LISTENER": listener.Addr().String(), "TEST_EXE": exe, "NO_PROXY": "*"},
		})
		if err == nil && background {
			out, err = jobs.read(context.Background(), jobInput{Job: out.Job, Wait: 10})
		}
		if err != nil || out.ExitCode != 0 || !strings.Contains(out.Output, "local-ok") || !strings.Contains(out.Output, "child denied") {
			t.Errorf("background=%v: %+v, %v", background, out, err)
		}
	}
}

func TestOfflinePolicyRejectsBeforeStart(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	c := Command{Offline: true, AllowAnyDir: true, Dirs: func() []string { return []string{project} }, Jobs: NewJobs()}
	defer c.Jobs.Close()
	for _, in := range []commandInput{
		{Command: "echo unexpected", Dir: outside},
		{Command: "echo unexpected", Dir: project, Env: map[string]string{"LD_PRELOAD": "untrusted"}, Background: true},
		{Command: "echo unexpected", Dir: project, Env: map[string]string{"DYLD_INSERT_LIBRARIES": "untrusted"}},
	} {
		if out, err := c.run(context.Background(), in); err == nil || out.Job != "" {
			t.Fatalf("started prohibited command: %+v", out)
		}
	}
	outsideFile := filepath.Join(outside, "file")
	if _, err := c.writeLocalFile(context.Background(), writeLocalFileInput{Path: outsideFile, Content: "unexpected"}); err == nil {
		t.Fatal("write outside shared project")
	}
	if _, err := os.Stat(outsideFile); !os.IsNotExist(err) {
		t.Fatalf("outside file: %v", err)
	}
	if _, err := c.writeLocalFile(context.Background(), writeLocalFileInput{Path: filepath.Join(project, "file"), Content: "ok"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if _, err := c.run(context.Background(), commandInput{Dir: project, Command: "echo unexpected"}); err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Errorf("unsupported platform: %v", err)
		}
	}
}

func TestOfflineDoesNotStartLoginShell(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no offline shell")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "login")
	launcher := filepath.Join(dir, "login-shell")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\ntouch \"$HOME/login\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("SHELL", launcher)
	c := Command{Offline: true}
	cmd, err := c.prepare("echo ok", "sh", dir, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeCommandFiles(cmd)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("executed shell during PATH discovery: %v", err)
	}
}

func TestOfflineLauncherFailureDoesNotRetry(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no offline shell")
	}
	dir := t.TempDir()
	cmd, err := (Command{Offline: true}).prepare("echo unexpected > marker", "sh", dir, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Path = filepath.Join(dir, "missing-launcher")
	if _, err := execute(context.Background(), cmd, "", time.Second, &cappedBuffer{limit: 1024}); err == nil {
		t.Fatal("missing launcher accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
		t.Fatal("retried without isolation")
	}
	for _, file := range cmd.ExtraFiles {
		if _, err := file.Stat(); err == nil {
			t.Fatal("launcher descriptor still open")
		}
	}
}
