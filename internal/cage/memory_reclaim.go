package cage

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// MemoryReclaimMode selects how a macOS VZ environment returns guest memory.
// Other drivers report free pages to the host themselves and always keep the
// standard policy. A missing, unreadable or unknown setting is standard.
type MemoryReclaimMode string

const (
	// MemoryReclaimStandard is the released policy, unchanged: the guest keeps
	// its budget and shrinks only under sustained critical host pressure.
	MemoryReclaimStandard MemoryReclaimMode = "standard"
	// MemoryReclaimSmart reclaims in acknowledged steps while the host reports
	// sustained memory pressure from the warning level, and gives the budget
	// back as soon as that pressure ends.
	MemoryReclaimSmart MemoryReclaimMode = "smart"
	// MemoryReclaimManual keeps the standard policy and runs one reclaim pass
	// for each release the user requests.
	MemoryReclaimManual MemoryReclaimMode = "manual"
)

// ParseMemoryReclaimMode accepts the three stored values only.
func ParseMemoryReclaimMode(value string) (MemoryReclaimMode, bool) {
	switch mode := MemoryReclaimMode(value); mode {
	case MemoryReclaimStandard, MemoryReclaimSmart, MemoryReclaimManual:
		return mode, true
	}
	return MemoryReclaimStandard, false
}

// MemoryReclaimPath stores the mode apart from resource-limits.json, so saving
// the memory, CPU or disk allocation never changes it.
func MemoryReclaimPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "memory-reclaim.json")
}

// LoadMemoryReclaimMode never fails: anything but a valid stored mode is the
// standard policy.
func LoadMemoryReclaimMode(configPath string) MemoryReclaimMode {
	if configPath == "" {
		return MemoryReclaimStandard
	}
	var stored struct {
		Mode string `json:"mode"`
	}
	if !readReclaimRecord(MemoryReclaimPath(configPath), &stored) {
		return MemoryReclaimStandard
	}
	mode, _ := ParseMemoryReclaimMode(stored.Mode)
	return mode
}

// Read one complete, bounded JSON record. An invalid suffix must not enable
// reclaim just because the first part of the file parses.
func readReclaimRecord(path string, record any) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	return err == nil && len(data) <= 4096 && json.Unmarshal(data, record) == nil
}

// VZMemoryControl reports whether an instance runs on Virtualization.framework,
// the only driver offering the reclaim modes. Lima itself resolves the driver
// of an existing instance from this file.
func VZMemoryControl(goos, instanceDir string) bool {
	if goos != "darwin" || instanceDir == "" {
		return false
	}
	info, err := os.Lstat(filepath.Join(instanceDir, "vz-identifier"))
	return err == nil && info.Mode().IsRegular()
}

const (
	memoryReleaseRequestFile = "memory-release-request.json"
	// A request the hostagent has not taken by then is dropped, so a click
	// never fires later, for example after a restart.
	memoryReleaseRequestTTL = 30 * time.Second
)

type memoryReleaseRequest struct {
	ID          string    `json:"id"`
	RequestedAt time.Time `json:"requested_at"`
}

// ErrMemoryReleasePending means the hostagent has not taken the last request.
var ErrMemoryReleasePending = errors.New("memory release already pending")

// RequestMemoryRelease asks the running hostagent for one manual reclaim pass.
func RequestMemoryRelease(instanceDir string, now time.Time) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	request := memoryReleaseRequest{ID: hex.EncodeToString(raw[:]), RequestedAt: now.UTC()}
	data, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	err = host.CreatePrivateFile(filepath.Join(instanceDir, memoryReleaseRequestFile), data)
	if errors.Is(err, os.ErrExist) {
		return "", ErrMemoryReleasePending
	}
	if err != nil {
		return "", err
	}
	return request.ID, nil
}

// Claim the request before reading it. A concurrent click cannot replace it
// or be removed along with it. A crash leaves a spent file, never replayed.
func takeMemoryReleaseRequest(instanceDir string, now time.Time) (request memoryReleaseRequest, ok, stale bool) {
	path := filepath.Join(instanceDir, memoryReleaseRequestFile)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return request, false, false
	}
	taken := path + ".taken"
	if err := os.Rename(path, taken); err != nil {
		return request, false, false
	}
	defer os.Remove(taken)
	if host.CheckPrivateFile(taken) != nil || !readReclaimRecord(taken, &request) || len(request.ID) != 16 {
		return memoryReleaseRequest{}, false, true
	}
	if _, err := hex.DecodeString(request.ID); err != nil {
		return memoryReleaseRequest{}, false, true
	}
	age := now.Sub(request.RequestedAt)
	if age > memoryReleaseRequestTTL || age < -5*time.Second {
		return request, false, true
	}
	return request, true, false
}

