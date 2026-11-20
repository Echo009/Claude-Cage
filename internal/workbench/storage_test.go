package workbench

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sylvinus/agent-vm/internal/cage"
	"github.com/sylvinus/agent-vm/internal/guestprofile"
)

func TestStorageAPIMissingCustomDirectorySwitchRecreateAndReset(t *testing.T) {
	s := testServer(t)
	const endpoint = "/api/environment/storage"
	query := func() cage.StorageLocation {
		t.Helper()
		r := request(s, http.MethodGet, endpoint, s.origin, "", true)
		var loc cage.StorageLocation
		if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &loc) != nil {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
		return loc
	}
	postStorage := func(payload map[string]any) Job {
		t.Helper()
		body, _ := json.Marshal(payload)
		r := request(s, http.MethodPost, endpoint, s.origin, string(body), true)
		if r.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", endpoint, r.Code, r.Body.String())
		}
		return awaitJobIdle(t, &s.jobs)
	}

	initial := query()
	cageData := filepath.Join(t.TempDir(), "CageData")
	if job := postStorage(map[string]any{
		"directory": cageData, "previous": initial.Directory, "migrate": false,
	}); job.Error != "" {
		t.Fatal(job)
	}
	configured := query()
	if !configured.Custom || configured.Missing || !configured.CanChange {
		t.Fatalf("unexpected configured storage: %+v", configured)
	}

	// Simulate manual deletion of CageData while ~/.claude-cage remains intact.
	if err := os.RemoveAll(configured.Directory); err != nil {
		t.Fatal(err)
	}
	missing := query()
	if !missing.Missing || !missing.Custom || missing.HasEnvironment || !missing.CanChange {
		t.Fatalf("GET %s did not return recoverable missing state: %+v", endpoint, missing)
	}
	if missing.Directory != configured.Directory || missing.DefaultDirectory == "" {
		t.Fatalf("missing location omitted directory metadata: %+v", missing)
	}

	// Onboarding read endpoints must stay usable (HTTP 200) instead of failing with 400.
	if r := desktopRequestForTest(s, http.MethodGet, "/api/environment/guest-systems", nil); r.Code != http.StatusOK {
		t.Fatalf("guest-systems failed on missing storage: %d %s", r.Code, r.Body.String())
	}
	if r := desktopRequestForTest(s, http.MethodGet, "/api/environment/guest-profile", nil); r.Code != http.StatusOK {
		t.Fatalf("guest-profile failed on missing storage: %d %s", r.Code, r.Body.String())
	}
	// Starting an environment must still refuse missing storage before creating guest-profile.json.
	if err := s.prepareGuestProfile(nil); err == nil {
		t.Fatal("prepareGuestProfile succeeded while custom storage was missing")
	}

	// Switch to a new directory while the old one is missing.
	nextDir := filepath.Join(t.TempDir(), "CageData2")
	if job := postStorage(map[string]any{
		"directory": nextDir, "previous": missing.Directory, "migrate": false,
	}); job.Error != "" {
		t.Fatalf("switching from missing storage failed: %+v", job)
	}
	switched := query()
	realNext, err := filepath.EvalSymlinks(nextDir)
	if err != nil || switched.Missing || !switched.Custom || switched.Directory != realNext {
		t.Fatalf("unexpected switched storage: %+v (want %s, err=%v)", switched, realNext, err)
	}

	// Existing data must be preserved and reset_default must be rejected while storage exists.
	diskPath := filepath.Join(switched.Directory, "state", "lima", "vm", "disk")
	if err := os.MkdirAll(filepath.Dir(diskPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath, []byte("keep-me"), 0600); err != nil {
		t.Fatal(err)
	}
	withDisk := query()
	if !withDisk.HasEnvironment {
		t.Fatal("existing VM disk not detected")
	}
	if job := postStorage(map[string]any{
		"directory": withDisk.DefaultDirectory, "previous": withDisk.Directory, "migrate": true, "reset_default": true,
	}); job.Error == "" {
		t.Fatal("reset_default succeeded on intact storage")
	}
	if data, err := os.ReadFile(diskPath); err != nil || string(data) != "keep-me" {
		t.Fatalf("intact user disk was disturbed: %q %v", data, err)
	}

	// Delete the custom directory again, recreate the same path, then delete and reset to default.
	if err := os.RemoveAll(switched.Directory); err != nil {
		t.Fatal(err)
	}
	missingAgain := query()
	if !missingAgain.Missing {
		t.Fatalf("expected missing state: %+v", missingAgain)
	}
	if job := postStorage(map[string]any{
		"directory": missingAgain.Directory, "previous": missingAgain.Directory, "migrate": false,
	}); job.Error != "" {
		t.Fatalf("recreating deleted storage path failed: %+v", job)
	}
	recreated := query()
	if recreated.Missing || !recreated.Custom || recreated.Directory != missingAgain.Directory {
		t.Fatalf("unexpected recreated state: %+v", recreated)
	}

	if err := os.RemoveAll(recreated.Directory); err != nil {
		t.Fatal(err)
	}
	missingForReset := query()
	if job := postStorage(map[string]any{
		"directory": missingForReset.DefaultDirectory, "previous": missingForReset.Directory, "migrate": false,
	}); job.Error != "" {
		t.Fatalf("resetting missing storage to default directory failed: %+v", job)
	}
	reset := query()
	if reset.Custom || reset.Missing || reset.HasEnvironment || reset.Directory != missingForReset.DefaultDirectory {
		t.Fatalf("unexpected reset storage state: %+v", reset)
	}
}

