package cage

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

const (
	testMiB = uint64(1 << 20)
	testGiB = uint64(1 << 30)
)

// pulseGuest is a synthetic guest for policy tests. bootTotal is its MemTotal
// with no balloon (maximum minus what firmware and the kernel keep), used is
// what it uses, and balloon what it has acknowledged. Values are chosen to
// exercise the policy; they are not measurements of any VM.
type pulseGuest struct {
	maximum, bootTotal, used, balloon uint64
}

func (g pulseGuest) sample() ResourceSample {
	total := g.bootTotal - g.balloon
	return ResourceSample{Total: total, Available: total - g.used, Balloon: g.balloon}
}

// started runs a pulse policy under sustained host pressure until it lowers
// the target, and returns the policy, the first target and when it was set.
func startedPulse(t *testing.T, g pulseGuest, now time.Time) (memoryPolicy, time.Time) {
	t.Helper()
	p := memoryPolicy{maximum: g.maximum, target: g.maximum, pulse: true}
	if got := p.next(now, g.sample(), true); got != g.maximum {
		t.Fatalf("lowered on the first pressured sample: %d", got)
	}
	if got := p.next(now.Add(hostPressureReclaimDelay-time.Second), g.sample(), true); got != g.maximum {
		t.Fatalf("lowered before host pressure was sustained: %d", got)
	}
	at := now.Add(hostPressureReclaimDelay)
	p.target = p.next(at, g.sample(), true)
	if p.target >= g.maximum {
		t.Fatal("no pulse under sustained host pressure")
	}
	return p, at
}

// A guest with plenty of reclaimable memory can see a sudden burst even
// before it has acknowledged the first balloon request.
func TestPulseFirstStepIsSmallAndAGrowingGuestGetsItsBudgetBack(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 11*testGiB - 7987*testMiB}
	p, at := startedPulse(t, g, now)
	if drop := g.maximum - p.target; drop > pulseStepMax {
		t.Fatalf("first step removed %d MiB", drop/testMiB)
	}
	// Before the balloon is acknowledged the guest uses 3 GiB more.
	g.used += 3 * testGiB
	if got := p.next(at.Add(2*time.Second), g.sample(), true); got != g.maximum {
		t.Fatalf("guest using %d MiB kept a %d MiB target", g.used/testMiB, got/testMiB)
	}
}

// Steady guest, acknowledging every step: steps are small, never below the
// guest's use plus its reserve and boot-reserved memory, and the pulse ends
// with the full budget.
func TestPulseStepsDownSafelyAndRestoresTheBudget(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 3200 * testMiB}
	p, at := startedPulse(t, g, now)
	hidden := g.maximum - g.bootTotal
	lowest, steps := p.target, 1
	previous := g.maximum
	for elapsed := 2 * time.Second; elapsed < 2*time.Minute; elapsed += 2 * time.Second {
		if previous-p.target > pulseStepMax {
			t.Fatalf("step of %d MiB", (previous-p.target)/testMiB)
		}
		if p.target < g.used+hidden+testGiB {
			t.Fatalf("target %d MiB leaves less than 1 GiB beyond use %d MiB and %d MiB reserved at boot", p.target/testMiB, g.used/testMiB, hidden/testMiB)
		}
		lowest = min(lowest, p.target)
		g.balloon = g.maximum - p.target
		got := p.next(at.Add(elapsed), g.sample(), true)
		if got == g.maximum {
			if lowest > g.used+hidden+3*testGiB {
				t.Fatalf("pulse ended at %d MiB, far above the guest's need", lowest/testMiB)
			}
			if steps < 3 {
				t.Fatalf("reached %d MiB in %d steps", lowest/testMiB, steps)
			}
			return
		}
		if got < p.target {
			steps++
		}
		previous, p.target = p.target, got
	}
	t.Fatal("pulse never restored the full budget")
}

func TestPulseNeverStepsBeforeAcknowledgementAndEndsOnSilence(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 3 * testGiB}
	p, at := startedPulse(t, g, now)
	first := p.target
	for elapsed := 2 * time.Second; elapsed < pulseStepTimeout; elapsed += 2 * time.Second {
		if got := p.next(at.Add(elapsed), g.sample(), true); got != first {
			t.Fatalf("changed an unacknowledged step to %d after %v", got, elapsed)
		}
	}
	if got := p.next(at.Add(pulseStepTimeout), g.sample(), true); got != g.maximum {
		t.Fatalf("unacknowledged step still capped at %d", got)
	}
}

func TestPulseEndsWhenUseRisesAfterPartialReclaim(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 16 * testGiB, bootTotal: 15 * testGiB, used: 3 * testGiB}
	p, at := startedPulse(t, g, now)
	for i := 1; i <= 2; i++ {
		g.balloon = g.maximum - p.target
		got := p.next(at.Add(time.Duration(i)*2*time.Second), g.sample(), true)
		if got >= p.target {
			t.Fatalf("step %d did not continue: %d", i, got)
		}
		p.target = got
	}
	g.balloon = g.maximum - p.target
	g.used += pulseGrowthLimit + 64*testMiB
	if got := p.next(at.Add(6*time.Second), g.sample(), true); got != g.maximum {
		t.Fatalf("rising use kept a partial target of %d", got)
	}
}

