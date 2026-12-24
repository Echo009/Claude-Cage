//go:build !cage_cloud

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cli"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

func TestUpdateToolsProbesMaintenanceInstance(t *testing.T) {
	profile := t.TempDir()
	t.Chdir(t.TempDir())
	env := cage.EnvironmentRecord{
		Directory:         filepath.Join(profile, "transfers"),
		IdentityDirectory: filepath.Join(profile, "original"),
	}
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "environment.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	// Stop at the launch boundary. Maintenance must not run after a failed probe.
	code := updateEnvironmentTools(filepath.Join(profile, "config.json"), func(_ []string, _ cli.IO, dir string) int {
		dir, err := vmname.AbsDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := cage.InstanceName(profile, dir)
		want := cage.InstanceName(profile, cage.EnvironmentDir(profile))
		if got != want {
			t.Fatalf("probe would start %q, maintenance uses %q", got, want)
		}
		return 17
	})
	if code != 17 {
		t.Fatalf("failed probe returned %d, want 17", code)
	}
}
