package cage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

// Values below are synthetic inputs for the controller, not measurements.
const (
	testMiB = uint64(1 << 20)
	testGiB = uint64(1 << 30)
)

// pulseGuest is a synthetic guest: bootTotal is MemTotal without a balloon,
// used what it uses, balloon what it acknowledged.
type pulseGuest struct{ maximum, bootTotal, used, balloon uint64 }

func (g pulseGuest) sample() ResourceSample {
	total := g.bootTotal - g.balloon
	return ResourceSample{Total: total, Available: total - g.used, Balloon: g.balloon}
}

// A sudden burst can precede the first balloon acknowledgement.
func TestPulseFirstStepIsSmallAndGrowthGivesTheBudgetBack(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 11*testGiB - 7987*testMiB}
	r := reclaimPulse{maximum: g.maximum}
	target := r.start(now, g.sample(), g.maximum, "host_warning", "")
	r.accepted(now, g.maximum, target)
	if g.maximum-target > pulseStepMax {
		t.Fatalf("first step removed %d MiB", (g.maximum-target)/testMiB)
	}
	g.used += 3 * testGiB // before the balloon is acknowledged
	next, result := r.next(now.Add(2*time.Second), g.sample(), target, false, true)
	if next != g.maximum || result != reclaimGuestGrew {
		t.Fatalf("guest using %d MiB kept %d MiB (%s)", g.used/testMiB, next/testMiB, result)
	}
}

// A steady guest acknowledging each step: small steps, never below its use
// plus 1 GiB and the memory hidden from MemTotal, then the full budget back.
func TestPulseStepsDownSafelyAndCompletes(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 9 * testGiB, used: 3 * testGiB}
	hidden := g.maximum - g.bootTotal
	r := reclaimPulse{maximum: g.maximum}
	target := r.start(now, g.sample(), g.maximum, "host_warning", "")
	previous := g.maximum
	for i := 1; ; i++ {
		at := now.Add(time.Duration(i) * resourceSampleInterval)
		r.accepted(at, previous, target)
		if previous-target > pulseStepMax || target < g.used+hidden+testGiB {
			t.Fatalf("step to %d MiB from %d MiB", target/testMiB, previous/testMiB)
		}
		if next, _ := r.next(at, g.sample(), target, false, true); next != target {
			t.Fatal("stepped before the guest acknowledged")
		}
		g.balloon = g.maximum - target
		next, result := r.next(at.Add(time.Second), g.sample(), target, false, true)
		if next == g.maximum {
			r.finish(at, result)
			if result != reclaimRestoring || !r.last.Active || !r.last.RestorePending || r.last.Steps < 3 || r.last.AcknowledgedBytes != g.balloon || r.last.RequestedBytes != g.balloon {
				t.Fatalf("unexpected recovery after %d steps: %+v", r.last.Steps, r.last)
			}
			return
		}
		previous, target = target, next
	}
}

func TestPulseMinimumGainAndPreviousBalloon(t *testing.T) {
	now := time.Now()
	g := pulseGuest{12 * testGiB, 11 * testGiB, 8 * testGiB, pulseDeflatedLimit - testMiB}
	r := reclaimPulse{maximum: g.maximum}
	if reason := r.blocked(g.sample(), g.maximum, false); reason != "" {
		t.Fatal("exactly 512 MiB to return:", reason)
	}
	target := r.start(now, g.sample(), g.maximum, "manual", "")
	r.accepted(now, g.maximum, target)
	if next, _ := r.next(now.Add(resourceSampleInterval), g.sample(), target, false, true); next != target || g.maximum-target != 512*testMiB {
		t.Fatalf("previous balloon counted as acknowledgement: %d -> %d", target, next)
	}
	// A small increase in swap use can push the safe floor above the last
	// step without crossing the growth threshold.
	g.balloon = g.maximum - target
	s := g.sample()
	s.SwapTotal = testMiB
	if next, result := r.next(now.Add(2*resourceSampleInterval), s, target, false, true); next != g.maximum || result != reclaimBelowNeed {
		t.Fatalf("target below need: %d %s", next, result)
	}
}

// Acknowledging every second sample leaves enough time for a 24 or 32 GiB
// guest. Even with a much larger budget the deadline stays below the interval.
func TestPulseDeadlineAllowsTwoSamplesPerStep(t *testing.T) {
	for _, size := range []uint64{24, 32, 64} {
		t.Run(fmt.Sprintf("%dGiB", size), func(t *testing.T) {
			g := pulseGuest{maximum: size * testGiB, bootTotal: (size - 1) * testGiB, used: 2 * testGiB}
			r := reclaimPulse{maximum: g.maximum}
			now := time.Now()
			target := r.start(now, g.sample(), g.maximum, "host_warning", "")
			previous := g.maximum
			for at := now; at.Before(now.Add(pulseReclaimInterval)); {
				r.accepted(at, previous, target)
				at = at.Add(resourceSampleInterval)
				next, result := r.next(at, g.sample(), target, false, true)
				if result == "" {
					if next != target {
						t.Fatal("stepped without acknowledgement")
					}
					at = at.Add(resourceSampleInterval)
					g.balloon = g.maximum - target
					next, result = r.next(at, g.sample(), target, false, true)
				}
				if result != "" {
					want := reclaimRestoring
					if size == 64 {
						want = reclaimDeadline
					}
					if result != want || next != g.maximum || at.Sub(now) >= pulseReclaimInterval ||
						(result == reclaimRestoring && target != 4352*testMiB) || (result == reclaimDeadline && at.Before(r.deadline)) {
						t.Fatalf("after %d steps, %v: result=%s target=%d", r.last.Steps, at.Sub(now), result, next)
					}
					return
				}
				previous, target = target, next
			}
			t.Fatal("still capped at the next interval")
		})
	}
}

