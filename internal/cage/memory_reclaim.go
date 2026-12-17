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
	// Never follow a link swapped in after the check above.
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return false
	}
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

// ErrMemoryReleasePending means the last request has not finished publishing.
var ErrMemoryReleasePending = errors.New("memory release already pending")

// ErrMemoryReleaseInvalid means the reservation's name is taken by something
// that cannot be a request, such as a directory or a link, or cannot be
// inspected. Neither side reads, follows or removes it: no release can be
// reserved until it is gone, and then everything works again unchanged.
var ErrMemoryReleaseInvalid = errors.New("memory release reservation is not a regular file")

// MemoryReleasePending reports whether a release still holds its reservation.
// Only the hostagent removes the file, including after publishing a result.
// A regular file the hostagent cannot read expires like an old request.
func MemoryReleasePending(instanceDir string) (bool, error) {
	info, err := os.Lstat(filepath.Join(instanceDir, memoryReleaseRequestFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil || !info.Mode().IsRegular():
		return true, ErrMemoryReleaseInvalid
	}
	return true, nil
}

// RequestMemoryRelease asks the running hostagent for one manual reclaim pass.
func RequestMemoryRelease(instanceDir string, now time.Time) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return RequestMemoryReleaseWithID(instanceDir, now, raw)
}

// RequestMemoryReleaseWithID reserves the same one-shot request using an ID
// known to the caller before submission, even if the response is lost.
func RequestMemoryReleaseWithID(instanceDir string, now time.Time, raw [8]byte) (string, error) {
	request := memoryReleaseRequest{ID: hex.EncodeToString(raw[:]), RequestedAt: now.UTC()}
	data, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	err = host.CreatePrivateFile(filepath.Join(instanceDir, memoryReleaseRequestFile), data)
	if errors.Is(err, os.ErrExist) {
		if _, invalid := MemoryReleasePending(instanceDir); invalid != nil {
			return "", invalid
		}
		return "", ErrMemoryReleasePending
	}
	if err != nil {
		return "", err
	}
	return request.ID, nil
}

// The request name remains reserved across processes until the hostagent
// publishes the result. A window can still be looking at the previous status
// while the driver accepts a target or the resource status write is retried.
func readMemoryReleaseRequest(instanceDir string, now time.Time) (request memoryReleaseRequest, ok, stale bool) {
	path := filepath.Join(instanceDir, memoryReleaseRequestFile)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return request, false, false
	}
	if host.CheckPrivateFile(path) != nil || !readReclaimRecord(path, &request) || len(request.ID) != 16 {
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

// Only the instance's hostagent removes the reservation. Until then, remember
// the claim even if writing status or removing the file fails. A new manager
// discards requests predating its first sample, including abandoned claims.
func (r *reclaimPulse) published(dir string) {
	if !r.claimed || r.last.Active || r.last.RestorePending || r.restore {
		return
	}
	path := filepath.Join(dir, memoryReleaseRequestFile)
	request, ok, stale := readMemoryReleaseRequest(dir, r.last.EndedAt)
	if (!ok && !stale) || (request.ID == "" && r.last.Request != "") {
		// A temporary read failure must not make the same ID eligible again.
		_, err := os.Lstat(path)
		r.claimed = !errors.Is(err, os.ErrNotExist)
		return
	}
	if request.ID == r.last.Request {
		// Remove only the request file: never a directory or link that
		// replaced it meanwhile.
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			r.claimed = true
			return
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return
		}
	}
	r.claimed = false
}

// MemoryReclaimStatus reports the reclaim mode in effect and the latest pass.
// RequestedBytes is how far below the budget the VM accepted a target and
// AcknowledgedBytes the largest balloon the guest reported. Neither measures
// what the host process returned to macOS.
type MemoryReclaimStatus struct {
	Mode              MemoryReclaimMode `json:"mode"`
	Active            bool              `json:"active"`
	RestorePending    bool              `json:"restore_pending,omitempty"`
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
	// Reassert the full budget at this interval until the guest confirms it.
	pulseRestoreTimeout = 20 * time.Second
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
	reclaimComplete       = "complete"
	reclaimRestoring      = "restoring"
	reclaimRestoreTimeout = "restore_timeout"
	reclaimHostCalm       = "host_pressure_ended"
	reclaimGuestPressure  = "guest_pressure"
	reclaimGuestGrew      = "guest_use_grew"
	reclaimBelowNeed      = "below_guest_need"
	reclaimStepTimeout    = "step_timeout"
	reclaimDeadline       = "deadline"
	reclaimSetFailed      = "set_failed"
	reclaimProbeFailed    = "probe_failed"
	reclaimRestarted      = "guest_restarted"
	reclaimModeChanged    = "mode_changed"
	reclaimHeld           = "standard_policy_active"
	reclaimNothing        = "nothing_to_release"
	reclaimOldBalloon     = "previous_balloon"
	reclaimExpired        = "expired"
)