func TestDisklessBaseBuildingDoesNotLockStorageOrGuestProfile(t *testing.T) {
	s := testServer(t)
	baseBuilding := filepath.Join(s.profile, "state", "lima", "base-building")
	if err := os.MkdirAll(baseBuilding, 0700); err != nil {
		t.Fatal(err)
	}
	for _, meta := range []string{"lima.yaml", "cloud-config.yaml", "lima-version"} {
		if err := os.WriteFile(filepath.Join(baseBuilding, meta), []byte("meta"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Storage must not report an existing environment.
	r := request(s, http.MethodGet, "/api/environment/storage", s.origin, "", true)
	var loc cage.StorageLocation
	if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &loc) != nil {
		t.Fatalf("storage GET: %d %s", r.Code, r.Body.String())
	}
	if loc.HasEnvironment {
		t.Fatalf("diskless base-building locked storage: %+v", loc)
	}

	// Guest installation view must report fresh=true.
	view, err := s.guestInstallView()
	if err != nil || !view.Fresh {
		t.Fatalf("diskless base-building locked guestInstallView: %+v %v", view, err)
	}

	// Guest profile must remain editable and allow saving custom options.
	gpResp := desktopRequestForTest(s, http.MethodGet, "/api/environment/guest-profile", nil)
	var gpView struct {
		Editable bool `json:"editable"`
	}
	if gpResp.Code != http.StatusOK || json.Unmarshal(gpResp.Body.Bytes(), &gpView) != nil || !gpView.Editable {
		t.Fatalf("diskless base-building locked guest profile: %d %s", gpResp.Code, gpResp.Body.String())
	}
	opts := guestprofile.Options{Hostname: "DEV-BOX", Username: "alex", BrowserUsername: "web"}
	if err := s.prepareGuestProfile(&opts); err != nil {
		t.Fatalf("prepareGuestProfile rejected custom options with diskless base-building: %v", err)
	}

	// Adding an actual VM disk inside base-building must lock fresh storage and profile editing.
	s2 := testServer(t)
	bb2 := filepath.Join(s2.profile, "state", "lima", "base-building")
	if err := os.MkdirAll(bb2, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bb2, "disk"), []byte("real-disk"), 0600); err != nil {
		t.Fatal(err)
	}
	view2, err := s2.guestInstallView()
	if err != nil || view2.Fresh {
		t.Fatalf("base-building with disk should not be fresh: %+v %v", view2, err)
	}
	gpResp2 := desktopRequestForTest(s2, http.MethodGet, "/api/environment/guest-profile", nil)
	var gpView2 struct {
		Editable bool `json:"editable"`
	}
	if gpResp2.Code != http.StatusOK || json.Unmarshal(gpResp2.Body.Bytes(), &gpView2) != nil || gpView2.Editable {
		t.Fatalf("base-building with disk left guest profile editable: %d %s", gpResp2.Code, gpResp2.Body.String())
	}
	if err := s2.prepareGuestProfile(&opts); err == nil {
		t.Fatal("prepareGuestProfile allowed custom options when base-building already has a disk")
	}
}
