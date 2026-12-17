package workbench

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

const reclaimFixture = "testdata/memory-reclaim-responses.json"

var updateReclaimFixture = flag.Bool("update-reclaim-fixture", false, "rewrite "+reclaimFixture)

type reclaimFixtureStep struct {
	Name      string               `json:"name"`
	Resources map[string]any       `json:"resources"`
	Release   *reclaimFixtureReply `json:"release,omitempty"`
}

type reclaimFixtureReply struct {
	Status   int     `json:"status"`
	Request  string  `json:"request,omitempty"`
	Previous *string `json:"previous,omitempty"`
	Error    string  `json:"error,omitempty"`
	Recovery string  `json:"recovery,omitempty"`
}

// The interface tests in ui/src/memory-reclaim-state.test.mjs replay these
// responses of the real handlers: two windows share one instance, then a
// quick restart leaves the previous agent's sample behind, and finally a
// sample expires as a click arrives. Times, ages and
// process IDs differ between runs and are normalized; request IDs are
// numbered in order of appearance.
func TestMemoryReclaimResponsesForInterface(t *testing.T) {
	s, dir, write := reclaimInstance(t)
	if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": cage.MemoryReclaimManual}); err != nil {
		t.Fatal(err)
	}
	agent := os.Getpid()
	write("cage-running.json", map[string]int{"pid": agent})
	ids := map[string]string{}
	number := func(real string) string {
		if fixed, ok := ids[real]; ok {
			return fixed
		}
		ids[real] = fmt.Sprintf("%016x", len(ids)+1)
		return ids[real]
	}
	publishAt := func(observed time.Time, pid int, reclaim cage.MemoryReclaimStatus) {
		t.Helper()
		reclaim.Mode = cage.MemoryReclaimManual
		write("cage-resources.json", cage.ResourceStatus{Version: 1, PID: pid, UpdatedAt: observed, ObservedAt: observed,
			Maximum: 12 << 30, Target: 12 << 30, CPUs: 4, Reclaim: &reclaim,
			Guest: &cage.ResourceSample{Total: 12 << 30, Available: 8 << 30, Boot: "00000000-1234-1234-1234-123456789012"}})
	}
	publish := func(pid int, reclaim cage.MemoryReclaimStatus) {
		t.Helper()
		publishAt(time.Now(), pid, reclaim)
	}
	// Only the hostagent removes a reservation, after publishing its result.
	published := func() {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, "memory-release-request.json")); err != nil {
			t.Fatal(err)
		}
	}
	var steps []reclaimFixtureStep
	// beforeRelease changes the status between the window's read and its click.
	record := func(name string, release int, beforeRelease ...func()) string {
		t.Helper()
		step := reclaimFixtureStep{Name: name, Resources: reclaimResources(t, s, agent, ids)}
		var requested string
		if release != 0 {
			for _, change := range beforeRelease {
				change()
			}
			w := postReclaim(s, `{"release":true}`)
			if w.Code != release {
				t.Fatalf("%s: release returned %d, want %d: %s", name, w.Code, release, w.Body.String())
			}
			step.Release = &reclaimFixtureReply{Status: w.Code, Recovery: w.Header().Get("X-Cage-Recovery")}
			if w.Code == http.StatusOK {
				var reply struct {
					Request  string  `json:"request"`
					Previous *string `json:"previous"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Request == "" || reply.Previous == nil {
					t.Fatalf("%s: %s", name, w.Body.String())
				}
				requested, step.Release.Request = reply.Request, number(reply.Request)
				previous := *reply.Previous
				if previous != "" {
					previous = number(previous)
				}
				step.Release.Previous = &previous
			} else {
				step.Release.Error = strings.TrimSpace(w.Body.String())
			}
		}
		steps = append(steps, step)
		return requested
	}

	earlier := "5f0c2d7e9a1b3c4d"
	number(earlier)
	publish(agent, cage.MemoryReclaimStatus{Trigger: "manual", Request: earlier, Result: "complete", Steps: 1})
	s.op.Lock()
	record("operation_rejected", http.StatusConflict)
	record("operation_still_busy", 0)
	s.op.Unlock()
	first := record("idle", http.StatusOK)
	record("pending_elsewhere", http.StatusConflict)
	publish(agent, cage.MemoryReclaimStatus{Active: true, RestorePending: true, Trigger: "manual", Request: first, Result: "restoring", Steps: 2})
	record("restoring", http.StatusConflict)
	published()
	publish(agent, cage.MemoryReclaimStatus{Trigger: "manual", Request: first, Result: "complete", Steps: 2})
	second := record("complete", http.StatusOK)
	publish(agent, cage.MemoryReclaimStatus{Trigger: "manual", Request: second, Result: "complete", Steps: 1})
	// The result can be visible just before the reservation disappears.
	record("published_still_reserved", http.StatusConflict)
	published()
	record("newer_request_complete", 0)
	// The running record names the current agent; this sample is older.
	publish(agent+1, cage.MemoryReclaimStatus{Trigger: "manual", Request: second, Result: "complete", Steps: 1})
	record("previous_agent_sample", http.StatusConflict)
	publish(agent, cage.MemoryReclaimStatus{})
	fourth := record("current_agent_sample", http.StatusOK)
	published()
	done := cage.MemoryReclaimStatus{Trigger: "manual", Request: fourth, Result: "complete", Steps: 1}
	publish(agent, done)
	// The sample the window read expires just as its click arrives. The next
	// sample reports the same state at a new time and authorizes a release.
	record("sample_expired_on_arrival", http.StatusConflict, func() { publishAt(time.Now().Add(-11*time.Second), agent, done) })
	publish(agent, done)
	sixth := record("same_state_new_sample", http.StatusOK)
	published()
	done = cage.MemoryReclaimStatus{Trigger: "manual", Request: sixth, Result: "complete", Steps: 1}
	publish(agent, done)
	// Another window switches to standard just before the click and back to
	// manual before the next sample: the same state at a new time.
	setMode := func(mode cage.MemoryReclaimMode) {
		t.Helper()
		if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": mode}); err != nil {
			t.Fatal(err)
		}
	}
	record("mode_switched_elsewhere", http.StatusConflict, func() { setMode(cage.MemoryReclaimStandard) })
	setMode(cage.MemoryReclaimManual)
	publish(agent, done)
	seventh := record("mode_switched_back", http.StatusOK)
	published()
	done = cage.MemoryReclaimStatus{Trigger: "manual", Request: seventh, Result: "complete", Steps: 1}
	publish(agent, done)
	// Something other than a request file holds the reservation's name.
	reservation := filepath.Join(dir, "memory-release-request.json")
	if err := os.Mkdir(reservation, 0o700); err != nil {
		t.Fatal(err)
	}
	record("reservation_not_a_file", http.StatusConflict)
	if err := os.Remove(reservation); err != nil {
		t.Fatal(err)
	}
	publish(agent, done)
	record("reservation_restored", http.StatusOK)

	data, err := json.MarshalIndent(map[string]any{
		"about": "Generated by TestMemoryReclaimResponsesForInterface in internal/workbench; run it with -update-reclaim-fixture after changing the handlers.",
		"steps": steps,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if *updateReclaimFixture {
		if err := os.MkdirAll(filepath.Dir(reclaimFixture), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(reclaimFixture, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if want, err := os.ReadFile(reclaimFixture); err != nil || !bytes.Equal(want, data) {
		t.Fatalf("%s is out of date (%v); rerun this test with -update-reclaim-fixture and review the diff:\n%s", reclaimFixture, err, data)
	}
}

// reclaimResources keeps the parts of the resources response the reclaim
// panel reads. The allocation fields depend on the host running the test.
func reclaimResources(t *testing.T, s *Server, agent int, ids map[string]string) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	s.resourceStatusForHost(w, httptest.NewRequest(http.MethodGet, "/api/environment/resources", nil), "darwin")
	body := w.Body.String()
	for real, fixed := range ids {
		body = strings.ReplaceAll(body, real, fixed)
	}
	var full map[string]any
	if err := json.Unmarshal([]byte(body), &full); err != nil || w.Code != http.StatusOK {
		t.Fatalf("resources returned %d: %s", w.Code, body)
	}
	view := map[string]any{}
	for _, key := range []string{"running", "memory_reclaim_mode", "memory_reclaim_restart_required", "memory_reclaim_sample_current", "memory_reclaim_blocker"} {
		if value, ok := full[key]; ok {
			view[key] = value
		}
	}
	observation, ok := full["observation"].(map[string]any)
	age, aged := full["observation_age_ms"].(float64)
	pid, owned := observation["pid"].(float64)
	if !ok || !aged || age < 0 || age > 10000 || !owned {
		t.Fatalf("missing current observation: %s", body)
	}
	view["observation_age_ms"] = 0
	observation["updated_at"], observation["observed_at"] = "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"
	// 1000 is the running agent; any other value an agent it replaced.
	observation["pid"] = 1000 + int(pid) - agent
	view["observation"] = observation
	return view
}