// MemoryReclaimStatus reports the reclaim mode in effect and the latest pass.
// RequestedBytes is how far below the budget the VM accepted a target and
// AcknowledgedBytes the largest balloon the guest reported. Neither measures
// what the host process returned to macOS.
type MemoryReclaimStatus struct {
	Mode              MemoryReclaimMode `json:"mode"`
	Active            bool              `json:"active"`
	Trigger           string            `json:"trigger,omitempty"`
	Request           string            `json:"request,omitempty"`
	StartedAt         time.Time         `json:"started_at,omitzero"`
	EndedAt           time.Time         `json:"ended_at,omitzero"`
	Result            string            `json:"result,omitempty"`
	Steps             int               `json:"steps,omitempty"`
	RequestedBytes    uint64            `json:"requested_bytes,omitempty"`
	AcknowledgedBytes uint64            `json:"acknowledged_bytes,omitempty"`
}

const (
	// One pulse step lowers the target by at most this much.
	pulseStepMax = 1 << 30
	// A step the guest has not reflected by then ends the pass.
	pulseStepTimeout = 20 * time.Second
	// Allow two samples per step plus a margin, bounded by the interval.
	pulseBaseTimeout = 30 * time.Second
	// Guest use growing by more than this since the pass began ends it.
	pulseGrowthLimit = 256 << 20
	// A pass starts only once a previous balloon is below this, so an old
	// balloon never counts as the acknowledgement of a new step.
	pulseDeflatedLimit = 256 << 20
	// Smart mode starts passes at least this far apart.
	pulseReclaimInterval = 2 * time.Minute
	// Something worth returning: the budget must exceed the guest's need by this.
	pulseMinimumGain = 512 << 20
)

// Results recorded for a pass or a release request.
const (
	reclaimComplete      = "complete"
	reclaimHostCalm      = "host_pressure_ended"
	reclaimGuestPressure = "guest_pressure"
	reclaimGuestGrew     = "guest_use_grew"
	reclaimBelowNeed     = "below_guest_need"
	reclaimStepTimeout   = "step_timeout"
	reclaimDeadline      = "deadline"
	reclaimSetFailed     = "set_failed"
	reclaimProbeFailed   = "probe_failed"
	reclaimRestarted     = "guest_restarted"
	reclaimModeChanged   = "mode_changed"
	reclaimHeld          = "standard_policy_active"
	reclaimNothing       = "nothing_to_release"
	reclaimOldBalloon    = "previous_balloon"
	reclaimExpired       = "expired"
)

// reclaimPulse lowers the target in acknowledged steps towards the guest's
// need plus a reserve, then gives the full budget back. It stops at once when
// the guest shows pressure, its use grows, the target falls below its need,
// a step goes unacknowledged or the VM rejects a target. It never holds a
// target: the pass ends within its deadline.
type reclaimPulse struct {
	maximum       uint64
	restore       bool // a pass ended; the budget has not been accepted back yet
	deadline      time.Time
	stepSince     time.Time // the current step was accepted then
	use           uint64    // guest use when the pass began
	pressureSince time.Time
	lastStart     time.Time
	last          MemoryReclaimStatus
}

// need is the guest's use and the smallest safe target, both in VM memory: a
// target counts memory the guest never sees in MemTotal (firmware and boot
// reservations), so that difference is part of its use.
func (r *reclaimPulse) need(s ResourceSample) (use, floor uint64) {
	hidden := r.maximum - min(r.maximum, s.Total+s.Balloon)
	use = s.Total - s.Available + s.SwapTotal - s.SwapFree + hidden
	return use, guestBudget(r.maximum, use)
}

// blocked names why a pass cannot start now, or returns "".
func (r *reclaimPulse) blocked(s ResourceSample, target uint64, pressure bool) string {
	_, floor := r.need(s)
	switch {
	case target < r.maximum:
		return reclaimHeld
	case pressure:
		return reclaimGuestPressure
	case s.Balloon >= pulseDeflatedLimit:
		return reclaimOldBalloon
	case floor+pulseMinimumGain > r.maximum:
		return reclaimNothing
	}
	return ""
}

// start begins a pass and returns its first target.
func (r *reclaimPulse) start(now time.Time, s ResourceSample, target uint64, trigger, request string) uint64 {
	use, floor := r.need(s)
	steps := (r.maximum - floor + pulseStepMax - 1) / pulseStepMax
	window := max(pulseBaseTimeout, time.Duration(2*steps+3)*resourceSampleInterval)
	window = min(window, pulseReclaimInterval-resourceSampleInterval)
	r.deadline, r.lastStart, r.use = now.Add(window), now, use
	r.last = MemoryReclaimStatus{Mode: r.last.Mode, Active: true, Trigger: trigger, Request: request, StartedAt: now}
	diagnostics.Log("info", "resources", fmt.Sprintf("memory reclaim start trigger=%s deadline_ms=%d", trigger, window.Milliseconds()))
	return r.step(target, floor)
}

// smart starts a pass once the host has reported pressure from the warning
// level for hostPressureReclaimDelay, passes at least pulseReclaimInterval
// apart. Otherwise the guest keeps its full budget.
func (r *reclaimPulse) smart(now time.Time, s ResourceSample, target uint64, warning, pressure bool) uint64 {
	if !warning || pressure {
		r.pressureSince = time.Time{}
		return r.maximum
	}
	if r.pressureSince.IsZero() {
		r.pressureSince = now
	}
	if now.Sub(r.pressureSince) < hostPressureReclaimDelay || now.Sub(r.lastStart) < pulseReclaimInterval ||
		r.blocked(s, target, pressure) != "" {
		return r.maximum
	}
	return r.start(now, s, target, "host_warning", "")
}

