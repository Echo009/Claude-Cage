// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
)

func TestEmitCloudInitProgressEventStripsControlChars(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{eventEnc: json.NewEncoder(&buf)}

	// A compromised guest can put arbitrary bytes in its cloud-init log, including
	// an ANSI escape sequence that would rewrite the operator's terminal.
	const payload = "starting\x1b[2Kspoofed\x07 line"
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{LogLine: payload})

	var ev events.Event
	assert.NilError(t, json.Unmarshal(buf.Bytes(), &ev))
	assert.Assert(t, ev.Status.CloudInitProgress != nil)
	got := ev.Status.CloudInitProgress.LogLine
	for _, r := range got {
		assert.Assert(t, unicode.IsPrint(r), "control char %#q survived in %#q", r, got)
	}
	assert.Equal(t, got, "starting[2Kspoofed line")
	assert.Assert(t, !strings.ContainsRune(got, '\x1b'))
}

func decodeEvents(t *testing.T, data []byte) []events.Event {
	t.Helper()
	var out []events.Event
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev events.Event
		assert.NilError(t, json.Unmarshal([]byte(line), &ev))
		out = append(out, ev)
	}
	assert.NilError(t, sc.Err())
	return out
}

func TestEmitCloudInitProgressMonotonicAndNoPortForwardLeak(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{eventEnc: json.NewEncoder(&buf)}

	a.emitEvent(t.Context(), events.Event{Status: events.Status{SSHLocalPort: 50022}})
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{Active: true, LogLine: "Get:1 http://deb.debian.org/debian trixie InRelease"})
	a.emitPortForwardEvent(t.Context(), &events.PortForwardEvent{
		Type:      events.PortForwardEventForwarding,
		Protocol:  "tcp",
		GuestAddr: "127.0.0.1:8080",
		HostAddr:  "127.0.0.1:8080",
	})
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{Active: false, Completed: true, LogLine: "Cloud-init v. 25.1.4 finished at Thu, 20 Nov 2026"})
	// A late/cleanup event must never regress authoritative completion.
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{Active: true, Completed: false, LogLine: "late line"})
	a.emitEvent(t.Context(), events.Event{Status: events.Status{SSHLocalPort: 50022, Running: true}})

	evs := decodeEvents(t, buf.Bytes())
	assert.Equal(t, len(evs), 6)

	// Port-forward event must not replay stale cloud-init lines.
	assert.Assert(t, evs[2].Status.PortForward != nil)
	assert.Assert(t, evs[2].Status.CloudInitProgress == nil)
	assert.Equal(t, evs[2].Status.SSHLocalPort, 50022)

	// Monotonic completion: late event cannot flip Completed back to false or Active to true.
	assert.Assert(t, evs[3].Status.CloudInitProgress != nil)
	assert.Equal(t, evs[3].Status.CloudInitProgress.Completed, true)
	assert.Equal(t, evs[3].Status.CloudInitProgress.Active, false)

	assert.Assert(t, evs[4].Status.CloudInitProgress != nil)
	assert.Equal(t, evs[4].Status.CloudInitProgress.Completed, true)
	assert.Equal(t, evs[4].Status.CloudInitProgress.Active, false)

	assert.Equal(t, evs[5].Status.Running, true)
}

func TestEmitEventsConcurrentSafety(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{eventEnc: json.NewEncoder(&buf)}

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 50 {
			a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{
				Active:  true,
				LogLine: fmt.Sprintf("line %d", i),
			})
		}
		a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{
			Active:    false,
			Completed: true,
			LogLine:   "Cloud-init v. 25.1.4 finished",
		})
	})
	wg.Go(func() {
		for range 50 {
			a.emitPortForwardEvent(t.Context(), &events.PortForwardEvent{
				Type:      events.PortForwardEventForwarding,
				Protocol:  "tcp",
				GuestAddr: "127.0.0.1:8080",
				HostAddr:  "127.0.0.1:8080",
			})
		}
	})
	wg.Go(func() {
		time.Sleep(time.Millisecond)
		a.emitEvent(t.Context(), events.Event{Status: events.Status{SSHLocalPort: 50022, Running: true}})
	})
	wg.Wait()

	// Final status must preserve Running: true without being clobbered by concurrent progress events.
	a.statusMu.RLock()
	running := a.currentStatus.Running
	completed := a.cloudInitCompleted
	a.statusMu.RUnlock()
	assert.Equal(t, running, true)
	assert.Equal(t, completed, true)

	// Every emitted JSON line must parse cleanly.
	evs := decodeEvents(t, buf.Bytes())
	assert.Assert(t, len(evs) > 50)
}

