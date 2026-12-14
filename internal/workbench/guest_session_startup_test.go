package workbench

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Portable guest-session peer. Hold the startup line until the test releases
// it, then echo the submitted payloads without executing any scripts.
func TestGuestSessionStartupPeer(t *testing.T) {
	if os.Getenv("TEST_GUEST_SESSION_PEER") != "1" {
		return
	}
	if err := os.WriteFile("started", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat("release"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println(guestSessionReady)
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		var id, size int
		if _, err := fmt.Sscanf(line, "R %d %d", &id, &size); err != nil {
			return
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(in, data); err != nil {
			return
		}
		if string(data) == "expired" {
			// A cancelled poll reaching this process breaks the live probe.
			return
		}
		fmt.Printf("D %d 0 %d 0\n%s", id, len(data), data)
	}
}

func startupPeer(t *testing.T) (*guestSession, func(context.Context) *exec.Cmd, <-chan *exec.Cmd, func(), *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	starts := &atomic.Int32{}
	started := make(chan *exec.Cmd, 1)
	session := &guestSession{}
	release := func() {
		if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(session.close)
	t.Cleanup(release)
	command := func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGuestSessionStartupPeer$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TEST_GUEST_SESSION_PEER=1")
		if starts.Add(1) == 1 {
			started <- cmd
		}
		return cmd
	}
	return session, command, started, release, starts
}

// #1527: the first dial and every queued poll must respect their own deadlines.
// A short-lived poll must neither cancel the shared connection nor submit an
// expired command when it finally starts answering.
func TestGuestSessionStartupHonorsCallerDeadline(t *testing.T) {
	session, command, started, release, starts := startupPeer(t)
	run := func(ctx context.Context, script string) error {
		reply, sent, err := session.run(ctx, t.Context(), command, script)
		if script == "expired" {
			if sent || !errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("expired poll sent=%v err=%v", sent, err)
			}
		} else if err != nil || !sent || string(reply.stdout) != script {
			return fmt.Errorf("live poll sent=%v reply=%q err=%v", sent, reply.stdout, err)
		}
		return nil
	}
	runShort := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		return run(ctx, "expired")
	}
	ended := make(chan error, 2)
	go func() { ended <- runShort() }()
	<-started
	live := make(chan error, 1)
	go func() { live <- run(t.Context(), "active") }()
	go func() { ended <- runShort() }()
	deadline := time.After(1500 * time.Millisecond)
	for range 2 {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("expired poll still waiting for the shared SSH handshake")
		}
	}
	release()
	if err := <-live; err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), "reuse"); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 1 {
		t.Fatalf("started %d SSH processes instead of reusing one", starts.Load())
	}
}

func TestGuestSessionCloseDuringStartup(t *testing.T) {
	session, command, started, _, _ := startupPeer(t)
	done := make(chan bool, 1)
	go func() {
		_, sent, err := session.run(t.Context(), t.Context(), command, "pending")
		done <- sent || err == nil
	}()
	cmd := <-started
	// Wait for a real subprocess before closing. Cancelling between command
	// construction and Start would not exercise process cleanup.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cmd.Dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("guest session peer did not start")
		}
	}
	closed := make(chan struct{})
	go func() { session.close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("close waited for an unresponsive handshake")
	}
	if <-done {
		t.Fatal("closed startup admitted a command")
	}
	if cmd.ProcessState == nil {
		t.Fatal("SSH process was not reaped on close")
	}
}