func (r *reclaimPulse) step(target, floor uint64) uint64 {
	return target - min(uint64(pulseStepMax), target-floor)
}

// next continues an active pass. hostPressure is false only when a smart pass
// should stop because the host no longer reports pressure.
func (r *reclaimPulse) next(now time.Time, s ResourceSample, target uint64, pressure, hostPressure bool) (uint64, string) {
	use, floor := r.need(s)
	if target < r.maximum {
		r.last.AcknowledgedBytes = max(r.last.AcknowledgedBytes, min(s.Balloon, r.maximum-target))
	}
	reflected := s.Balloon >= r.maximum-target
	switch {
	case !hostPressure:
		return r.maximum, reclaimHostCalm
	case pressure:
		return r.maximum, reclaimGuestPressure
	case use > r.use+pulseGrowthLimit:
		return r.maximum, reclaimGuestGrew
	case floor > target:
		return r.maximum, reclaimBelowNeed
	case !reflected && now.Sub(r.stepSince) >= pulseStepTimeout:
		return r.maximum, reclaimStepTimeout
	case !now.Before(r.deadline):
		return r.maximum, reclaimDeadline
	case !reflected:
		return target, ""
	case target <= floor:
		return r.maximum, reclaimComplete
	}
	return r.step(target, floor), ""
}

// accepted records a target the VM took. Only an accepted lower target starts
// the timeout for its acknowledgement.
func (r *reclaimPulse) accepted(now time.Time, previous, target uint64) {
	if r.last.Active && target < previous {
		r.stepSince = now
		r.last.Steps++
		r.last.RequestedBytes = max(r.last.RequestedBytes, r.maximum-target)
	}
	if target >= r.maximum {
		r.restore = false
	}
}

// finish ends the active pass; the caller then asks for the full budget.
func (r *reclaimPulse) finish(now time.Time, result string) {
	if !r.last.Active || result == "" {
		return
	}
	r.restore = r.last.Steps > 0
	r.last.Active, r.last.EndedAt, r.last.Result = false, now, result
	diagnostics.Log("info", "resources", fmt.Sprintf("memory reclaim end trigger=%s result=%s steps=%d requested=%d acknowledged=%d duration_ms=%d",
		r.last.Trigger, result, r.last.Steps, r.last.RequestedBytes, r.last.AcknowledgedBytes, now.Sub(r.last.StartedAt).Milliseconds()))
}

// target consumes requests even on a failed probe or a guest restart. A
// second click during a pass must neither queue a new pass nor replace the
// active pass's acknowledgement and result.
func (r *reclaimPulse) target(dir string, p *memoryPolicy, status ResourceStatus, mode MemoryReclaimMode, interrupted string) uint64 {
	now := status.UpdatedAt
	request, ok, stale := takeMemoryReleaseRequest(dir, now)
	if r.last.Mode != mode {
		r.finish(now, reclaimModeChanged)
		if mode == MemoryReclaimSmart && p.target < r.maximum {
			// A lower standard target must also be released on entry.
			r.restore = true
		}
		r.last.Mode = mode
		r.pressureSince = time.Time{}
		p.resetTimers()
		diagnostics.Log("info", "resources", "memory reclaim mode="+string(mode))
	}
	if interrupted != "" || !status.HostWarning {
		r.pressureSince = time.Time{}
	}
	if interrupted == reclaimProbeFailed || interrupted == reclaimRestarted {
		r.finish(now, interrupted)
	}
	if r.restore {
		return r.maximum
	}
	pressure := status.Pressure || interrupted == reclaimGuestPressure
	if r.last.Active {
		target, result := r.next(now, *status.Guest, p.target, pressure, mode != MemoryReclaimSmart || status.HostWarning)
		r.finish(now, result)
		return target
	}

	target := p.target
	switch {
	case interrupted == reclaimProbeFailed:
		if !status.HostPressure || mode == MemoryReclaimSmart {
			target = r.maximum
		}
	case mode == MemoryReclaimSmart:
		target = r.smart(now, *status.Guest, p.target, status.HostWarning, pressure)
	default:
		target = p.next(now, *status.Guest, status.HostPressure)
	}
	if (!ok && !stale) || r.last.Active {
		return target
	}
	var reason string
	switch {
	case stale:
		reason = reclaimExpired
	case mode != MemoryReclaimManual:
		reason = reclaimModeChanged
	case interrupted != "":
		reason = interrupted
	default:
		reason = r.blocked(*status.Guest, min(target, p.target), pressure)
	}
	if reason != "" {
		r.last = MemoryReclaimStatus{Mode: mode, Trigger: "manual", Request: request.ID, EndedAt: now, Result: reason}
		diagnostics.Log("info", "resources", "memory reclaim skipped trigger=manual result="+reason)
		return target
	}
	p.resetTimers()
	return r.start(now, *status.Guest, p.target, "manual", request.ID)
}
