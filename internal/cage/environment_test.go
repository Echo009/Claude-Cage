package cage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sylvinus/agent-vm/internal/mounts"
	"github.com/sylvinus/agent-vm/internal/paths"
)

func TestEnvironmentIdentitySurvivesProjectSelectionAndLegacyUpgrade(t *testing.T) {
	profile := t.TempDir()
	legacy, _ := filepath.EvalSymlinks(t.TempDir())
	prefs, _ := json.Marshal(map[string]string{"workspace": legacy})
	if err := os.WriteFile(filepath.Join(profile, "workbench.json"), prefs, 0600); err != nil {
		t.Fatal(err)
	}
	if EnvironmentDir(profile) == legacy {
		t.Fatal("selected project without an existing VM became the environment")
	}
	vmDir := filepath.Join(profile, "state", "lima", InstanceName(profile, legacy))
	if err := os.MkdirAll(vmDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "lima.yaml"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if EnvironmentDir(profile) != legacy {
		t.Fatal("existing VM disk was not retained during upgrade")
	}
	saved, _ := json.Marshal(map[string]string{"directory": legacy})
	if err := os.WriteFile(filepath.Join(profile, "environment.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "workbench.json"), []byte(`{"workspace":"/different-project"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if EnvironmentDir(profile) != legacy {
		t.Fatal("changing project changed the environment VM")
	}
}

func TestEnvironmentDirCandidatesSpaceFreeFallbackAcrossPlatforms(t *testing.T) {
	t.Run("space-free-profile-keeps-sibling", func(t *testing.T) {
		profile := filepath.Join(t.TempDir(), "profile")
		candidates := EnvironmentDirCandidates(profile)
		if len(candidates) != 1 || candidates[0] != profile+"-downloads" {
			t.Fatalf("expected normal sibling, got %v", candidates)
		}
	})

	t.Run("space-profile-prefers-custom-storage-sibling", func(t *testing.T) {
		base := t.TempDir()
		profile := filepath.Join(base, "Jae Young", ".claude-cage")
		storage := filepath.Join(base, "cagedata", "cage")
		if err := os.MkdirAll(profile, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(storage, 0700); err != nil {
			t.Fatal(err)
		}
		rec, _ := json.Marshal(storageRecord{Directory: storage, ID: strings.Repeat("a", 32)})
		if err := os.WriteFile(filepath.Join(profile, locationFile), rec, 0600); err != nil {
			t.Fatal(err)
		}
		candidates := EnvironmentDirCandidates(profile)
		if len(candidates) < 2 {
			t.Fatalf("expected storage sibling + fallbacks, got %v", candidates)
		}
		want := storage + "-downloads"
		if candidates[0] != want {
			t.Fatalf("first candidate = %q, want %q (all: %v)", candidates[0], want, candidates)
		}
		for _, c := range candidates {
			if why, bad := mounts.Unmountable(paths.Host(c)); bad {
				t.Fatalf("candidate %q is unmountable: %s", c, why)
			}
			if StoragePathsOverlap(c, storage) || StoragePathsOverlap(c, profile) {
				t.Fatalf("candidate %q overlaps private path", c)
			}
		}
	})

	t.Run("windows-fallback-order-skips-whitespace-and-appdata", func(t *testing.T) {
		oldWin := paths.Windows
		paths.Windows = func() bool { return true }
		t.Cleanup(func() { paths.Windows = oldWin })

		profile := filepath.Join(t.TempDir(), "Jae Young", ".claude-cage")
		if err := os.MkdirAll(profile, 0700); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{
			"ProgramData": `C:\ProgramData`,
			"PUBLIC":      `C:\Users\Public`,
		}
		candidates := environmentDirCandidates(profile, "windows", func(k string) string { return env[k] }, `C:\Users\Jae Young\AppData\Local\Temp`)
		if len(candidates) < 2 {
			t.Fatalf("expected ProgramData and Public fallbacks, got %v", candidates)
		}
		if !strings.HasPrefix(candidates[0], `C:\ProgramData\transfers-`) {
			t.Fatalf("first Windows fallback = %q, want C:\\ProgramData\\transfers-*", candidates[0])
		}
		if !strings.HasPrefix(candidates[1], `C:\Users\Public\Downloads\transfers-`) {
			t.Fatalf("second Windows fallback = %q, want C:\\Users\\Public\\Downloads\\transfers-*", candidates[1])
		}
		for _, c := range candidates {
			if why, bad := mounts.Unmountable(paths.Host(c)); bad {
				t.Fatalf("Windows candidate %q is unmountable: %s", c, why)
			}
			if strings.Contains(strings.ToLower(c), "cage") {
				t.Fatalf("fallback path %q must not expose project identity", c)
			}
		}
	})

	t.Run("darwin-and-linux-fallbacks-are-space-free", func(t *testing.T) {
		profile := filepath.Join(t.TempDir(), "Jae Young", ".claude-cage")
		if err := os.MkdirAll(profile, 0700); err != nil {
			t.Fatal(err)
		}
		darwinCands := environmentDirCandidates(profile, "darwin", func(string) string { return "" }, "/tmp")
		if len(darwinCands) == 0 || !strings.HasPrefix(darwinCands[0], "/Users/Shared/transfers-") {
			t.Fatalf("darwin fallbacks = %v", darwinCands)
		}
		linuxCands := environmentDirCandidates(profile, "linux", func(string) string { return "" }, "/tmp")
		if len(linuxCands) == 0 || !strings.HasPrefix(linuxCands[0], "/var/tmp/transfers-") {
			t.Fatalf("linux fallbacks = %v", linuxCands)
		}
		for _, c := range append(darwinCands, linuxCands...) {
			if strings.Contains(strings.ToLower(c), "cage") {
				t.Fatalf("fallback path %q must not expose project identity", c)
			}
		}
	})
}