// reclaimPulse lowers the target in acknowledged steps towards the guest's
// need plus a reserve, then gives the full budget back. It stops at once when
// the guest shows pressure, its use grows, the target falls below its need,
// a step goes unacknowledged or the VM rejects a target. It never holds a
// lower target beyond the deadline. Only a later sample can confirm recovery.
type reclaimPulse struct {
	maximum                      uint64
	claimed                      bool // the manual request still owns the exclusive file
	modeSince                    time.Time
	standardHeld                 bool // standard reduction not yet confirmed deflated by the guest
	restore                      bool // the driver still needs a full-budget target
	restoreBy                    time.Time
	initialTotal, initialBalloon uint64
	deadline                     time.Time
	stepSince                    time.Time // the current step was accepted then
	use                          uint64    // guest use when the pass began
	pressureSince                time.Time
	lastStart                    time.Time
	last                         MemoryReclaimStatus
}

// need is the guest's use and the smallest safe target, both in VM memory: a
// target counts memory the guest never sees in MemTotal (firmware and boot
// reservations), so that difference is part of its use.
func (r *reclaimPulse) need(s ResourceSample) (use, floor uint64) {
	hidden := r.maximum - min(r.maximum, s.Total+s.Balloon)
	use = s.Total - s.Available + s.SwapTotal - s.SwapFree + hidden
	return use, pulseFloor(r.maximum, use)
}

// pulseFloor is the standard policy's budget for this use, rounded up to
// 256 MiB from the exact byte count: guestBudget, which the released policy
// keeps unchanged, drops the bytes below a whole MiB before rounding.
func pulseFloor(maximum, used uint64) uint64 {
	const unit = uint64(256 << 20)
	reserve := max(uint64(1<<30), used/4)
	return min(maximum, max(uint64(2<<30), (used+reserve+unit+unit-1)/unit*unit))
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
	r.initialTotal, r.initialBalloon = s.Total, s.Balloon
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
		return r.maximum, reclaimRestoring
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
	} else if target < previous {
		// Remember the reduction across the driver's later acceptance of
		// the full target. This bookkeeping never changes standard policy.
		r.standardHeld = true
	}
	if target >= r.maximum {
		r.restore = false
		r.restoreBy = now.Add(pulseRestoreTimeout)
	}
}

// Reaching the floor starts recovery. On an interruption preserve the
// reason while still asking for the budget back.
func (r *reclaimPulse) finish(now time.Time, result string) {
	if !r.last.Active || result == "" {
		return
	}
	if r.last.Steps > 0 && !r.last.RestorePending {
		r.restore, r.last.RestorePending = true, true
		// A driver may reject every restore. Bound that wait separately
		// from the guest's acknowledgement after a successful submission.
		r.restoreBy = now.Add(pulseRestoreTimeout)
	}
	if result == reclaimRestoring {
		r.last.Result = result
		return
	}
	r.last.Active, r.last.EndedAt, r.last.Result = false, now, result
	diagnostics.Log("info", "resources", fmt.Sprintf("memory reclaim end trigger=%s result=%s steps=%d requested=%d acknowledged=%d duration_ms=%d",
		r.last.Trigger, result, r.last.Steps, r.last.RequestedBytes, r.last.AcknowledgedBytes, now.Sub(r.last.StartedAt).Milliseconds()))
}

// releaseHeld tracks giving back a target the standard policy lowered like
// an interrupted pass: until the guest confirms the full budget no pass can
// start, a missing confirmation reports restore_timeout once and the budget
// keeps being reasserted. The standard policy's balloon is no baseline. Only
// a balloon deflated below the level a new pass requires confirms recovery;
// MemTotal need not return to its boot value, as the kernel may keep pages.
func (r *reclaimPulse) releaseHeld(now time.Time, guest *ResourceSample, fullTarget bool) {
	r.standardHeld = false
	r.initialTotal, r.initialBalloon = 0, pulseDeflatedLimit-1
	if guest != nil {
		r.initialTotal = guest.Total
	}
	// If already submitted, keep the original confirmation deadline.
	r.restore = !fullTarget
	if r.restore {
		r.restoreBy = now.Add(pulseRestoreTimeout)
	}
	var request string
	if r.claimed {
		// published() still has to match the reservation it removes.
		request = r.last.Request
	}
	r.last = MemoryReclaimStatus{Mode: r.last.Mode, RestorePending: true, Request: request, EndedAt: now, Result: reclaimModeChanged}
	diagnostics.Log("info", "resources", "memory reclaim restore of the standard target result="+reclaimModeChanged)
}

