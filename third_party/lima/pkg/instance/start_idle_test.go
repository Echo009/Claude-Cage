package instance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostagentevents "github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestWithIdleDeadlineExtendsOnProgress(t *testing.T) {
	ctx, touch, expired := withIdleDeadline(context.Background(), 80*time.Millisecond)
	for range 5 {
		time.Sleep(40 * time.Millisecond)
		touch(true)
	}
	if ctx.Err() != nil || expired() {
		t.Fatal("progress did not postpone the idle deadline")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("idle deadline never fired")
	}
	if !expired() {
		t.Fatal("idle expiry not reported")
	}
	touch(false)
}

func TestWithIdleDeadlineKeepsParentAndStop(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	ctx, touch, expired := withIdleDeadline(parent, time.Hour)
	cancel()
	<-ctx.Done()
	if expired() {
		t.Fatal("parent cancellation reported as idle")
	}
	touch(false)
	ctx, touch, expired = withIdleDeadline(context.Background(), 0)
	touch(true)
	if ctx.Err() != nil || expired() {
		t.Fatal("zero idle must disable the deadline")
	}
}

func TestWatchHostAgentTimeoutsUseSeparateKeys(t *testing.T) {
	ctx := WithWatchHostAgentTimeout(context.Background(), 2*time.Hour)
	ctx = WithWatchHostAgentIdleTimeout(ctx, 10*time.Minute)
	if got := watchHostAgentTimeout(ctx); got != 2*time.Hour {
		t.Fatalf("overall timeout = %v, want 2h: the idle timeout replaced it", got)
	}
	if got := watchHostAgentIdleTimeout(ctx); got != 10*time.Minute {
		t.Fatalf("idle timeout = %v, want 10m", got)
	}
	ctx = WithWatchHostAgentIdleTimeout(WithWatchHostAgentTimeout(context.Background(), time.Hour), time.Minute)
	ctx = WithWatchHostAgentTimeout(ctx, 3*time.Hour)
	if watchHostAgentIdleTimeout(ctx) != time.Minute || watchHostAgentTimeout(ctx) != 3*time.Hour {
		t.Fatal("setting the overall timeout after the idle one lost a value")
	}
}

func appendHostAgentEvent(t *testing.T, path string, status hostagentevents.Status) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := json.Marshal(hostagentevents.Event{
		Time:   time.Now(),
		Status: status,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func testWatchInstance(t *testing.T) (*limatype.Instance, string, string) {
	t.Helper()
	dir := t.TempDir()
	plain := false
	inst := &limatype.Instance{
		Name:   "base-building",
		Dir:    dir,
		Config: &limatype.LimaYAML{Plain: &plain},
	}
	return inst, filepath.Join(dir, "ha.stdout.log"), filepath.Join(dir, "ha.stderr.log")
}

func TestWatchHostAgentEventsPortForwardDoesNotResetIdleTimeout(t *testing.T) {
	inst, stdoutPath, stderrPath := testWatchInstance(t)
	begin := time.Now().Add(-time.Second)

	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{SSHLocalPort: 50022})
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: true},
	})

	stopPF := make(chan struct{})
	defer close(stopPF)
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPF:
				return
			case <-ticker.C:
				appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
					SSHLocalPort: 50022,
					PortForward: &hostagentevents.PortForwardEvent{
						Type:      hostagentevents.PortForwardEventForwarding,
						Protocol:  "tcp",
						GuestAddr: "127.0.0.1:8080",
						HostAddr:  "127.0.0.1:8080",
					},
				})
			}
		}
	}()

	ctx := WithWatchHostAgentTimeout(t.Context(), 5*time.Second)
	ctx = WithWatchHostAgentIdleTimeout(ctx, 120*time.Millisecond)
	err := watchHostAgentEvents(ctx, inst, stdoutPath, stderrPath, begin, true)
	if err == nil || !strings.Contains(err.Error(), "no boot progress") {
		t.Fatalf("expected idle timeout despite port-forward events, got: %v", err)
	}
}

func TestWatchHostAgentEventsCompletesWhenWatcherStoppedBeforeRunning(t *testing.T) {
	inst, stdoutPath, stderrPath := testWatchInstance(t)
	begin := time.Now().Add(-time.Second)

	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{SSHLocalPort: 50022})
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: true},
	})
	// Watcher stopped cleanly (or exited early) without Completed: true.
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: false, Completed: false, LogLine: "Cloud-init monitoring ended before completion"},
	})
	// Authoritative Running: true arrives once /run/lima-boot-done succeeds.
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort: 50022,
		Running:      true,
	})

	ctx := WithWatchHostAgentTimeout(t.Context(), 2*time.Second)
	ctx = WithWatchHostAgentIdleTimeout(ctx, 500*time.Millisecond)
	if err := watchHostAgentEvents(ctx, inst, stdoutPath, stderrPath, begin, true); err != nil {
		t.Fatalf("watchHostAgentEvents should not hang once watcher is inactive and Running=true arrives: %v", err)
	}
}

func TestWatchHostAgentEventsDoesNotCompleteWithoutRunningWhenWatcherEndsEarly(t *testing.T) {
	inst, stdoutPath, stderrPath := testWatchInstance(t)
	begin := time.Now().Add(-time.Second)

	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{SSHLocalPort: 50022})
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: true},
	})
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: false, Completed: false, LogLine: "Cloud-init monitoring ended before completion"},
	})

	ctx := WithWatchHostAgentTimeout(t.Context(), 5*time.Second)
	ctx = WithWatchHostAgentIdleTimeout(ctx, 120*time.Millisecond)
	err := watchHostAgentEvents(ctx, inst, stdoutPath, stderrPath, begin, true)
	if err == nil || !strings.Contains(err.Error(), "no boot progress") {
		t.Fatalf("expected idle timeout when Running never arrives, got: %v", err)
	}
}

func TestWatchHostAgentEventsHandlesRunningBeforeCloudInitCompletion(t *testing.T) {
	inst, stdoutPath, stderrPath := testWatchInstance(t)
	begin := time.Now().Add(-time.Second)

	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{SSHLocalPort: 50022})
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: true},
	})
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort: 50022,
		Running:      true,
	})
	// Completion arrives in a subsequent event without Running repeated.
	appendHostAgentEvent(t, stdoutPath, hostagentevents.Status{
		SSHLocalPort:      50022,
		CloudInitProgress: &hostagentevents.CloudInitProgress{Active: false, Completed: true, LogLine: "Cloud-init v. 25.1.4 finished"},
	})

	ctx := WithWatchHostAgentTimeout(t.Context(), 2*time.Second)
	ctx = WithWatchHostAgentIdleTimeout(ctx, 500*time.Millisecond)
	if err := watchHostAgentEvents(ctx, inst, stdoutPath, stderrPath, begin, true); err != nil {
		t.Fatalf("watchHostAgentEvents hung when Running preceded CloudInitProgress completion: %v", err)
	}
}