func TestSmartStartsOnlyOnSustainedPressureAndSpacesPasses(t *testing.T) {
	now := time.Now()
	g := pulseGuest{maximum: 12 * testGiB, bootTotal: 11 * testGiB, used: 3 * testGiB}
	r := reclaimPulse{maximum: g.maximum}
	if got := r.smart(now, g.sample(), g.maximum, false, false); got != g.maximum {
		t.Fatal("calm host capped the guest")
	}
	for _, d := range []time.Duration{0, hostPressureReclaimDelay - time.Second} {
		if got := r.smart(now.Add(d), g.sample(), g.maximum, true, false); got != g.maximum {
			t.Fatal("started on a transient warning")
		}
	}
	start := now.Add(hostPressureReclaimDelay)
	target := r.smart(start, g.sample(), g.maximum, true, false)
	if target >= g.maximum {
		t.Fatal("no pass on sustained pressure")
	}
	r.accepted(start, g.maximum, target)
	r.finish(start, reclaimGuestPressure)
	r.accepted(start, target, g.maximum)
	if got := r.smart(start.Add(pulseReclaimInterval-time.Second), g.sample(), g.maximum, true, false); got != g.maximum {
		t.Fatal("passes not spaced")
	}
	if got := r.smart(start.Add(pulseReclaimInterval), g.sample(), g.maximum, true, false); got >= g.maximum {
		t.Fatal("no pass at interval")
	}
	for name, g := range map[string]pulseGuest{
		"old balloon":      {g.maximum, g.bootTotal, g.used, pulseDeflatedLimit},
		"little to return": {g.maximum, g.bootTotal, 8*testGiB + 256*testMiB, 0},
		"minimum budget":   {2 * testGiB, 1920 * testMiB, 128 * testMiB, 0},
	} {
		s := g.sample()
		r := reclaimPulse{maximum: g.maximum}
		r.smart(now, s, g.maximum, true, false)
		if got := r.smart(now.Add(time.Minute), s, g.maximum, true, false); got != g.maximum {
			t.Fatal(name, "started a pass")
		}
	}
}

// fakeVZ runs the real probe, target and status loop on a synthetic guest.
// Each advance waits for the manager to finish the sample before changing
// its inputs or inspecting the accepted target.
type fakeVZ struct {
	pulseGuest
	dir                       string
	mode                      MemoryReclaimMode
	warning, critical         bool
	probeFailure, reject, lag bool
	rejectRestore             int // reject this many full-budget targets
	boot, kills               int
	stall                     int
	target                    uint64
	sets                      []uint64
	probe                     chan struct{}
	onSet                     func()
	editProbe                 func(string) string
}

func (g *fakeVZ) read(context.Context, string) ([]byte, error) {
	<-g.probe
	if g.probeFailure {
		return nil, errors.New("probe failed")
	}
	if !g.lag {
		g.balloon = g.maximum - g.target
	}
	data := fmt.Sprintf("MemTotal: %d\nMemAvailable: %d\nSwapTotal: 0\nSwapFree: 0\noom_kill %d\nballoon_inflate %d\nballoon_deflate 0\npage_size 4096\nmemory_psi some avg10=%d\nboot %08d-1234-1234-1234-123456789012\n",
		g.bootTotal>>10, g.sample().Available>>10, g.kills, g.balloon/4096, g.stall, g.boot)
	if g.editProbe != nil {
		data = g.editProbe(data)
	}
	return []byte(data), nil
}

func (g *fakeVZ) set(_ context.Context, value uint64) error {
	g.sets = append(g.sets, value)
	if g.reject {
		return errors.New("rejected")
	}
	if value == g.maximum && g.rejectRestore > 0 {
		g.rejectRestore--
		return errors.New("rejected")
	}
	g.target = value
	if g.onSet != nil {
		g.onSet()
	}
	return nil
}

func runReclaimManager(t *testing.T, mode MemoryReclaimMode, test func(*testing.T, *fakeVZ)) {
	t.Helper()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		g := &fakeVZ{pulseGuest: pulseGuest{12 * testGiB, 11 * testGiB, 3 * testGiB, 0}, dir: dir, mode: mode}
		g.target = g.maximum
		g.probe = make(chan struct{})
		hooks := resourceHooks{levels: func() (bool, bool) { return g.warning, g.critical }}
		if mode != "" {
			hooks.mode = func() MemoryReclaimMode { return g.mode }
		}
		stop := startResourceManager(t.Context(), dir, g.maximum, 2, g.read, g.set, hooks)
		defer stop()
		synctest.Wait()
		test(t, g)
	})
}

func (g *fakeVZ) tick(d time.Duration) {
	// The send publishes the test's inputs to the next probe, advancing
	// virtual time to its tick. Wait synchronizes the results back to us.
	for range d / resourceSampleInterval {
		g.probe <- struct{}{}
		synctest.Wait()
	}
}

func (g *fakeVZ) advance(t *testing.T, d time.Duration) ResourceStatus {
	t.Helper()
	g.tick(d)
	status, err := ReadResourceStatus(g.dir)
	if err != nil || (g.mode != "") != (status.Reclaim != nil) || status.Target != g.target {
		t.Fatalf("bad resource status: %+v %v", status, err)
	}
	return status
}

func (g *fakeVZ) request(t *testing.T) string {
	t.Helper()
	id, err := RequestMemoryRelease(g.dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Standard and manual without a request must match the released policy
// throughout a warning, sustained critical pressure and recovery.
func TestStandardModeKeepsTheReleasedPolicy(t *testing.T) {
	for _, mode := range []MemoryReclaimMode{"", MemoryReclaimStandard, MemoryReclaimManual} {
		t.Run(string(mode), func(t *testing.T) {
			runReclaimManager(t, mode, func(t *testing.T, g *fakeVZ) {
				g.warning = true
				if mode == MemoryReclaimStandard {
					// A delayed manual request must not affect the standard policy.
					g.advance(t, resourceSampleInterval)
					g.request(t)
				}
				status := g.advance(t, hostPressureReclaimDelay+2*resourceSampleInterval)
				if len(g.sets) != 0 || status.HostPressure || status.HostWarning != (mode != "") {
					t.Fatalf("a warning changed the critical signal or budget: %+v", status)
				}
				if mode == "" {
					data, err := os.ReadFile(filepath.Join(g.dir, "cage-resources.json"))
					var fields map[string]json.RawMessage
					if err != nil || json.Unmarshal(data, &fields) != nil || fields["memory_reclaim"] != nil || fields["host_memory_warning"] != nil {
						t.Fatalf("unexpected non-VZ status: %s %v", data, err)
					}
				} else if status.Reclaim.Mode != mode || status.Reclaim.Active {
					t.Fatalf("unexpected mode: %+v", status.Reclaim)
				}
				if mode == MemoryReclaimStandard && status.Reclaim.Result != reclaimModeChanged {
					t.Fatalf("manual request not discarded: %+v", status.Reclaim)
				}
				reference := memoryPolicy{maximum: g.maximum, target: g.maximum}
				for i := range 21 {
					g.critical = i < 13
					status := g.advance(t, resourceSampleInterval)
					reference.target = reference.next(time.Now(), *status.Guest, g.critical)
					if status.HostPressure != g.critical || g.target != reference.target {
						t.Fatalf("sample %d: got %d want %d", i, g.target, reference.target)
					}
				}
				if len(g.sets) < 2 || g.target != g.maximum {
					t.Fatalf("no shrink and recovery: %v", g.sets)
				}
			})
		})
	}
}

func TestPulseRequiresCompleteMeasurements(t *testing.T) {
	for _, field := range []string{"memory_psi some avg10=0", "avg10=0", "balloon_inflate 0", "balloon_deflate 0", "page_size 4096", "SwapTotal: 0", "SwapFree: 0"} {
		t.Run(field, func(t *testing.T) {
			runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
				g.advance(t, resourceSampleInterval)
				id := g.request(t)
				g.editProbe = func(data string) string { return strings.Replace(data, field, "unavailable", 1) }
				s := g.advance(t, resourceSampleInterval)
				if s.Error == "" || s.Reclaim.Request != id || s.Reclaim.Result != reclaimProbeFailed || len(g.sets) != 0 {
					t.Fatalf("incomplete manual probe: %+v, targets %v", s.Reclaim, g.sets)
				}
				g.mode, g.warning = MemoryReclaimSmart, true
				if s = g.advance(t, time.Minute); s.Error == "" || len(g.sets) != 0 {
					t.Fatalf("incomplete smart probe: %+v, targets %v", s.Reclaim, g.sets)
				}
				g.mode = MemoryReclaimStandard
				if s = g.advance(t, resourceSampleInterval); s.Error != "" || s.Guest == nil {
					t.Fatalf("standard mode rejected legacy probe: %+v", s)
				}
			})
		})
	}
}