func TestWatchCloudInitProgressHelperProcess(t *testing.T) {
	mode := os.Getenv("LIMA_CLOUDINIT_WATCH_TEST")
	if mode == "" {
		return
	}
	scriptBytes, _ := io.ReadAll(os.Stdin)
	isTailFallback := strings.Contains(string(scriptBytes), "tail -n 20")

	switch mode {
	case "complete-output-log":
		fmt.Println("Get:1 http://deb.debian.org/debian trixie InRelease [140 kB]")
		fmt.Println("Fetched 140 kB in 1s (140 kB/s)")
		fmt.Println("Cloud-init v. 25.1.4 finished at Thu, 20 Nov 2026 14:40:00 +0000. Up 12.34 seconds")
		// Simulate tail -f staying open until hostagent kills it after completion.
		time.Sleep(30 * time.Second)
	case "complete-journal-finished":
		fmt.Println("Started cloud-init-main.service - Cloud-init: Single Process.")
		fmt.Println("Cloud-init v. 25.1.4 finished at Thu, 20 Nov 2026 14:40:00 +0000.")
		time.Sleep(30 * time.Second)
	case "complete-journal-consumed":
		fmt.Println("Started cloud-init-main.service - Cloud-init: Single Process.")
		fmt.Println("cloud-init-main.service: Consumed 2.345s CPU time.")
		time.Sleep(30 * time.Second)
	case "eof-no-completion":
		if !isTailFallback {
			fmt.Println("Get:1 http://deb.debian.org/debian trixie InRelease")
			fmt.Fprintln(os.Stderr, "journalctl: permission denied")
			os.Exit(1)
		}
		fmt.Println("Get:1 http://deb.debian.org/debian trixie InRelease")
		os.Exit(0)
	case "eof-recovered-by-tail":
		if !isTailFallback {
			fmt.Println("Get:1 http://deb.debian.org/debian trixie InRelease")
			os.Exit(255)
		}
		fmt.Println("Get:2 http://deb.debian.org/debian trixie/main Packages")
		fmt.Println("Cloud-init v. 25.1.4 finished at Thu, 20 Nov 2026 14:40:00 +0000.")
		os.Exit(0)
	case "hang":
		fmt.Println("Get:1 http://deb.debian.org/debian trixie InRelease")
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

func makeCloudInitTestCmd(t *testing.T, mode string) func(context.Context, string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	assert.NilError(t, err)
	return func(ctx context.Context, script string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWatchCloudInitProgressHelperProcess$")
		cmd.Env = append(os.Environ(), "LIMA_CLOUDINIT_WATCH_TEST="+mode)
		cmd.Stdin = strings.NewReader(script)
		cmd.WaitDelay = time.Second
		hideResourceProbe(cmd)
		if mode == "start-error" {
			cmd.Path = filepath.Join(t.TempDir(), "missing-ssh-binary")
		}
		return cmd
	}
}

func TestWatchCloudInitProgressCompletesOnOutputLog(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{
		eventEnc:           json.NewEncoder(&buf),
		cloudInitCommandFn: makeCloudInitTestCmd(t, "complete-output-log"),
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a.watchCloudInitProgress(ctx)

	assert.Assert(t, !a.lastCloudInitActivity().IsZero(), "real log lines must update cloud-init activity timestamp")

	evs := decodeEvents(t, buf.Bytes())
	assert.Assert(t, len(evs) >= 4)
	assert.Equal(t, evs[0].Status.CloudInitProgress.Active, true)
	assert.Equal(t, evs[0].Status.CloudInitProgress.Completed, false)

	var sawAPT, sawCompleted bool
	for _, ev := range evs {
		p := ev.Status.CloudInitProgress
		assert.Assert(t, p != nil)
		if strings.Contains(p.LogLine, "deb.debian.org") {
			sawAPT = true
		}
		if p.Completed {
			sawCompleted = true
		}
	}
	assert.Assert(t, sawAPT, "APT log line missing from cloud-init progress events")
	assert.Assert(t, sawCompleted, "expected Completed: true after Cloud-init finished line")

	last := evs[len(evs)-1].Status.CloudInitProgress
	assert.Equal(t, last.Active, false)
	assert.Equal(t, last.Completed, true)
}

func TestWatchCloudInitProgressCompletesOnJournalPatterns(t *testing.T) {
	for _, mode := range []string{"complete-journal-finished", "complete-journal-consumed"} {
		t.Run(mode, func(t *testing.T) {
			var buf bytes.Buffer
			a := &HostAgent{
				eventEnc:           json.NewEncoder(&buf),
				cloudInitCommandFn: makeCloudInitTestCmd(t, mode),
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			a.watchCloudInitProgress(ctx)

			evs := decodeEvents(t, buf.Bytes())
			assert.Assert(t, len(evs) >= 3)
			last := evs[len(evs)-1].Status.CloudInitProgress
			assert.Equal(t, last.Active, false)
			assert.Equal(t, last.Completed, true)
		})
	}
}

func TestWatchCloudInitProgressDoesNotEmitCompletedOnFailureOrCancel(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		timeout time.Duration
		cancel  bool
	}{
		{name: "eof", mode: "eof-no-completion", timeout: 10 * time.Second},
		{name: "start_error", mode: "start-error", timeout: 10 * time.Second},
		{name: "timeout", mode: "hang", timeout: 150 * time.Millisecond},
		{name: "cancel", mode: "hang", timeout: 10 * time.Second, cancel: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			a := &HostAgent{
				eventEnc:           json.NewEncoder(&buf),
				cloudInitCommandFn: makeCloudInitTestCmd(t, tc.mode),
			}
			ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
			defer cancel()
			if tc.cancel {
				go func() {
					time.Sleep(100 * time.Millisecond)
					cancel()
				}()
			}

			a.watchCloudInitProgress(ctx)

			evs := decodeEvents(t, buf.Bytes())
			assert.Assert(t, len(evs) >= 2)
			for i, ev := range evs {
				assert.Assert(t, ev.Status.CloudInitProgress != nil, "event %d missing CloudInitProgress", i)
				assert.Equal(t, ev.Status.CloudInitProgress.Completed, false, "event %d must not report Completed: true on %s", i, tc.name)
			}
			last := evs[len(evs)-1].Status.CloudInitProgress
			assert.Equal(t, last.Active, false)
			assert.Equal(t, last.Completed, false)
		})
	}
}

func TestWatchCloudInitProgressRecoversCompletionFromTailFallback(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{
		eventEnc:           json.NewEncoder(&buf),
		cloudInitCommandFn: makeCloudInitTestCmd(t, "eof-recovered-by-tail"),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a.watchCloudInitProgress(ctx)

	evs := decodeEvents(t, buf.Bytes())
	assert.Assert(t, len(evs) >= 3)
	last := evs[len(evs)-1].Status.CloudInitProgress
	assert.Equal(t, last.Active, false)
	assert.Equal(t, last.Completed, true)
}

func TestFinishCloudInitWatcherStopsLingeringWatcher(t *testing.T) {
	t.Run("boot_succeeded_grace_cancel", func(t *testing.T) {
		var buf bytes.Buffer
		a := &HostAgent{
			eventEnc:               json.NewEncoder(&buf),
			cloudInitCommandFn:     makeCloudInitTestCmd(t, "hang"),
			cloudInitGraceDuration: 80 * time.Millisecond,
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		watchCtx, cancelWatch := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.watchCloudInitProgress(watchCtx)
		}()

		start := time.Now()
		a.finishCloudInitWatcher(ctx, done, cancelWatch, true)
		elapsed := time.Since(start)
		assert.Assert(t, elapsed < 5*time.Second, "finishCloudInitWatcher hung: %v", elapsed)

		evs := decodeEvents(t, buf.Bytes())
		last := evs[len(evs)-1].Status.CloudInitProgress
		assert.Equal(t, last.Active, false)
		assert.Equal(t, last.Completed, false)
	})

	t.Run("boot_failed_cancels_immediately", func(t *testing.T) {
		var buf bytes.Buffer
		a := &HostAgent{
			eventEnc:               json.NewEncoder(&buf),
			cloudInitCommandFn:     makeCloudInitTestCmd(t, "hang"),
			cloudInitGraceDuration: 10 * time.Second,
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		watchCtx, cancelWatch := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.watchCloudInitProgress(watchCtx)
		}()

		start := time.Now()
		a.finishCloudInitWatcher(ctx, done, cancelWatch, false)
		elapsed := time.Since(start)
		assert.Assert(t, elapsed < 2*time.Second, "failed boot should cancel watcher immediately without waiting for grace: %v", elapsed)
	})
}

func TestCloudInitProgressScriptSelection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cloud-init script executes in the Linux guest POSIX shell")
	}

	writeShim := func(t *testing.T, dir, name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		assert.NilError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	}

	t.Run("debian13_prefers_cloud_init_output_log_from_current_boot", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		assert.NilError(t, os.MkdirAll(binDir, 0o755))
		logPath := filepath.Join(dir, "cloud-init-output.log")
		content := strings.Join([]string{
			"boot 1 line",
			"Cloud-init v. 25.1.4 finished at Wed, 19 Nov 2026",
			"boot 2 start",
			"Get:1 http://deb.debian.org/debian trixie InRelease",
			"Cloud-init v. 25.1.4 finished at Thu, 20 Nov 2026",
		}, "\n") + "\n"
		assert.NilError(t, os.WriteFile(logPath, []byte(content), 0o600))

		// Simulate Debian 13 where cloud-init-main.service IS enabled and journalctl fails without sudo.
		writeShim(t, binDir, "systemctl", `exit 0`)
		writeShim(t, binDir, "journalctl", `echo "WRONG_JOURNAL_PATH" >&2; exit 1`)
		writeShim(t, binDir, "sudo", `if [ "${1:-}" = "-n" ]; then shift; fi; if [ "${1:-}" = "true" ]; then exit 0; fi; exec "$@"`)
		// Strip -f from tail so the test exits after printing from start_line.
		writeShim(t, binDir, "tail", `args=""; for a in "$@"; do [ "$a" = "-f" ] && continue; args="$args \"$a\""; done; eval "exec /usr/bin/tail $args"`)

		script := strings.ReplaceAll(cloudInitProgressStreamScript, "/var/log/cloud-init-output.log", logPath)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-s")
		cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		assert.NilError(t, err, "output: %s", string(out))

		got := string(out)
		assert.Assert(t, !strings.Contains(got, "boot 1 line"), "should skip previous boot lines: %q", got)
		assert.Assert(t, strings.Contains(got, "boot 2 start"), "missing current boot start: %q", got)
		assert.Assert(t, strings.Contains(got, "Get:1 http://deb.debian.org/debian"), "missing APT progress line: %q", got)
		assert.Assert(t, strings.Contains(got, "Cloud-init v. 25.1.4 finished at Thu, 20 Nov 2026"), "missing completion line: %q", got)
	})

	t.Run("first_boot_keeps_line_one", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		assert.NilError(t, os.MkdirAll(binDir, 0o755))
		logPath := filepath.Join(dir, "cloud-init-output.log")
		content := "first line of first boot\nGet:1 http://deb.debian.org/debian trixie InRelease\n"
		assert.NilError(t, os.WriteFile(logPath, []byte(content), 0o600))

		writeShim(t, binDir, "sudo", `if [ "${1:-}" = "-n" ]; then shift; fi; if [ "${1:-}" = "true" ]; then exit 0; fi; exec "$@"`)
		writeShim(t, binDir, "tail", `args=""; for a in "$@"; do [ "$a" = "-f" ] && continue; args="$args \"$a\""; done; eval "exec /usr/bin/tail $args"`)

		script := strings.ReplaceAll(cloudInitProgressStreamScript, "/var/log/cloud-init-output.log", logPath)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-s")
		cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		assert.NilError(t, err, "output: %s", string(out))
		assert.Assert(t, strings.Contains(string(out), "first line of first boot"), "line 1 was dropped: %q", string(out))
	})

	t.Run("journald_only_fallback_uses_sudo_journalctl", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		assert.NilError(t, os.MkdirAll(binDir, 0o755))
		missingLogPath := filepath.Join(dir, "does-not-exist.log")
		sudoMarker := filepath.Join(dir, "sudo-used")

		writeShim(t, binDir, "id", `echo 1000`)
		writeShim(t, binDir, "systemctl", `exit 0`)
		writeShim(t, binDir, "sudo", fmt.Sprintf(`if [ "${1:-}" = "-n" ]; then shift; fi; if [ "${1:-}" = "true" ]; then exit 0; fi; echo "$*" >> %q; exec "$@"`, sudoMarker))
		writeShim(t, binDir, "journalctl", `echo "journalctl-args:$*"`)

		script := strings.ReplaceAll(cloudInitProgressStreamScript, "/var/log/cloud-init-output.log", missingLogPath)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-s")
		cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		assert.NilError(t, err, "output: %s", string(out))
		assert.Assert(t, strings.Contains(string(out), "journalctl-args:-u cloud-init-main.service -b -S @0 -o cat -f"), "unexpected output: %q", string(out))

		sudoCalls, err := os.ReadFile(sudoMarker)
		assert.NilError(t, err)
		assert.Assert(t, strings.Contains(string(sudoCalls), "journalctl -u cloud-init-main.service"), "journalctl must be invoked via sudo: %q", string(sudoCalls))
	})
}
