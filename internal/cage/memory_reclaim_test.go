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

func TestMemoryReleaseRequestReservedUntilPublicationAndExpires(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	id, err := RequestMemoryRelease(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	request, ok, stale := readMemoryReleaseRequest(dir, now.Add(time.Second))
	if !ok || stale || request.ID != id {
		t.Fatal("request not read", request, ok, stale)
	}
	r := reclaimPulse{claimed: true, last: MemoryReclaimStatus{Request: id, Active: true}}
	r.published(dir)
	if _, err := RequestMemoryRelease(dir, now.Add(time.Second)); !errors.Is(err, ErrMemoryReleasePending) {
		t.Fatal("second pending request:", err)
	}
	if request, ok, _ := readMemoryReleaseRequest(dir, now.Add(2*time.Second)); !ok || request.ID != id {
		t.Fatal("original request lost")
	}
	r.last.Active, r.last.EndedAt = false, now
	path := filepath.Join(dir, memoryReleaseRequestFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.published(dir)
	if !r.claimed {
		t.Fatal("an unreadable record made a completed request eligible again")
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r.published(dir)
	next, err := RequestMemoryRelease(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	r.claimed = true
	r.published(dir) // an old result cannot remove a different reservation
	if request, ok, stale := readMemoryReleaseRequest(dir, now.Add(memoryReleaseRequestTTL+time.Second)); ok || !stale || request.ID != next {
		t.Fatal("old request honoured")
	}
	if err := os.WriteFile(path, []byte(`{"id":"../../x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, stale := readMemoryReleaseRequest(dir, now); ok || !stale {
		t.Fatal("malformed request honoured")
	}
	r.claimed, r.last.Request = true, ""
	r.published(dir)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("request left behind", err)
	}
}

// A link in place of the reservation is never followed, even to a valid
// request, and never removed; it refuses new requests with its own error.
func TestMemoryReleaseReservationLinkNotFollowed(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	elsewhere := t.TempDir()
	if _, err := RequestMemoryRelease(elsewhere, now); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, memoryReleaseRequestFile)
	if err := os.Symlink(filepath.Join(elsewhere, memoryReleaseRequestFile), path); err != nil {
		t.Skip("symbolic links unavailable:", err)
	}
	if pending, err := MemoryReleasePending(dir); !pending || !errors.Is(err, ErrMemoryReleaseInvalid) {
		t.Fatal("link reported as", pending, err)
	}
	if _, err := RequestMemoryRelease(dir, now); !errors.Is(err, ErrMemoryReleaseInvalid) {
		t.Fatal("request over a link:", err)
	}
	if _, ok, stale := readMemoryReleaseRequest(dir, now); ok || stale {
		t.Fatal("link followed", ok, stale)
	}
	r := reclaimPulse{claimed: true, last: MemoryReclaimStatus{EndedAt: now}}
	r.published(dir)
	if _, err := os.Lstat(path); err != nil || !r.claimed {
		t.Fatal("link removed or reservation released", err, r.claimed)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.published(dir)
	if pending, err := MemoryReleasePending(dir); r.claimed || pending || err != nil {
		t.Fatal("not recovered after the link was removed", r.claimed, pending, err)
	}
	if _, err := RequestMemoryRelease(dir, now); err != nil {
		t.Fatal(err)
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
	if request, ok, _ := readMemoryReleaseRequest(dir, now); !ok || request.ID != accepted {
		t.Fatalf("wrong request reserved: %+v, wanted %s", request, accepted)
	}
}