// A reported zero is a guest without swap; an absent line is unknown use.
// Both parse for the standard policy, only the former counts for reclaim.
func TestReclaimProbeDistinguishesMissingSwapFromZero(t *testing.T) {
	probe := func(swap ...string) []byte {
		lines := append([]string{"MemTotal: 12582912", "MemAvailable: 9437184"}, swap...)
		lines = append(lines, "oom_kill 0", "balloon_inflate 0", "balloon_deflate 0", "page_size 4096",
			"memory_psi some avg10=0", "boot 00000000-1234-1234-1234-123456789012")
		return []byte(strings.Join(lines, "\n") + "\n")
	}
	for name, c := range map[string]struct {
		swap             []string
		incomplete       bool
		total, available uint64
	}{
		"zero":         {[]string{"SwapTotal: 0", "SwapFree: 0"}, false, 0, 0},
		"in use":       {[]string{"SwapTotal: 1048576", "SwapFree: 524288"}, false, testGiB, 512 * testMiB},
		"no SwapTotal": {[]string{"SwapFree: 0"}, true, 0, 0},
		"no SwapFree":  {[]string{"SwapTotal: 0"}, true, 0, 0},
		"neither":      {nil, true, 0, 0},
	} {
		s, err := parseResources(probe(c.swap...))
		if err != nil || s.reclaimIncomplete != c.incomplete || s.SwapTotal != c.total || s.SwapFree != c.available {
			t.Fatalf("%s: %+v incomplete=%v %v", name, s, s.reclaimIncomplete, err)
		}
	}
}

func TestPulseMissingCounterCannotConfirmRecovery(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.advance(t, resourceSampleInterval)
		g.request(t)
		g.advance(t, resourceSampleInterval)
		g.editProbe = func(data string) string { return strings.Replace(data, "balloon_deflate 0", "", 1) }
		s := g.advance(t, 2*resourceSampleInterval)
		if s.Error == "" || s.Reclaim.Result != reclaimProbeFailed || !s.Reclaim.RestorePending || g.target != g.maximum {
			t.Fatalf("missing counter authorized recovery: %+v, targets %v", s.Reclaim, g.sets)
		}
		g.editProbe = nil
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.RestorePending || got.Active {
			t.Fatalf("valid confirmation ignored: %+v", got)
		}
	})
}

func TestSmartModeStopsAndRestoresTheBudget(t *testing.T) {
	for reason, interrupt := range map[string]func(*fakeVZ){
		reclaimHostCalm:      func(g *fakeVZ) { g.warning = false },
		reclaimGuestGrew:     func(g *fakeVZ) { g.used += pulseGrowthLimit + testMiB },
		reclaimProbeFailed:   func(g *fakeVZ) { g.probeFailure = true; g.critical = true },
		reclaimRestarted:     func(g *fakeVZ) { g.boot++ },
		reclaimModeChanged:   func(g *fakeVZ) { g.mode = MemoryReclaimStandard; g.critical = true },
		reclaimGuestPressure: func(g *fakeVZ) { g.kills++ },
		"guest stall":        func(g *fakeVZ) { g.stall = 2 },
	} {
		t.Run(reason, func(t *testing.T) {
			runReclaimManager(t, MemoryReclaimSmart, func(t *testing.T, g *fakeVZ) {
				g.warning = true
				status := g.advance(t, hostPressureReclaimDelay+2*resourceSampleInterval)
				if !status.Reclaim.Active || status.Reclaim.Steps != 2 || status.HostPressure || !status.HostWarning {
					t.Fatalf("pass did not continue: %+v", status.Reclaim)
				}
				interrupt(g)
				status = g.advance(t, resourceSampleInterval)
				if reason == "guest stall" {
					reason = reclaimGuestPressure
				}
				if got := status.Reclaim; got.Active || got.Result != reason || got.Steps != 2 || g.target != g.maximum || status.HostWarning != g.warning || status.HostPressure != g.critical {
					t.Fatalf("did not stop on %s: %+v, targets %v", reason, got, g.sets)
				}
			})
		})
	}
}

func TestSmartRequiresUninterruptedWarning(t *testing.T) {
	runReclaimManager(t, MemoryReclaimSmart, func(t *testing.T, g *fakeVZ) {
		g.warning = true
		g.advance(t, hostPressureReclaimDelay)
		g.probeFailure = true
		g.advance(t, resourceSampleInterval)
		g.probeFailure = false
		g.advance(t, hostPressureReclaimDelay)
		g.warning = false
		g.advance(t, resourceSampleInterval)
		g.warning, g.lag = true, true
		g.advance(t, hostPressureReclaimDelay)
		if len(g.sets) != 0 {
			t.Fatal("transient warning started pass", g.sets)
		}
		g.advance(t, resourceSampleInterval)
		s := g.advance(t, pulseStepTimeout-resourceSampleInterval).Reclaim
		if !s.Active || s.Steps != 1 || len(g.sets) != 1 {
			t.Fatalf("waiting for first acknowledgement: %+v", s)
		}
		s = g.advance(t, resourceSampleInterval).Reclaim
		if s.Result != reclaimStepTimeout || s.AcknowledgedBytes != 0 || g.target != g.maximum {
			t.Fatalf("missing acknowledgement not handled: %+v", s)
		}
	})
}

