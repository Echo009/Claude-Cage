package workbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

const releaseEndpoint = "/api/environment/resources/reclaim"

func TestReclaimRouteRequiresSessionAndVZ(t *testing.T) {
	s := testServer(t)
	for _, tc := range []struct {
		auth   bool
		origin string
		code   int
	}{{false, s.origin, 401}, {true, "http://other.invalid", 403}, {true, s.origin, 400}} {
		w := request(s, "POST", releaseEndpoint, tc.origin, `{"mode":"smart"}`, tc.auth)
		if w.Code != tc.code {
			t.Fatalf("got %d, want %d: %s", w.Code, tc.code, w.Body.String())
		}
	}
	w := request(s, "GET", "/api/environment/resources", "", "", true)
	if w.Code != 200 || strings.Contains(w.Body.String(), "memory_reclaim_mode") {
		t.Fatalf("unexpected control on non-VZ instance: %s", w.Body.String())
	}
}

// reclaimInstance prepares a VZ instance directory with no running agent.
func reclaimInstance(t *testing.T) (s *Server, dir string, write func(name string, value any)) {
	t.Helper()
	s = testServer(t)
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	dir = s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write = func(name string, value any) {
		t.Helper()
		if err := writePrivate(filepath.Join(dir, name), value); err != nil {
			t.Fatal(err)
		}
	}
	write("vz-identifier", struct{}{})
	return s, dir, write
}

func postReclaim(s *Server, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, releaseEndpoint, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	s.handleMemoryReclaim(w, r, "darwin")
	return w
}

