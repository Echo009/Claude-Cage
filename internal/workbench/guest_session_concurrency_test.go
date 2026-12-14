package workbench

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHelperHangingGuestSession(t *testing.T) {
	if os.Getenv("CAGE_TEST_GUEST_SESSION_HELPER") != "1" {
		return
	}
	if os.Getenv("CAGE_TEST_GUEST_SESSION_READY") == "1" {
		time.Sleep(120 * time.Millisecond)
		_, _ = os.Stdout.WriteString(guestSessionReady + "\n")
		_ = os.Stdout.Sync()
	}
	time.Sleep(5 * time.Second)
	os.Exit(0)
}

func TestGuestSessionRunInputDoesNotBlockShortContextOrCloseDuringStartup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var starts atomic.Int32
	hangingCmd := func(ctx context.Context) *exec.Cmd {
		starts.Add(1)
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHelperHangingGuestSession$")
		cmd.Env = append(os.Environ(), "CAGE_TEST_GUEST_SESSION_HELPER=1")
		return cmd
	}

	session := &guestSession{}
	lifetime, cancelLifetime := context.WithCancel(context.Background())
	defer cancelLifetime()

	callerCtx, cancelCaller := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancelCaller()

	started := time.Now()
	_, sent, err := session.run(callerCtx, lifetime, hangingCmd, "true")
	elapsed := time.Since(started)
	if !errors.Is(err, context.DeadlineExceeded) || sent {
		t.Fatalf("expected unsent DeadlineExceeded, got sent=%v err=%v", sent, err)
	}
	if elapsed > 1*time.Second {
		t.Fatalf("caller blocked %v waiting for hanging openGuestSession (should fail fast on ctx.Done)", elapsed)
	}

	// Second concurrent caller while still opening shares the singleflight startup
	// and also honors its own context deadline without spawning another process.
	caller2Ctx, cancelCaller2 := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancelCaller2()
	_, sent2, err2 := session.run(caller2Ctx, lifetime, hangingCmd, "true")
	if !errors.Is(err2, context.DeadlineExceeded) || sent2 {
		t.Fatalf("second caller: got sent=%v err=%v", sent2, err2)
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight startup attempt, got %d", got)
	}

	// Closing the session must not wait behind the startup lock.
	closeDone := make(chan struct{})
	closeStarted := time.Now()
	go func() {
		session.close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("session.close() blocked behind hanging openGuestSession")
	}
	if d := time.Since(closeStarted); d > 500*time.Millisecond {
		t.Fatalf("session.close() took %v", d)
	}
	cancelLifetime()
}

func TestGuestSessionCloseInvalidatesInFlightStartupConnection(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var starts atomic.Int32
	slowReadyCmd := func(ctx context.Context) *exec.Cmd {
		starts.Add(1)
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHelperHangingGuestSession$")
		cmd.Env = append(os.Environ(), "CAGE_TEST_GUEST_SESSION_HELPER=1", "CAGE_TEST_GUEST_SESSION_READY=1")
		return cmd
	}

	session := &guestSession{}
	lifetime, cancelLifetime := context.WithCancel(context.Background())
	defer cancelLifetime()

	type runResult struct {
		sent bool
		err  error
	}
	resCh := make(chan runResult, 1)
	go func() {
		_, sent, runErr := session.run(context.Background(), lifetime, slowReadyCmd, "true")
		resCh <- runResult{sent: sent, err: runErr}
	}()

	// Wait until the startup attempt is in flight, then close the session.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		session.mu.Lock()
		opening := session.opening
		session.mu.Unlock()
		if opening {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	session.close()

	select {
	case res := <-resCh:
		if res.sent || !errors.Is(res.err, errGuestSessionEnded) {
			t.Fatalf("expected unsent errGuestSessionEnded after close(), got sent=%v err=%v", res.sent, res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight session.run() did not return promptly after close()")
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("close() must not trigger a second startup attempt, got %d starts", got)
	}

	// Ensure concurrent close calls stay race-free.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			session.close()
		}()
	}
	wg.Wait()
}
