// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func linuxGuestConfig(plain bool) *limatype.LimaYAML {
	osLinux := limatype.LINUX
	vmQEMU := limatype.QEMU
	return &limatype.LimaYAML{
		OS:     &osLinux,
		VMType: &vmQEMU,
		Plain:  &plain,
	}
}

func TestWaitForRequirementsNormalBootKeepsFixedRetries(t *testing.T) {
	cases := []struct {
		name         string
		cfg          *limatype.LimaYAML
		showProgress bool
		label        string
	}{
		{name: "show_progress_false", cfg: linuxGuestConfig(false), showProgress: false, label: "final"},
		{name: "essential_requirement", cfg: linuxGuestConfig(false), showProgress: true, label: "essential"},
		{name: "plain_mode", cfg: linuxGuestConfig(true), showProgress: true, label: "final"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			a := &HostAgent{
				instConfig:       tc.cfg,
				showProgress:     tc.showProgress,
				requirementSleep: time.Microsecond,
				requirementRunner: func(_ context.Context, _ requirement) error {
					attempts.Add(1)
					return errors.New("not ready")
				},
			}
			err := a.waitForRequirements(t.Context(), tc.label, []requirement{{
				description: "boot scripts must have finished",
				debugHint:   "check log",
			}})
			assert.Assert(t, err != nil)
			assert.Equal(t, int(attempts.Load()), defaultRequirementRetries)
		})
	}
}

func TestWaitForRequirementsFirstBootProgressExtendsPastDefaultRetries(t *testing.T) {
	var attempts atomic.Int32
	var a *HostAgent
	a = &HostAgent{
		instConfig:            linuxGuestConfig(false),
		showProgress:          true,
		requirementSleep:      time.Millisecond,
		finalWaitIdleDuration: 150 * time.Millisecond,
		finalWaitMaxDuration:  5 * time.Second,
		requirementRunner: func(_ context.Context, _ requirement) error {
			n := attempts.Add(1)
			// Simulate ongoing APT output in cloud-init-output.log while crossing
			// well past the legacy 200-retry limit.
			a.recordCloudInitActivity()
			if n <= defaultRequirementRetries+40 {
				return errors.New("boot scripts still running")
			}
			return nil
		},
	}

	err := a.waitForRequirements(t.Context(), "final", []requirement{{
		description: "boot scripts must have finished",
		debugHint:   "check log",
	}})
	assert.NilError(t, err)
	assert.Equal(t, int(attempts.Load()), defaultRequirementRetries+41)
}

func TestWaitForRequirementsFirstBootIdleTimeoutWithoutProgress(t *testing.T) {
	a := &HostAgent{
		instConfig:            linuxGuestConfig(false),
		showProgress:          true,
		requirementSleep:      5 * time.Millisecond,
		finalWaitIdleDuration: 80 * time.Millisecond,
		finalWaitMaxDuration:  5 * time.Second,
		requirementRunner: func(_ context.Context, _ requirement) error {
			return errors.New("boot-done missing")
		},
	}

	start := time.Now()
	err := a.waitForRequirements(t.Context(), "final", []requirement{{
		description: "boot scripts must have finished",
		debugHint:   "check log",
	}})
	elapsed := time.Since(start)
	assert.Assert(t, err != nil)
	assert.Assert(t, strings.Contains(err.Error(), "no cloud-init progress"), "unexpected error: %v", err)
	assert.Assert(t, strings.Contains(err.Error(), "boot-done missing"), "last probe error lost: %v", err)
	assert.Assert(t, elapsed < time.Second, "idle timeout took too long: %v", elapsed)
}

func TestWaitForRequirementsFirstBootIdleTimeoutWithBlockedProbe(t *testing.T) {
	probeCanceled := make(chan struct{})
	a := &HostAgent{
		instConfig:            linuxGuestConfig(false),
		showProgress:          true,
		requirementSleep:      5 * time.Millisecond,
		finalWaitIdleDuration: 80 * time.Millisecond,
		finalWaitMaxDuration:  5 * time.Second,
		requirementRunner: func(ctx context.Context, _ requirement) error {
			<-ctx.Done()
			close(probeCanceled)
			return ctx.Err()
		},
	}

	start := time.Now()
	err := a.waitForRequirements(t.Context(), "final", []requirement{{
		description: "boot scripts must have finished",
		debugHint:   "check log",
	}})
	elapsed := time.Since(start)
	assert.Assert(t, err != nil)
	assert.Assert(t, strings.Contains(err.Error(), "no cloud-init progress"), "unexpected error: %v", err)
	assert.Assert(t, elapsed < time.Second, "blocked probe exceeded idle timeout: %v", elapsed)

	select {
	case <-probeCanceled:
	case <-time.After(time.Second):
		t.Fatal("blocked probe context was not canceled on idle timeout")
	}
}

func TestWaitForRequirementsFirstBootOverallTimeoutEvenWithProgress(t *testing.T) {
	var a *HostAgent
	a = &HostAgent{
		instConfig:            linuxGuestConfig(false),
		showProgress:          true,
		requirementSleep:      5 * time.Millisecond,
		finalWaitIdleDuration: 500 * time.Millisecond,
		finalWaitMaxDuration:  120 * time.Millisecond,
		requirementRunner: func(_ context.Context, _ requirement) error {
			a.recordCloudInitActivity()
			return errors.New("still installing")
		},
	}

	start := time.Now()
	err := a.waitForRequirements(t.Context(), "final", []requirement{{
		description: "boot scripts must have finished",
		debugHint:   "check log",
	}})
	elapsed := time.Since(start)
	assert.Assert(t, err != nil)
	assert.Assert(t, strings.Contains(err.Error(), "exceeded overall wait limit"), "unexpected error: %v", err)
	assert.Assert(t, elapsed < time.Second, "overall timeout took too long: %v", elapsed)
}

func TestWaitForRequirementsRespectsParentContextCancel(t *testing.T) {
	for _, showProgress := range []bool{false, true} {
		name := "normal"
		if showProgress {
			name = "first_boot_progress"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			a := &HostAgent{
				instConfig:            linuxGuestConfig(false),
				showProgress:          showProgress,
				requirementSleep:      5 * time.Second,
				finalWaitIdleDuration: 5 * time.Second,
				finalWaitMaxDuration:  10 * time.Second,
				requirementRunner: func(_ context.Context, _ requirement) error {
					return errors.New("not ready")
				},
			}
			go func() {
				time.Sleep(40 * time.Millisecond)
				cancel()
			}()

			start := time.Now()
			err := a.waitForRequirements(ctx, "final", []requirement{{
				description: "boot scripts must have finished",
				debugHint:   "check log",
			}})
			assert.Assert(t, errors.Is(err, context.Canceled), "expected context.Canceled, got: %v", err)
			assert.Assert(t, time.Since(start) < time.Second, "cancellation did not interrupt wait")
		})
	}
}