func TestReclaimSettingsAndManualRequest(t *testing.T) {
	s, _, write := reclaimInstance(t)
	post := func(body string, want int) string {
		t.Helper()
		w := postReclaim(s, body)
		if w.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", body, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	for _, bad := range []string{`{}`, `{"mode":"bad"}`, `{"mode":"manual","release":true}`, `{"release":false}`, `{"allocation":{}}`} {
		post(bad, 400)
	}
	if cage.LoadMemoryReclaimMode(s.configPath) != cage.MemoryReclaimStandard {
		t.Fatal("invalid input changed the default")
	}
	s.op.Lock()
	post(`{"mode":"smart"}`, 409)
	s.op.Unlock()
	post(`{"mode":"smart"}`, 200)
	if _, err := os.Stat(cage.ResourceAllocationPath(s.configPath)); !os.IsNotExist(err) {
		t.Fatal("mode change touched allocation")
	}
	w := request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":true}}`, true)
	if w.Code != 200 || cage.LoadMemoryReclaimMode(s.configPath) != cage.MemoryReclaimSmart {
		t.Fatalf("old allocation save changed the mode: %s", w.Body.String())
	}
	const release = `{"release":true}`
	post(`{"mode":"manual"}`, 200)
	post(release, 409) // stopped
	write("cage-running.json", map[string]int{"pid": os.Getpid()})
	post(release, 409) // no sample
	now := time.Now()
	status := cage.ResourceStatus{Version: 1, PID: os.Getpid(), UpdatedAt: now, ObservedAt: now, Guest: &cage.ResourceSample{}}
	write("cage-resources.json", status)
	post(release, 409) // old hostagent
	checkAgent := func(legacy, current bool) {
		t.Helper()
		w := httptest.NewRecorder()
		s.resourceStatusForHost(w, httptest.NewRequest(http.MethodGet, "/api/environment/resources", nil), "darwin")
		var view struct {
			Mode       string `json:"memory_reclaim_mode"`
			NeedsAgent bool   `json:"memory_reclaim_restart_required"`
			Current    *bool  `json:"memory_reclaim_sample_current"`
			Restart    bool   `json:"restart_required"`
			Age        *int64 `json:"observation_age_ms"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Mode != "manual" || view.Current == nil || *view.Current != current ||
			view.NeedsAgent != legacy || legacy && !view.Restart || view.Age == nil || *view.Age < 0 || *view.Age > 10000 {
			t.Fatalf("wrong restart or sample information for legacy=%v current=%v: %s", legacy, current, w.Body.String())
		}
	}
	checkAgent(true, true)
	// A legacy sample left by the previous agent says nothing about the new one.
	status.PID = os.Getpid() + 1
	write("cage-resources.json", status)
	checkAgent(false, false)
	status.PID = os.Getpid()
	status.Reclaim = &cage.MemoryReclaimStatus{Mode: cage.MemoryReclaimSmart}
	write("cage-resources.json", status)
	checkAgent(false, true)
	post(release, 409) // mode not applied yet
	status.Reclaim.Mode = cage.MemoryReclaimManual
	status.Reclaim.Active = true
	write("cage-resources.json", status)
	post(release, 409)
	status.Reclaim.Active = false
	status.Reclaim.RestorePending = true
	write("cage-resources.json", status)
	post(release, 409) // recovery still not confirmed after timeout
	status.Reclaim.RestorePending = false
	status.ObservedAt = now.Add(-time.Minute)
	write("cage-resources.json", status)
	post(release, 409)
	status.ObservedAt = now
	// After a quick restart the previous agent's last sample is still fresh.
	status.PID = os.Getpid() + 1
	write("cage-resources.json", status)
	post(release, 409)
	checkAgent(false, false)
	status.PID = os.Getpid()
	write("cage-resources.json", status)
	var result struct {
		Request  string  `json:"request"`
		Previous *string `json:"previous"`
	}
	if err := json.Unmarshal([]byte(post(release, 200)), &result); err != nil || result.Request == "" {
		t.Fatalf("missing request ID: %v", err)
	}
	if result.Previous == nil || *result.Previous != "" {
		t.Fatalf("no request was published before this one, got previous %v", result.Previous)
	}
	post(release, 409) // still pending
	post(`{"mode":"standard"}`, 200)
	post(release, 409)
	if s.jobs.snapshot().Running {
		t.Fatal("reclaim must not restart the environment")
	}
}

// Request IDs carry no order, and a refusal's text is translated. The reply
// names the request published before the new one, and a refusal its reason.
func TestReclaimReleaseNamesPreviousRequestAndRefusalReason(t *testing.T) {
	s, dir, write := reclaimInstance(t)
	if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": cage.MemoryReclaimManual}); err != nil {
		t.Fatal(err)
	}
	write("cage-running.json", map[string]int{"pid": os.Getpid()})
	publish := func(observed time.Time, reclaim cage.MemoryReclaimStatus) {
		t.Helper()
		reclaim.Mode = cage.MemoryReclaimManual
		write("cage-resources.json", cage.ResourceStatus{Version: 1, PID: os.Getpid(), UpdatedAt: observed, ObservedAt: observed,
			Guest: &cage.ResourceSample{}, Reclaim: &reclaim})
	}
	release := func(want int, recovery string) map[string]any {
		t.Helper()
		w := postReclaim(s, `{"release":true}`)
		if w.Code != want {
			t.Fatalf("release returned %d, want %d: %s", w.Code, want, w.Body.String())
		}
		if got := w.Header().Get("X-Cage-Recovery"); got != recovery {
			t.Errorf("release returned %d with recovery %q, want %q", w.Code, got, recovery)
		}
		var reply map[string]any
		if want == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
		}
		return reply
	}
	// Another window's request was published after this window's last read.
	const other = "00000000000000b2"
	publish(time.Now(), cage.MemoryReclaimStatus{Trigger: "manual", Request: other, Result: "complete", Steps: 1})
	if reply := release(http.StatusOK, ""); reply["previous"] != other || reply["request"] == other {
		t.Errorf("reply must name the request published before it: %v", reply)
	}
	release(http.StatusConflict, reclaimRequestPending)
	if err := os.Remove(filepath.Join(dir, "memory-release-request.json")); err != nil {
		t.Fatal(err)
	}
	// The sample expired as the request arrived: the same state in a new
	// sample is enough.
	publish(time.Now().Add(-11*time.Second), cage.MemoryReclaimStatus{Trigger: "manual", Request: other, Result: "complete", Steps: 1})
	release(http.StatusConflict, reclaimWaitSample)
	publish(time.Now(), cage.MemoryReclaimStatus{Active: true, Trigger: "manual", Request: other})
	release(http.StatusConflict, reclaimWaitSample)
	publish(time.Now(), cage.MemoryReclaimStatus{Trigger: "manual", Request: other, Result: "complete", Steps: 1})
	release(http.StatusOK, "")
	if err := os.Remove(filepath.Join(dir, "memory-release-request.json")); err != nil {
		t.Fatal(err)
	}
	// Another window switches to standard and back between two samples. The
	// refusal names its reason, so the same state in a later read clears it.
	setMode := func(mode cage.MemoryReclaimMode) {
		t.Helper()
		if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": mode}); err != nil {
			t.Fatal(err)
		}
	}
	setMode(cage.MemoryReclaimStandard)
	release(http.StatusConflict, reclaimModeRequired)
	setMode(cage.MemoryReclaimManual)
	release(http.StatusOK, "")
}

// A directory in place of the reservation is neither a queued request nor
// removed: reads and clicks report it by its own reason until it is gone.
func TestReclaimReservationThatIsNotAFile(t *testing.T) {
	s, dir, write := reclaimInstance(t)
	if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": cage.MemoryReclaimManual}); err != nil {
		t.Fatal(err)
	}
	write("cage-running.json", map[string]int{"pid": os.Getpid()})
	now := time.Now()
	write("cage-resources.json", cage.ResourceStatus{Version: 1, PID: os.Getpid(), UpdatedAt: now, ObservedAt: now,
		Guest: &cage.ResourceSample{}, Reclaim: &cage.MemoryReclaimStatus{Mode: cage.MemoryReclaimManual}})
	blocker := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		s.resourceStatusForHost(w, httptest.NewRequest(http.MethodGet, "/api/environment/resources", nil), "darwin")
		var view struct {
			Blocker *string `json:"memory_reclaim_blocker"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Blocker == nil {
			t.Fatalf("no blocker reported: %s", w.Body.String())
		}
		return *view.Blocker
	}
	path := filepath.Join(dir, "memory-release-request.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := blocker(); got != reclaimRequestInvalid {
		t.Fatalf("directory reported as %q", got)
	}
	w := postReclaim(s, `{"release":true}`)
	if w.Code != http.StatusConflict || w.Header().Get("X-Cage-Recovery") != reclaimRequestInvalid || strings.TrimSpace(w.Body.String()) != reclaimRequestInvalidMessage {
		t.Fatalf("directory reservation: %d %q %s", w.Code, w.Header().Get("X-Cage-Recovery"), w.Body.String())
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		t.Fatal("the directory was removed or replaced", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := blocker(); got != "" {
		t.Fatalf("blocker after the directory is gone: %q", got)
	}
	if w := postReclaim(s, `{"release":true}`); w.Code != http.StatusOK {
		t.Fatalf("release after recovery: %d %s", w.Code, w.Body.String())
	}
	if got := blocker(); got != reclaimRequestPending {
		t.Fatalf("a normal request reported as %q", got)
	}
}

func TestReclaimCorrelatesLostResponseAndDistinguishesBusy(t *testing.T) {
	s, dir, write := reclaimInstance(t)
	if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": cage.MemoryReclaimManual}); err != nil {
		t.Fatal(err)
	}
	write("cage-running.json", map[string]int{"pid": os.Getpid()})
	now := time.Now()
	write("cage-resources.json", cage.ResourceStatus{Version: 1, PID: os.Getpid(), UpdatedAt: now, ObservedAt: now,
		Guest: &cage.ResourceSample{}, Reclaim: &cage.MemoryReclaimStatus{Mode: cage.MemoryReclaimManual, Request: "0000000000000002"}})
	const click = `{"release":true,"request_id":"0123456789abcdef"}`
	s.op.Lock()
	busy := postReclaim(s, click)
	s.op.Unlock()
	if busy.Code != 409 || busy.Header().Get("X-Cage-Recovery") != "memory-reclaim-busy" {
		t.Errorf("busy operation: %d %v", busy.Code, busy.Header())
	}
	for _, body := range []string{
		`{"release":true,"request_id":""}`, `{"release":true,"request_id":"abcd"}`,
		`{"release":true,"request_id":"not-a-request-id"}`, `{"release":true,"request_id":"0000000000000002"}`,
		`{"mode":"smart","request_id":"0123456789abcdef"}`,
	} {
		if w := postReclaim(s, body); w.Code != 400 {
			t.Errorf("accepted invalid input %s: %d", body, w.Code)
		}
	}
	w := postReclaim(s, click)
	var reply struct{ Request, Previous string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Request != "0123456789abcdef" || reply.Previous != "0000000000000002" {
		t.Fatalf("wrong receipt: %d %s", w.Code, w.Body.String())
	}
	// The hostagent must see the very same ID even if the response never arrives.
	data, err := os.ReadFile(filepath.Join(dir, "memory-release-request.json"))
	var reserved struct{ ID string }
	if err != nil || json.Unmarshal(data, &reserved) != nil || reserved.ID != reply.Request {
		t.Fatalf("reservation: %s (%v)", data, err)
	}
	if again := postReclaim(s, click); again.Code != 409 || again.Header().Get("X-Cage-Recovery") != "memory-reclaim-pending" {
		t.Fatalf("pending release: %d %v", again.Code, again.Header())
	}
}

func TestVZWarningDiagnosticPreservesHostPressure(t *testing.T) {
	status := cage.ResourceStatus{Guest: &cage.ResourceSample{}, ObservedAt: time.Now(), HostWarning: true, Reclaim: &cage.MemoryReclaimStatus{Mode: cage.MemoryReclaimSmart}}
	if line := formatResourcePressure(status, nil); !strings.Contains(line, "host_pressure=false host_memory_warning=true") {
		t.Fatal(line)
	}
	status.Reclaim = nil
	if line := formatResourcePressure(status, nil); strings.Contains(line, "host_memory_warning") {
		t.Fatal(line)
	}
}