func TestRejectedStepEndsThePass(t *testing.T) {
	runReclaimManager(t, MemoryReclaimSmart, func(t *testing.T, g *fakeVZ) {
		g.warning = true
		g.advance(t, hostPressureReclaimDelay+resourceSampleInterval)
		g.reject = true
		got := g.advance(t, resourceSampleInterval).Reclaim
		if got.Active || got.Result != reclaimSetFailed || got.Steps != 1 || got.RequestedBytes != pulseStepMax || got.AcknowledgedBytes != pulseStepMax {
			t.Fatalf("rejected step counted or retried: %+v", got)
		}
		g.mode, g.critical, g.probeFailure = MemoryReclaimStandard, true, true
		g.advance(t, 2*resourceSampleInterval)
		g.probeFailure, g.reject = false, false
		got = g.advance(t, resourceSampleInterval).Reclaim
		if len(g.sets) != 5 || g.target != g.maximum || got.Result != reclaimSetFailed {
			t.Fatalf("budget not restored: %v, %+v", g.sets, got)
		}
		for _, target := range g.sets[2:] {
			if target != g.maximum {
				t.Fatalf("rejected step retried: %v", g.sets)
			}
		}
	})
}

func TestSwitchFromHeldStandardTargetRetriesRecovery(t *testing.T) {
	runReclaimManager(t, MemoryReclaimStandard, func(t *testing.T, g *fakeVZ) {
		g.warning, g.critical = true, true
		g.advance(t, hostPressureReclaimDelay+resourceSampleInterval)
		g.mode, g.reject = MemoryReclaimSmart, true
		if got := g.advance(t, resourceSampleInterval); got.Error == "" || got.Target >= g.maximum {
			t.Fatalf("expected rejected restore: %+v", got)
		}
		g.mode, g.reject = MemoryReclaimManual, false
		if got := g.advance(t, resourceSampleInterval); got.Error != "" || got.Target != g.maximum {
			t.Fatalf("did not retry restore: %+v", got)
		}
	})
}

// The standard policy's balloon is no baseline: smart mode tracks giving its
// lower target back to the guest's confirmation like an interrupted pass.
// Without one it times out once, keeps reasserting the budget and starts
// nothing; a late confirmation keeps the timeout and allows a new pass.
func TestSwitchFromHeldStandardTargetTracksRecovery(t *testing.T) {
	runReclaimManager(t, MemoryReclaimStandard, func(t *testing.T, g *fakeVZ) {
		g.warning, g.critical = true, true
		held := g.advance(t, hostPressureReclaimDelay+2*resourceSampleInterval)
		balloon := g.maximum - held.Target
		if balloon != 3328*testMiB || held.Reclaim.RestorePending {
			t.Fatalf("standard policy did not hold a lower target: %+v %+v", held, held.Reclaim)
		}
		before := len(g.sets)
		g.mode, g.warning, g.critical = MemoryReclaimSmart, false, false
		// The VM accepts the full budget, the guest does not confirm it yet.
		g.onSet = func() { g.lag = g.target == g.maximum }
		status := g.advance(t, time.Minute)
		got := status.Reclaim
		if status.Target != g.maximum || status.Guest.Balloon != balloon || got.Active || !got.RestorePending ||
			got.Result != reclaimRestoreTimeout || got.EndedAt.IsZero() || len(g.sets) < before+3 {
			t.Fatalf("held target not tracked to recovery: %+v %+v, targets %v", status, got, g.sets)
		}
		for _, target := range g.sets[before:] {
			if target != g.maximum {
				t.Fatalf("recovery lowered the target: %v", g.sets)
			}
		}
		g.mode = MemoryReclaimManual
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.Active || !got.RestorePending || got.Result != reclaimRestoreTimeout {
			t.Fatalf("mode change ended the pending recovery: %+v", got)
		}
		id := g.request(t)
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.Active || !got.RestorePending || got.Request == id {
			t.Fatalf("a pass started before the guest confirmed the budget: %+v", got)
		}
		g.onSet, g.lag = nil, false
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.RestorePending || got.Active || got.Result != reclaimRestoreTimeout {
			t.Fatalf("late recovery lost the timeout result: %+v", got)
		}
		if got := g.advance(t, resourceSampleInterval).Reclaim; !got.Active || got.Request != id {
			t.Fatalf("request after the confirmed recovery: %+v", got)
		}
	})
}

// The standard policy can have submitted the full target by the time the
// user switches. Exercise both sides of the guest's acknowledgement, with
// no change to the standard driver's cadence before the switch.
func TestSwitchDuringStandardRecovery(t *testing.T) {
	for _, from := range []MemoryReclaimMode{MemoryReclaimStandard, MemoryReclaimManual} {
		for _, scenario := range []string{"confirmed", "late", "warning", "probe failure", "rejected retry"} {
			t.Run(string(from)+"/"+scenario, func(t *testing.T) {
				runReclaimManager(t, from, func(t *testing.T, g *fakeVZ) {
					g.critical, g.warning = true, true
					g.advance(t, hostPressureReclaimDelay+2*resourceSampleInterval)
					if g.target >= g.maximum {
						t.Fatal("expected a standard reduction")
					}
					g.critical, g.warning = false, false
					g.onSet = func() { g.lag = g.target == g.maximum }
					s := g.advance(t, hostCalmRestoreDelay+resourceSampleInterval)
					if g.target != g.maximum || s.Guest.Balloon < pulseDeflatedLimit || s.Reclaim.RestorePending {
						t.Fatalf("expected accepted but unconfirmed restore: %+v, targets %v", s, g.sets)
					}
					n := len(g.sets)
					g.mode, g.onSet = MemoryReclaimSmart, nil
					g.warning = scenario == "warning"
					g.lag = scenario != "confirmed"
					g.probeFailure = scenario == "probe failure"
					if scenario == "rejected retry" {
						g.rejectRestore = 100
					}
					s = g.advance(t, resourceSampleInterval)
					if !g.lag {
						if s.Reclaim.RestorePending || len(g.sets) != n {
							t.Fatal("a confirmed restore was submitted again")
						}
						return
					}
					if !s.Reclaim.RestorePending || s.Reclaim.Active {
						t.Fatalf("lost outstanding restore at handoff: %+v", s.Reclaim)
					}
					g.probeFailure = false
					s = g.advance(t, time.Minute)
					if !s.Reclaim.RestorePending || s.Reclaim.Result != reclaimRestoreTimeout || len(g.sets) <= n {
						t.Fatalf("missing timeout or retry: %+v, targets %v", s.Reclaim, g.sets)
					}
					for _, v := range g.sets[n:] {
						if v != g.maximum {
							t.Fatal("lowered before confirmation", g.sets)
						}
					}
					g.lag, g.warning = false, false
					s = g.advance(t, resourceSampleInterval)
					if s.Reclaim.RestorePending || s.Reclaim.Result != reclaimRestoreTimeout || s.Error != "" {
						t.Fatalf("late confirmation lost the timeout or left a block: %+v", s.Reclaim)
					}
					g.mode = MemoryReclaimManual
					g.advance(t, resourceSampleInterval)
					id := g.request(t)
					if next := g.advance(t, resourceSampleInterval).Reclaim; !next.Active || next.Request != id {
						t.Fatalf("next pass blocked: %+v", next)
					}
				})
			})
		}
	}
}

