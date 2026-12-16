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
		Request string `json:"request"`
	}
	if err := json.Unmarshal([]byte(post(release, 200)), &result); err != nil || result.Request == "" {
		t.Fatalf("missing request ID: %v", err)
	}
	post(release, 409) // still pending
	post(`{"mode":"standard"}`, 200)
	post(release, 409)
	if s.jobs.snapshot().Running {
		t.Fatal("reclaim must not restart the environment")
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