// rejected handles a target the VM did not accept. A rejected step ends the
// pass. A pass that reached its floor keeps restoring: the full budget is
// retried and only the guest's confirmation or the timeout decides its result.
func (r *reclaimPulse) rejected(now time.Time) {
	if r.last.Result != reclaimRestoring {
		r.finish(now, reclaimSetFailed)
	}
}

// restoreTimedOut reports, once, that the guest has not confirmed the full
// budget, and asks for it again. A pass an interruption already ended keeps
// its end time; the timeout replaces its result because it is still pending.
func (r *reclaimPulse) restoreTimedOut(now time.Time) {
	r.restore = true
	switch {
	case r.last.Result == reclaimRestoreTimeout:
	case r.last.Active:
		r.finish(now, reclaimRestoreTimeout)
	default:
		interrupted := r.last.Result
		r.last.Result = reclaimRestoreTimeout
		diagnostics.Log("info", "resources", fmt.Sprintf("memory reclaim restore trigger=%s interrupted=%s result=%s steps=%d",
			r.last.Trigger, interrupted, reclaimRestoreTimeout, r.last.Steps))
	}
}

// target consumes requests even on a failed probe or a guest restart. A
// second click during a pass must neither queue a new pass nor replace the
// active pass's acknowledgement and result.
func (r *reclaimPulse) target(dir string, p *memoryPolicy, status ResourceStatus, mode MemoryReclaimMode, interrupted string) uint64 {
	now := status.UpdatedAt
	fullTarget := p.target == r.maximum
	guest := status.Guest
	observed := interrupted != reclaimProbeFailed && guest != nil && !guest.reclaimIncomplete
	if interrupted == reclaimRestarted || (fullTarget && observed && guest.Balloon < pulseDeflatedLimit) {
		r.standardHeld = false
	}
	if r.last.Mode != mode {
		r.finish(now, reclaimModeChanged)
		if mode == MemoryReclaimSmart && !r.last.RestorePending && (!fullTarget || r.standardHeld) {
			r.releaseHeld(now, guest, fullTarget)
		}
		r.last.Mode = mode
		r.modeSince = now
		r.pressureSince = time.Time{}
		p.resetTimers()
		diagnostics.Log("info", "resources", "memory reclaim mode="+string(mode))
	}
	if interrupted != "" || !status.HostWarning {
		r.pressureSince = time.Time{}
	}
	if interrupted == reclaimRestarted {
		r.finish(now, interrupted)
		r.last.RestorePending = false // the baseline belonged to the old boot
	} else if interrupted == reclaimProbeFailed && !r.last.RestorePending {
		r.finish(now, interrupted)
	}
	// Switching modes, stopping a pulse and retrying a rejected write all
	// use the same completion rule. A late guest confirmation wins even
	// during retries, but only after the driver accepted the full budget.
	if r.last.RestorePending {
		if fullTarget && observed && guest.Total >= r.initialTotal && guest.Balloon <= r.initialBalloon {
			r.restore = false
			r.finish(now, reclaimComplete)
			r.last.RestorePending = false
		} else if !now.Before(r.restoreBy) {
			r.restoreTimedOut(now)
		}
		return r.maximum
	}
	if r.restore {
		// A guest restart invalidated the old baseline, but the driver
		// can still need the command that restores its full target.
		return r.maximum
	}
	pressure := status.Pressure || interrupted == reclaimGuestPressure
	if r.last.Active {
		target, result := r.next(now, *status.Guest, p.target, pressure, mode != MemoryReclaimSmart || status.HostWarning)
		r.finish(now, result)
		return target
	}

	var request memoryReleaseRequest
	var ok, stale bool
	if !r.claimed {
		request, ok, stale = readMemoryReleaseRequest(dir, now)
		r.claimed = ok || stale
	}
	target := p.target
	switch {
	case interrupted == reclaimProbeFailed:
		if !status.HostPressure || mode == MemoryReclaimSmart {
			target = r.maximum
		}
	case mode == MemoryReclaimSmart:
		target = r.maximum
		if !r.claimed {
			target = r.smart(now, *status.Guest, p.target, status.HostWarning, pressure)
		}
	default:
		target = p.next(now, *status.Guest, status.HostPressure)
	}
	if !ok && !stale {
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
	case request.RequestedAt.Before(r.modeSince):
		reason = reclaimModeChanged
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