// A balloon that never deflates below the level a new pass requires does
// not confirm recovery, even when MemTotal stays short of its boot value.
func TestHeldStandardTargetConfirmedByDeflatedBalloonOnly(t *testing.T) {
	runReclaimManager(t, MemoryReclaimStandard, func(t *testing.T, g *fakeVZ) {
		g.warning, g.critical = true, true
		g.advance(t, hostPressureReclaimDelay+2*resourceSampleInterval)
		g.mode, g.warning, g.critical = MemoryReclaimSmart, false, false
		// The first restore is rejected, then accepted; the guest deflates
		// only part of the balloon at first.
		g.rejectRestore, g.lag = 1, true
		g.advance(t, resourceSampleInterval)
		if got := g.advance(t, resourceSampleInterval); got.Target != g.maximum || !got.Reclaim.RestorePending {
			t.Fatalf("rejected restore not retried: %+v %+v", got, got.Reclaim)
		}
		g.balloon = pulseDeflatedLimit
		if got := g.advance(t, resourceSampleInterval).Reclaim; !got.RestorePending {
			t.Fatalf("a partly deflated balloon confirmed recovery: %+v", got)
		}
		// The kernel keeps some pages: MemTotal stays below its boot value.
		g.balloon, g.bootTotal = 0, g.bootTotal-64*testMiB
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.RestorePending || got.Result != reclaimModeChanged {
			t.Fatalf("deflated balloon did not confirm recovery: %+v", got)
		}
	})
}

// The pulse floor rounds the exact byte count up to 256 MiB, so a guest just
// above 11.5 GiB of need has only 256 MiB to give and no pass starts. The
// standard policy keeps its released arithmetic.
func TestPulseFloorRoundsExactBytesUp(t *testing.T) {
	if got := guestBudget(12*testGiB, 9*testGiB+4096); got != 11*testGiB+512*testMiB {
		t.Fatalf("standard budget changed: %d MiB", got/testMiB)
	}
	for _, c := range []struct {
		extra, floor uint64
		start        bool
	}{{0, 11*testGiB + 512*testMiB, true}, {4096, 11*testGiB + 768*testMiB, false}, {testMiB, 11*testGiB + 768*testMiB, false}} {
		t.Run(fmt.Sprint(c.extra), func(t *testing.T) {
			r := reclaimPulse{maximum: 12 * testGiB}
			if use, floor := r.need(pulseGuest{12 * testGiB, 11 * testGiB, 8*testGiB + c.extra, 0}.sample()); use != 9*testGiB+c.extra || floor != c.floor {
				t.Fatalf("use %d floor %d", use, floor)
			}
			runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
				g.used = 8*testGiB + c.extra
				g.advance(t, resourceSampleInterval)
				id := g.request(t)
				got := g.advance(t, resourceSampleInterval).Reclaim
				if c.start {
					if !got.Active || got.Request != id || len(g.sets) != 1 || g.sets[0] != c.floor {
						t.Fatalf("pass with 512 MiB to return: %+v, targets %v", got, g.sets)
					}
				} else if got.Active || got.Result != reclaimNothing || len(g.sets) != 0 {
					t.Fatalf("pass below the minimum gain: %+v, targets %v", got, g.sets)
				}
			})
		})
	}
}