// A guest whose MemTotal is far below the VM size: the reserved part counts
// as use, so the target never squeezes what the guest actually sees.
func TestPulseCountsBootReservedMemory(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 9 * testGiB, used: 3 * testGiB}
	p, at := startedPulse(t, g, now)
	for elapsed := 2 * time.Second; p.target < g.maximum; elapsed += 2 * time.Second {
		if seen := p.target - (g.maximum - g.bootTotal); seen < g.used+testGiB {
			t.Fatalf("guest would see %d MiB for %d MiB in use", seen/testMiB, g.used/testMiB)
		}
		g.balloon = g.maximum - p.target
		p.target = p.next(at.Add(elapsed), g.sample(), true)
	}
}

// A balloon left from an earlier pulse is neither mistaken for the
// acknowledgement of a new step nor followed by a new pulse.
func TestPulseIgnoresAStaleBalloon(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 3 * testGiB, balloon: 2 * testGiB}
	p := memoryPolicy{maximum: g.maximum, target: g.maximum, pulse: true}
	for elapsed := time.Duration(0); elapsed <= 5*time.Minute; elapsed += 2 * time.Second {
		if got := p.next(now.Add(elapsed), g.sample(), true); got != g.maximum {
			t.Fatalf("pulse started over a %d MiB balloon: %d", g.balloon/testMiB, got)
		}
	}
	g.balloon = pulseDeflatedLimit - testMiB
	if got := p.next(now.Add(5*time.Minute+2*time.Second), g.sample(), true); got >= g.maximum {
		t.Fatal("no pulse once the old balloon was released")
	} else {
		p.target = got
	}
	if g.balloon >= g.maximum-p.target {
		t.Fatal("old balloon already counts as acknowledgement")
	}
	if got := p.next(now.Add(5*time.Minute+4*time.Second), g.sample(), true); got != p.target {
		t.Fatalf("took the old balloon as acknowledgement: %d", got)
	}
}

func TestPulseCompletesSafeReclaimAfterWarningClears(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		maximum, used, wantFloor uint64
	}{
		{"six GiB available", 12 * testGiB, 6 * testGiB, 7936 * testMiB},
		{"large manual budget", 24 * testGiB, 4 * testGiB, 5376 * testMiB},
		{"last safe quarter GiB", 8 * testGiB, 6 * testGiB, 7936 * testMiB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := pulseGuest{maximum: tc.maximum, bootTotal: tc.maximum, used: tc.used}
			p, at := startedPulse(t, g, time.Now())
			for elapsed := 2 * time.Second; elapsed <= time.Minute; elapsed += 2 * time.Second {
				g.balloon = g.maximum - p.target
				next := p.next(at.Add(elapsed), g.sample(), false)
				if next == g.maximum {
					if p.target != tc.wantFloor {
						t.Fatalf("stopped at %d MiB, want %d MiB", p.target/testMiB, tc.wantFloor/testMiB)
					}
					p.target, g.balloon = next, 0
					if got := p.next(at.Add(5*time.Minute), g.sample(), false); got != g.maximum {
						t.Fatal("another pulse began without a new warning")
					}
					return
				}
				if next < tc.wantFloor || next >= p.target || p.target-next > pulseStepMax {
					t.Fatalf("unsafe step %d -> %d", p.target, next)
				}
				p.target = next
			}
			t.Fatal("did not restore full budget")
		})
	}
}

func TestPulseRestoresBudgetOnGuestPressureOrReset(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 3 * testGiB}
	cases := map[string]func(p *memoryPolicy, at time.Time) uint64{
		"guest low on memory": func(p *memoryPolicy, at time.Time) uint64 {
			return p.next(at, ResourceSample{Total: g.bootTotal, Available: 1 * testGiB}, true)
		},
		"guest memory stall": func(p *memoryPolicy, at time.Time) uint64 {
			s := g.sample()
			s.Stall = 1.5
			return p.next(at, s, true)
		},
		"lost observation": func(p *memoryPolicy, at time.Time) uint64 {
			p.resetTimers()
			return p.next(at, g.sample(), true)
		},
		"guest grows after warning clears": func(p *memoryPolicy, at time.Time) uint64 {
			s := g.sample()
			s.Available -= testGiB
			return p.next(at, s, false)
		},
	}
	for name, step := range cases {
		t.Run(name, func(t *testing.T) {
			p, at := startedPulse(t, g, now)
			if got := step(&p, at.Add(2*time.Second)); got != g.maximum {
				t.Fatalf("still capped at %d", got)
			}
		})
	}
}

