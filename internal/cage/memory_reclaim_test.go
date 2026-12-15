package cage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryReclaimModeDefaultsToStandard(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	if got := LoadMemoryReclaimMode(""); got != MemoryReclaimStandard {
		t.Fatal("no config path:", got)
	}
	if got := LoadMemoryReclaimMode(config); got != MemoryReclaimStandard {
		t.Fatal("missing file:", got)
	}
	for content, want := range map[string]MemoryReclaimMode{
		`{"mode":"smart"}`:                             MemoryReclaimSmart,
		`{"mode":"manual"}`:                            MemoryReclaimManual,
		`{"mode":"standard"}`:                          MemoryReclaimStandard,
		`{"mode":"aggressive"}`:                        MemoryReclaimStandard,
		`{"mode":""}`:                                  MemoryReclaimStandard,
		`{"mode":"smart"} {}`:                          MemoryReclaimStandard,
		`{"mode":"smart"}` + strings.Repeat(" ", 4096): MemoryReclaimStandard,
		`not json`:                                     MemoryReclaimStandard,
		`{}`:                                           MemoryReclaimStandard,
	} {
		if err := os.WriteFile(MemoryReclaimPath(config), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := LoadMemoryReclaimMode(config); got != want {
			t.Fatalf("%s: got %s want %s", content, got, want)
		}
	}
	// The allocation file is separate: an old resource-limits.json is untouched.
	if MemoryReclaimPath(config) == ResourceAllocationPath(config) {
		t.Fatal("mode shares the allocation file")
	}
}

func TestVZMemoryControlOnlyForVZInstancesOnMacOS(t *testing.T) {
	dir := t.TempDir()
	if VZMemoryControl("darwin", dir) {
		t.Fatal("instance without vz-identifier")
	}
	if err := os.Mkdir(filepath.Join(dir, "vz-identifier"), 0o700); err != nil {
		t.Fatal(err)
	}
	if VZMemoryControl("darwin", dir) {
		t.Fatal("directory accepted as vz-identifier")
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "vz-identifier"), []byte("id"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !VZMemoryControl("darwin", other) {
		t.Fatal("VZ instance not recognised")
	}
	for _, goos := range []string{"windows", "linux"} {
		if VZMemoryControl(goos, other) {
			t.Fatal("offered on", goos)
		}
	}
}

func TestMemoryReleaseRequestIsTakenOnceAndExpires(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	id, err := RequestMemoryRelease(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	request, ok, stale := takeMemoryReleaseRequest(dir, now.Add(time.Second))
	if !ok || stale || request.ID != id {
		t.Fatal("request not taken", request, ok, stale)
	}
	if _, ok, stale := takeMemoryReleaseRequest(dir, now.Add(2*time.Second)); ok || stale {
		t.Fatal("request taken twice")
	}
	first, err := RequestMemoryRelease(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RequestMemoryRelease(dir, now.Add(time.Second)); !errors.Is(err, ErrMemoryReleasePending) {
		t.Fatal("second pending request:", err)
	}
	if request, ok, _ := takeMemoryReleaseRequest(dir, now.Add(2*time.Second)); !ok || request.ID != first {
		t.Fatal("original request lost")
	}
	if _, err := RequestMemoryRelease(dir, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, stale := takeMemoryReleaseRequest(dir, now.Add(memoryReleaseRequestTTL+time.Second)); ok || !stale {
		t.Fatal("old request honoured")
	}
	if err := os.WriteFile(filepath.Join(dir, memoryReleaseRequestFile), []byte(`{"id":"../../x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, stale := takeMemoryReleaseRequest(dir, now); ok || !stale {
		t.Fatal("malformed request honoured")
	}
	if _, err := os.Stat(filepath.Join(dir, memoryReleaseRequestFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("request left behind", err)
	}
}

func TestMemoryReleaseConcurrentClicks(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	type response struct {
		id  string
		err error
	}
	results := make(chan response, 8)
	for range cap(results) {
		go func() {
			id, err := RequestMemoryRelease(dir, now)
			results <- response{id, err}
		}()
	}
	var accepted string
	for range cap(results) {
		res := <-results
		if errors.Is(res.err, ErrMemoryReleasePending) {
			continue
		}
		if res.err != nil || accepted != "" {
			t.Fatalf("another click accepted or failed unexpectedly: %+v", res)
		}
		accepted = res.id
	}
	if request, ok, _ := takeMemoryReleaseRequest(dir, now); !ok || request.ID != accepted {
		t.Fatalf("wrong request taken: %+v, wanted %s", request, accepted)
	}
}