// Something other than a request file in place of the reservation is never
// read, followed or removed and starts nothing. Once it is gone, requests
// work again. A corrupt regular file expires without running.
func TestManualReleaseIgnoresInvalidReservation(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.advance(t, resourceSampleInterval)
		path := filepath.Join(g.dir, memoryReleaseRequestFile)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleaseInvalid) {
			t.Fatal("request over a directory:", err)
		}
		if got := g.advance(t, 3*resourceSampleInterval).Reclaim; got.Active || got.Result != "" || len(g.sets) != 0 {
			t.Fatalf("directory treated as a request: %+v, targets %v", got, g.sets)
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			t.Fatal("directory removed:", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"id":"0123456789abcdef","requested_at":`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.Active || got.Result != reclaimExpired || len(g.sets) != 0 {
			t.Fatalf("corrupt request: %+v, targets %v", got, g.sets)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("corrupt request left behind:", err)
		}
		id := g.request(t)
		if got := g.advance(t, resourceSampleInterval).Reclaim; !got.Active || got.Request != id {
			t.Fatalf("request after the anomaly: %+v", got)
		}
	})
}

// Combine faults instead of resetting the controller after each event.
// Each seed is replayable, including the final period of healthy samples.
func TestReclaimTransitionsConverge(t *testing.T) {
	modes := []MemoryReclaimMode{MemoryReclaimStandard, MemoryReclaimManual, MemoryReclaimSmart}
	for seed := 1; seed <= 18; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			runReclaimManager(t, modes[seed%len(modes)], func(t *testing.T, g *fakeVZ) {
				rng := rand.New(rand.NewSource(int64(seed)))
				prev := g.advance(t, resourceSampleInterval)
				for i := range 80 {
					if i%9 == 0 || rng.Intn(7) == 0 {
						g.mode = modes[rng.Intn(len(modes))]
					}
					if i%10 == 0 {
						g.warning = rng.Intn(4) != 0
						g.critical = g.warning && rng.Intn(2) == 1
					}
					if i%11 == 0 {
						g.lag = rng.Intn(3) == 1
					}
					g.stall = 0
					if rng.Intn(16) == 0 {
						g.stall = 2
					}
					if rng.Intn(22) == 0 {
						g.kills++
					}
					if rng.Intn(41) == 0 {
						g.boot++
					}
					g.probeFailure, g.reject = rng.Intn(11) == 0, rng.Intn(9) == 0
					if g.mode == MemoryReclaimManual && prev.Reclaim.Mode == g.mode &&
						!prev.Reclaim.RestorePending && !prev.Reclaim.Active && rng.Intn(2) == 0 {
						if _, err := RequestMemoryRelease(g.dir, time.Now()); err != nil && !errors.Is(err, ErrMemoryReleasePending) {
							t.Fatal(err)
						}
					}
					n := len(g.sets)
					s := g.advance(t, resourceSampleInterval)
					if s.Target > g.maximum || s.Target < 2*testGiB || (s.Reclaim.RestorePending && s.Target < prev.Target) {
						t.Fatalf("step %d: invalid target %d after %d: %+v", i, s.Target, prev.Target, s.Reclaim)
					}
					if prev.Reclaim.RestorePending {
						for _, v := range g.sets[n:] {
							if v != g.maximum {
								t.Fatalf("step %d: lowering during recovery: %+v", i, prev.Reclaim)
							}
						}
					}
					if s.Reclaim.Result == reclaimComplete && (s.Reclaim.Active || s.Reclaim.RestorePending) {
						t.Fatalf("step %d: premature completion: %+v", i, s.Reclaim)
					}
					prev = s
				}
				g.lag, g.warning, g.critical, g.reject, g.probeFailure = false, false, false, false, false
				g.mode, g.stall = MemoryReclaimManual, 0
				s := g.advance(t, time.Minute)
				busy, err := MemoryReleasePending(g.dir)
				if busy || err != nil || s.Error != "" || s.Target != g.maximum || s.Reclaim.RestorePending || s.Reclaim.Active {
					t.Fatalf("did not settle: pending=%t err=%v status=%+v reclaim=%+v", busy, err, s, s.Reclaim)
				}
			})
		})
	}
}

func TestManualReleaseRunsOncePerRequest(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.advance(t, resourceSampleInterval)
		id := g.request(t)
		var duringSet error
		g.onSet = func() {
			// Another window still sees an idle status at this point.
			_, duringSet = RequestMemoryRelease(g.dir, time.Now())
		}
		got := g.advance(t, resourceSampleInterval).Reclaim
		g.onSet = nil
		if !errors.Is(duringSet, ErrMemoryReleasePending) {
			t.Fatal("second request during set:", duringSet)
		}
		if !got.Active || got.Request != id || got.Trigger != "manual" || got.Steps != 1 {
			t.Fatalf("pass not started: %+v", got)
		}
		if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleasePending) {
			t.Fatal("second request with old status:", err)
		}
		got = g.advance(t, resourceSampleInterval).Reclaim
		if !got.Active || got.Request != id || got.Steps != 2 || got.AcknowledgedBytes != pulseStepMax {
			t.Fatalf("duplicate replaced active pass: %+v", got)
		}
		got = g.advance(t, pulseBaseTimeout).Reclaim
		if got.Active || got.RestorePending || got.Request != id || got.Result != reclaimComplete || got.RequestedBytes != got.AcknowledgedBytes || g.target != g.maximum || len(g.sets) != got.Steps+1 {
			t.Fatalf("pass not completed exactly once: %+v, %v", got, g.sets)
		}
		next := g.request(t)
		if got := g.advance(t, resourceSampleInterval).Reclaim; !got.Active || got.Request != next || next == id {
			t.Fatalf("a new request after completion was lost: %+v", got)
		}
	})
}

func TestManualReleaseWaitsForGuestRecovery(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.bootTotal, g.used = g.maximum, 3*testGiB
		g.advance(t, resourceSampleInterval)
		id := g.request(t)
		// Let the guest acknowledge each lower target but ignore the restore.
		g.onSet = func() { g.lag = g.target == g.maximum }
		status := g.advance(t, 9*resourceSampleInterval)
		got := status.Reclaim
		if status.Target != g.maximum || status.Guest.Total != 4352*testMiB || !got.Active || !got.RestorePending ||
			got.Request != id || got.Result != reclaimRestoring || !got.EndedAt.IsZero() {
			t.Fatalf("submitted target mistaken for guest recovery: %+v, %+v", status, got)
		}
		g.onSet = nil
		g.probeFailure = true
		if got := g.advance(t, resourceSampleInterval).Reclaim; got.Result != reclaimRestoring {
			t.Fatalf("stale probe confirmed recovery: %+v", got)
		}
		g.probeFailure = false
		status = g.advance(t, time.Minute)
		got = status.Reclaim
		if got.Active || !got.RestorePending || got.Result != reclaimRestoreTimeout || got.Request != id ||
			got.EndedAt.IsZero() || status.Guest.Total != 4352*testMiB || len(g.sets) <= got.Steps+1 {
			t.Fatalf("stuck recovery: %+v, targets %v", got, g.sets)
		}
		for _, target := range g.sets[got.Steps:] {
			if target != g.maximum {
				t.Fatalf("recovery lowered the target: %v", g.sets)
			}
		}
		if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleasePending) {
			t.Fatal("request while recovery is still pending:", err)
		}
		g.lag = false
		got = g.advance(t, resourceSampleInterval).Reclaim
		if got.RestorePending || got.Active || got.Result != reclaimRestoreTimeout {
			t.Fatalf("late recovery lost the timeout result: %+v", got)
		}
		g.request(t)
	})
}

// reclaimEvents records this test's diagnostics. Tests using it must not run
// in parallel: the default store is process-wide.
func reclaimEvents(t *testing.T) func(substring string) int {
	t.Helper()
	store := diagnostics.New(t.TempDir())
	previous := diagnostics.Default()
	diagnostics.SetDefault(store)
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	return func(substring string) int {
		events, err := store.EventsSince(time.Time{}, "resources")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, event := range events {
			if strings.Contains(event.Message, substring) {
				n++
			}
		}
		return n
	}
}

// A pass interrupted after lowering the target is no longer active, yet the
// guest must still confirm the full budget. If it does not, the timeout
// replaces the interruption once, the budget keeps being reasserted and a
// late recovery does not turn the pass into a success.
func TestInterruptedPassReportsRestoreTimeout(t *testing.T) {
	for reason, interrupt := range map[string]func(*fakeVZ){
		reclaimHostCalm:    func(g *fakeVZ) { g.warning = false },
		reclaimGuestGrew:   func(g *fakeVZ) { g.used += pulseGrowthLimit + testMiB },
		reclaimModeChanged: func(g *fakeVZ) { g.mode = MemoryReclaimManual },
	} {
		t.Run(reason, func(t *testing.T) {
			logged := reclaimEvents(t)
			runReclaimManager(t, MemoryReclaimSmart, func(t *testing.T, g *fakeVZ) {
				g.warning = true
				if got := g.advance(t, hostPressureReclaimDelay+2*resourceSampleInterval).Reclaim; !got.Active || got.Steps != 2 {
					t.Fatalf("pass did not continue: %+v", got)
				}
				g.lag = true // the guest ignores the restored budget
				interrupt(g)
				got := g.advance(t, resourceSampleInterval).Reclaim
				if got.Active || !got.RestorePending || got.Result != reason || got.Trigger != "host_warning" || g.target != g.maximum {
					t.Fatalf("interruption not recorded: %+v, targets %v", got, g.sets)
				}
				ended := got.EndedAt
				got = g.advance(t, pulseRestoreTimeout-resourceSampleInterval).Reclaim
				if got.Result != reason || !got.RestorePending {
					t.Fatalf("timed out early: %+v", got)
				}
				got = g.advance(t, resourceSampleInterval).Reclaim
				if got.Active || !got.RestorePending || got.Result != reclaimRestoreTimeout || got.Steps != 2 || !got.EndedAt.Equal(ended) {
					t.Fatalf("restore timeout not reported: %+v", got)
				}
				sets := len(g.sets)
				got = g.advance(t, 2*pulseRestoreTimeout).Reclaim
				if got.Result != reclaimRestoreTimeout || !got.RestorePending || len(g.sets) <= sets {
					t.Fatalf("budget not reasserted: %+v, targets %v", got, g.sets)
				}
				for _, target := range g.sets[got.Steps:] {
					if target != g.maximum {
						t.Fatalf("recovery lowered the target: %v", g.sets)
					}
				}
				g.lag = false
				got = g.advance(t, resourceSampleInterval).Reclaim
				if got.Active || got.RestorePending || got.Result != reclaimRestoreTimeout {
					t.Fatalf("late recovery hid the timeout: %+v", got)
				}
				if n := logged("result=" + reclaimRestoreTimeout); n != 1 {
					t.Fatalf("restore timeout logged %d times", n)
				}
				if g.mode == MemoryReclaimManual {
					if got := g.advance(t, resourceSampleInterval).Reclaim; got.RestorePending {
						t.Fatalf("recovery still pending: %+v", got)
					}
					id := g.request(t)
					if got := g.advance(t, resourceSampleInterval).Reclaim; !got.Active || got.Request != id {
						t.Fatalf("recovery kept blocking manual release: %+v", got)
					}
				}
			})
		})
	}
}

// A pass that reached its floor keeps restoring when the VM rejects the
// full budget once: the retry, not the rejection, decides the result.
func TestRejectedRestoreKeepsTheRestoringPass(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		t.Run(fmt.Sprintf("confirmed=%v", confirmed), func(t *testing.T) {
			logged := reclaimEvents(t)
			runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
				g.bootTotal = g.maximum
				g.advance(t, resourceSampleInterval)
				id := g.request(t)
				if !confirmed {
					g.onSet = func() { g.lag = g.target == g.maximum }
				}
				g.rejectRestore = 1
				var status ResourceStatus
				for i := 0; g.rejectRestore > 0; i++ {
					if i > 20 {
						t.Fatal("pass never restored the budget", g.sets)
					}
					status = g.advance(t, resourceSampleInterval)
				}
				got := status.Reclaim
				if status.Error == "" || !got.Active || !got.RestorePending || got.Result != reclaimRestoring || !got.EndedAt.IsZero() || got.Request != id {
					t.Fatalf("rejected restore ended the pass: %+v, %+v", status, got)
				}
				if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleasePending) {
					t.Fatal("request during the retried restore:", err)
				}
				status = g.advance(t, resourceSampleInterval)
				if status.Error != "" || g.target != g.maximum || status.Reclaim.Result != reclaimRestoring {
					t.Fatalf("restore not retried: %+v, %+v", status, status.Reclaim)
				}
				steps := status.Reclaim.Steps
				if confirmed {
					got = g.advance(t, resourceSampleInterval).Reclaim
					if got.Active || got.RestorePending || got.Result != reclaimComplete || got.RequestedBytes != got.AcknowledgedBytes || len(g.sets) != steps+2 {
						t.Fatalf("confirmed recovery not completed: %+v, targets %v", got, g.sets)
					}
					g.request(t)
				} else {
					got = g.advance(t, pulseRestoreTimeout).Reclaim
					if got.Active || !got.RestorePending || got.Result != reclaimRestoreTimeout || got.EndedAt.IsZero() {
						t.Fatalf("restore timeout not reported: %+v", got)
					}
				}
				if n := logged("result=" + reclaimSetFailed); n != 0 {
					t.Fatalf("rejected restore reported as a failed pass %d times", n)
				}
			})
		})
	}
}

func TestRejectedRestoreTimesOutAndKeepsRetrying(t *testing.T) {
	logged := reclaimEvents(t)
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.advance(t, resourceSampleInterval)
		id := g.request(t)
		g.rejectRestore = 100
		for i := 0; g.rejectRestore == 100; i++ {
			if i > 20 {
				t.Fatal("restore not attempted", g.sets)
			}
			g.advance(t, resourceSampleInterval)
		}
		if got := g.advance(t, pulseRestoreTimeout-resourceSampleInterval).Reclaim; got.Result != reclaimRestoring {
			t.Fatalf("timed out early: %+v", got)
		}
		s := g.advance(t, resourceSampleInterval)
		if got := s.Reclaim; s.Error == "" || got.Result != reclaimRestoreTimeout || got.Active || !got.RestorePending || got.Request != id {
			t.Fatalf("continuous rejection not reported: %+v", got)
		}
		n := len(g.sets)
		g.advance(t, time.Minute)
		if len(g.sets) <= n || logged("result="+reclaimRestoreTimeout) != 1 {
			t.Fatalf("incorrect retry or timeout count: %v", g.sets)
		}
		for _, target := range g.sets[s.Reclaim.Steps:] {
			if target != g.maximum {
				t.Fatalf("lowered during restoration: %v", g.sets)
			}
		}
		if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleasePending) {
			t.Fatal("second request during recovery:", err)
		}
		g.rejectRestore = 0
		if got := g.advance(t, 2*resourceSampleInterval).Reclaim; got.RestorePending || got.Result != reclaimRestoreTimeout || g.target != g.maximum {
			t.Fatalf("late recovery lost timeout: %+v", got)
		}
		g.request(t)
	})
}

// The VM accepted the first restore, the guest confirmed it after the
// timeout and every retry is rejected: the late confirmation still ends the
// wait and keeps the timeout. An incomplete sample cannot confirm it.
func TestAcceptedRestoreConfirmedLateDespiteRejectedRetries(t *testing.T) {
	logged := reclaimEvents(t)
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.bootTotal = g.maximum
		g.advance(t, resourceSampleInterval)
		id := g.request(t)
		g.onSet = func() { g.lag = g.target == g.maximum } // the guest ignores the restore at first
		for i := 0; g.target != g.maximum || len(g.sets) < 2; i++ {
			if i > 20 {
				t.Fatal("restore not accepted", g.sets)
			}
			g.advance(t, resourceSampleInterval)
		}
		g.onSet, g.rejectRestore = nil, 1000
		s := g.advance(t, pulseRestoreTimeout+resourceSampleInterval)
		if got := s.Reclaim; got.Active || !got.RestorePending || got.Result != reclaimRestoreTimeout || got.Request != id {
			t.Fatalf("restore timeout not reported: %+v", got)
		}
		sets := len(g.sets)
		if s = g.advance(t, 2*resourceSampleInterval); s.Error == "" || len(g.sets) <= sets {
			t.Fatalf("retries not rejected: %+v, targets %v", s, g.sets)
		}
		g.lag = false // the guest now reports the full budget and no balloon
		g.editProbe = func(data string) string { return strings.Replace(data, "SwapFree: 0", "", 1) }
		if got := g.advance(t, resourceSampleInterval).Reclaim; !got.RestorePending || got.Result != reclaimRestoreTimeout {
			t.Fatalf("incomplete sample confirmed recovery: %+v", got)
		}
		g.editProbe = nil
		got := g.advance(t, resourceSampleInterval).Reclaim
		if got.Active || got.RestorePending || got.Result != reclaimRestoreTimeout || got.Request != id || got.EndedAt.IsZero() {
			t.Fatalf("late confirmation ignored or timeout lost: %+v", got)
		}
		if n := logged("result=" + reclaimRestoreTimeout); n != 1 {
			t.Fatalf("restore timeout logged %d times", n)
		}
		sets = len(g.sets)
		g.advance(t, 2*resourceSampleInterval)
		if len(g.sets) != sets {
			t.Fatalf("confirmed recovery still retried: %v", g.sets)
		}
		next := g.request(t)
		if got := g.advance(t, resourceSampleInterval).Reclaim; !got.Active || got.Request != next {
			t.Fatalf("next request blocked: %+v", got)
		}
	})
}

// A full budget the VM never accepted cannot be confirmed, even by a sample
// that reports no balloon.
func TestNeverAcceptedRestoreIsNotConfirmed(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.advance(t, resourceSampleInterval)
		g.request(t)
		g.rejectRestore = 1000
		for i := 0; g.rejectRestore == 1000; i++ {
			if i > 20 {
				t.Fatal("restore not attempted", g.sets)
			}
			g.advance(t, resourceSampleInterval)
		}
		g.lag, g.balloon = true, 0
		got := g.advance(t, time.Minute).Reclaim
		if !got.RestorePending || got.Result != reclaimRestoreTimeout || g.target == g.maximum {
			t.Fatalf("unaccepted restore confirmed: %+v, targets %v", got, g.sets)
		}
		if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleasePending) {
			t.Fatal("request before the budget was accepted:", err)
		}
	})
}

func TestManualReleaseRetainedDuringStatusWriteFailure(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.advance(t, resourceSampleInterval)
		id := g.request(t)
		path := filepath.Join(g.dir, "cage-resources.json")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		g.tick(pulseBaseTimeout)
		if _, err := RequestMemoryRelease(g.dir, time.Now()); !errors.Is(err, ErrMemoryReleasePending) {
			t.Fatal("second request before result reached disk:", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		got := g.advance(t, resourceSampleInterval).Reclaim
		if got.Active || got.Request != id || got.Result != reclaimComplete || len(g.sets) != got.Steps+1 {
			t.Fatalf("unpublished request lost or replayed: %+v, targets %v", got, g.sets)
		}
		g.request(t)
	})
}

func TestManualReleaseNotReplayed(t *testing.T) {
	for reason, interrupt := range map[string]func(*fakeVZ){
		reclaimRestarted:     func(g *fakeVZ) { g.boot++ },
		reclaimProbeFailed:   func(g *fakeVZ) { g.probeFailure = true },
		reclaimGuestPressure: func(g *fakeVZ) { g.kills++ },
		reclaimModeChanged:   func(g *fakeVZ) { g.mode = MemoryReclaimSmart },
		reclaimSetFailed:     func(g *fakeVZ) { g.reject = true },
		"agent restart":      func(g *fakeVZ) {},
	} {
		t.Run(reason, func(t *testing.T) {
			runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
				if reason != "agent restart" {
					g.advance(t, resourceSampleInterval)
				}
				id := g.request(t)
				interrupt(g)
				g.advance(t, resourceSampleInterval)
				g.reject, g.probeFailure, g.mode = false, false, MemoryReclaimManual
				got := g.advance(t, 2*resourceSampleInterval).Reclaim
				if reason == "agent restart" {
					reason = reclaimRestarted
				}
				if got.Active || got.Request != id || got.Result != reason || got.Steps != 0 || g.target != g.maximum || len(g.sets) > 1 {
					t.Fatalf("request retried or lost: %+v targets %v", got, g.sets)
				}
			})
		})
	}
}

func TestManualReleaseDefersToTheStandardPolicy(t *testing.T) {
	runReclaimManager(t, MemoryReclaimManual, func(t *testing.T, g *fakeVZ) {
		g.warning, g.critical = true, true
		g.advance(t, hostPressureReclaimDelay+resourceSampleInterval)
		id := g.request(t)
		got := g.advance(t, resourceSampleInterval).Reclaim
		if got.Active || got.Request != id || got.Result != reclaimHeld || g.target >= g.maximum {
			t.Fatalf("manual pass displaced standard policy: %+v", got)
		}
	})
}