func TestPulseNeverCapsWithoutHostPressureOrForABusyGuest(t *testing.T) {
	// Regression for 26a46d3e: a calm host never caps the guest.
	now := time.Now()
	maximum := 8 * testGiB
	for name, c := range map[string]struct {
		s            ResourceSample
		hostPressure bool
	}{
		"calm host":       {pulseGuest{maximum, 7 * testGiB, 1 * testGiB, 0}.sample(), false},
		"no safe surplus": {pulseGuest{maximum, 7 * testGiB, 5*testGiB + 256*testMiB, 0}.sample(), true},
		"guest pressure":  {ResourceSample{Total: 7 * testGiB, Available: 512 * testMiB}, true},
		"guest stall":     {ResourceSample{Total: 7 * testGiB, Available: 5 * testGiB, Stall: 2}, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := memoryPolicy{maximum: maximum, target: maximum, pulse: true}
			for elapsed := time.Duration(0); elapsed <= 10*time.Minute; elapsed += 2 * time.Second {
				if got := p.next(now.Add(elapsed), c.s, c.hostPressure); got != maximum {
					t.Fatalf("capped to %d after %v", got, elapsed)
				}
			}
		})
	}
}

func TestPulseSpacing(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 3 * testGiB}
	p, at := startedPulse(t, g, now)
	// End it through the guest stalling, then keep the host pressured.
	s := g.sample()
	s.Stall = 2
	p.target = p.next(at.Add(2*time.Second), s, true)
	for elapsed := 4 * time.Second; elapsed < pulseReclaimInterval; elapsed += 2 * time.Second {
		if got := p.next(at.Add(elapsed), g.sample(), true); got != g.maximum {
			t.Fatalf("new pulse %v after the last one began", elapsed)
		}
	}
	if got := p.next(at.Add(pulseReclaimInterval), g.sample(), true); got >= g.maximum {
		t.Fatal("no pulse after the interval")
	}
}

func TestPulsePreservesMinimumGuestBudget(t *testing.T) {
	g := pulseGuest{maximum: 2 * testGiB, bootTotal: 1920 * testMiB, used: 128 * testMiB}
	p := memoryPolicy{maximum: g.maximum, target: g.maximum, pulse: true}
	now := time.Now()
	for i := range 3 {
		if got := p.next(now.Add(time.Duration(i)*hostPressureReclaimDelay), g.sample(), true); got != g.maximum {
			t.Fatalf("small VM capped at %d MiB", got/testMiB)
		}
	}
}

func TestPulseTotalTimeIsBoundedForSlowAcknowledgements(t *testing.T) {
	g := pulseGuest{maximum: 16 * testGiB, bootTotal: 15 * testGiB, used: 3 * testGiB}
	p, at := startedPulse(t, g, time.Now())
	// Acknowledging just before each individual timeout must not keep
	// the guest below its maximum for the full two-minute interval.
	g.balloon = g.maximum - p.target
	p.target = p.next(at.Add(16*time.Second), g.sample(), true)
	if p.target == g.maximum {
		t.Fatal("pulse ended before the second step")
	}
	g.balloon = g.maximum - p.target
	if got := p.next(at.Add(pulseBaseTimeout), g.sample(), true); got != g.maximum {
		t.Fatalf("slow acknowledgements kept guest capped at %d", got)
	}
}

func TestResourceManagerPulseRestoresBudget(t *testing.T) {
	for _, event := range []string{"probe failure", "guest OOM"} {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				const maximum = 12 * testGiB
				var requests []uint64
				read := func(context.Context, string) ([]byte, error) {
					kills := 0
					if len(requests) > 0 {
						if event == "probe failure" {
							return nil, errors.New("probe failed")
						}
						kills = 1
					}
					return []byte(fmt.Sprintf("MemTotal: %d\nMemAvailable: %d\nSwapTotal: 0\nSwapFree: 0\noom_kill %d\nballoon_inflate 0\nballoon_deflate 0\npage_size 4096\ncpu 10 0 5 20 2 0 0 0 0 0\nboot 12345678-1234-1234-1234-123456789012\n",
						11*testGiB>>10, 8*testGiB>>10, kills)), nil
				}
				set := func(_ context.Context, target uint64) error {
					requests = append(requests, target)
					return nil
				}
				// Simulate a warning without changing the critical signal used
				// by network recovery. No real guest or memory pressure involved.
				stop := startResourceManager(t.Context(), dir, maximum, 2, true, read, set, func() (bool, bool) { return true, false })
				time.Sleep(hostPressureReclaimDelay + 5*time.Second)
				stop()
				if len(requests) != 2 || requests[0] >= maximum || maximum-requests[0] > pulseStepMax || requests[1] != maximum {
					t.Fatalf("unexpected memory targets: %v", requests)
				}
				status, err := ReadResourceStatus(dir)
				if err != nil {
					t.Fatal(err)
				}
				if !status.HostWarning || status.HostPressure || status.Target != maximum {
					t.Fatalf("incorrect pressure or target: %+v", status)
				}
			})
		})
	}
}
