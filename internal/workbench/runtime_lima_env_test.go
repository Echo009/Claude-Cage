package workbench

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sylvinus/agent-vm/internal/vm"
)

func lookupEnvValue(env []string, name string) (string, bool) {
	var (
		found bool
		value string
	)
	for _, entry := range env {
		key, val, ok := strings.Cut(entry, "=")
		if ok && sameEnvKey(key, name) {
			found = true
			value = val
		}
	}
	return value, found
}

func TestSanitizeCageLimaHomeEnv(t *testing.T) {
	root := t.TempDir()
	cageLima := filepath.Join(root, "profile", "state", "lima")
	externalLima := filepath.Join(root, "user-lima")
	if err := os.MkdirAll(cageLima, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(externalLima, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("unset LIMA_HOME stays absent", func(t *testing.T) {
		got := sanitizeCageLimaHomeEnv([]string{"PATH=/usr/bin"}, cageLima, "")
		if val, ok := lookupEnvValue(got, "LIMA_HOME"); ok {
			t.Fatalf("unexpected LIMA_HOME=%q", val)
		}
	})

	t.Run("external user LIMA_HOME is preserved", func(t *testing.T) {
		got := sanitizeCageLimaHomeEnv([]string{"PATH=/usr/bin", "LIMA_HOME=" + externalLima}, cageLima, externalLima)
		val, ok := lookupEnvValue(got, "LIMA_HOME")
		if !ok || val != externalLima {
			t.Fatalf("LIMA_HOME = (%q, %v), want (%q, true)", val, ok, externalLima)
		}
	})

	t.Run("leaked Cage LIMA_HOME is stripped when user had none", func(t *testing.T) {
		got := sanitizeCageLimaHomeEnv([]string{"PATH=/usr/bin", "LIMA_HOME=" + cageLima + string(os.PathSeparator)}, cageLima, "")
		if val, ok := lookupEnvValue(got, "LIMA_HOME"); ok {
			t.Fatalf("leaked LIMA_HOME was not stripped: %q", val)
		}
	})

	t.Run("leaked Cage LIMA_HOME restores user LIMA_HOME", func(t *testing.T) {
		got := sanitizeCageLimaHomeEnv([]string{"PATH=/usr/bin", "LIMA_HOME=" + cageLima}, cageLima, externalLima)
		val, ok := lookupEnvValue(got, "LIMA_HOME")
		if !ok || val != externalLima {
			t.Fatalf("LIMA_HOME = (%q, %v), want (%q, true)", val, ok, externalLima)
		}
	})

	t.Run("genuine conflict where user LIMA_HOME matches Cage is preserved", func(t *testing.T) {
		got := sanitizeCageLimaHomeEnv([]string{"PATH=/usr/bin", "LIMA_HOME=" + cageLima}, cageLima, cageLima)
		val, ok := lookupEnvValue(got, "LIMA_HOME")
		if !ok || val != cageLima {
			t.Fatalf("genuine conflict LIMA_HOME = (%q, %v), want (%q, true)", val, ok, cageLima)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("symlink alias to Cage LIMA_HOME is recognized and stripped", func(t *testing.T) {
			alias := filepath.Join(root, "lima-link")
			if err := os.Symlink(cageLima, alias); err != nil {
				t.Fatal(err)
			}
			got := sanitizeCageLimaHomeEnv([]string{"PATH=/usr/bin", "LIMA_HOME=" + alias}, cageLima, "")
			if val, ok := lookupEnvValue(got, "LIMA_HOME"); ok {
				t.Fatalf("symlink-aliased leaked LIMA_HOME was not stripped: %q", val)
			}
		})
	}
}

func TestRunCageDoesNotLeakDeviceResetLimaHome(t *testing.T) {
	if outPath := os.Getenv("CAGE_TEST_LIMA_HOME_OUT"); outPath != "" {
		val, ok := os.LookupEnv("LIMA_HOME")
		payload := fmt.Sprintf("SET=%v\nVAL=%s\n", ok, val)
		if err := os.WriteFile(outPath, []byte(payload), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}

	origVal, origHad := os.LookupEnv("LIMA_HOME")
	t.Cleanup(func() {
		if origHad {
			_ = os.Setenv("LIMA_HOME", origVal)
		} else {
			_ = os.Unsetenv("LIMA_HOME")
		}
	})

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	runHelper := func(t *testing.T, s *Server) (string, bool) {
		t.Helper()
		outPath := filepath.Join(t.TempDir(), "lima-home.txt")
		t.Setenv("CAGE_TEST_LIMA_HOME_OUT", outPath)
		if err := writePrivate(filepath.Join(s.profile, "environment.json"), map[string]string{"directory": t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		s.exe = exe
		if _, err := s.submitJob("setup", func() error {
			return s.runCage("-test.run=^TestRunCageDoesNotLeakDeviceResetLimaHome$")
		}); err != nil {
			t.Fatal(err)
		}
		job := awaitJobIdle(t, &s.jobs)
		if job.Error != "" {
			t.Fatalf("helper runCage failed: %+v", job)
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("failed to read child env output: %v (log=%s)", err, job.Log)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "SET=") || !strings.HasPrefix(lines[1], "VAL=") {
			t.Fatalf("unexpected child env output: %q", string(raw))
		}
		return strings.TrimPrefix(lines[1], "VAL="), lines[0] == "SET=true"
	}

	t.Run("device reset leaves unset LIMA_HOME unset for process and child", func(t *testing.T) {
		if err := os.Unsetenv("LIMA_HOME"); err != nil {
			t.Fatal(err)
		}
		s := testServer(t)
		_, _ = s.hookCurrentLima(context.Background(), "nonexistent-instance")
		if val, ok := os.LookupEnv("LIMA_HOME"); ok {
			t.Fatalf("hookCurrentLima leaked LIMA_HOME=%q into process env", val)
		}
		val, ok := runHelper(t, s)
		if ok {
			t.Fatalf("child inherited unexpected LIMA_HOME=%q", val)
		}
	})

	t.Run("direct vm.NewLima leak is stripped by runCage when user had no LIMA_HOME", func(t *testing.T) {
		if err := os.Unsetenv("LIMA_HOME"); err != nil {
			t.Fatal(err)
		}
		s := testServer(t)
		if _, err := vm.NewLima(s.deviceResetLimaHome(), filepath.Join(s.profile, "state")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Unsetenv("LIMA_HOME") })
		val, ok := runHelper(t, s)
		if ok {
			t.Fatalf("runCage leaked vm.NewLima LIMA_HOME=%q to child", val)
		}
	})

	t.Run("external user LIMA_HOME survives device reset and direct vm.NewLima", func(t *testing.T) {
		external := t.TempDir()
		if err := os.Setenv("LIMA_HOME", external); err != nil {
			t.Fatal(err)
		}
		s := testServer(t)
		_, _ = s.hookCurrentLima(context.Background(), "nonexistent-instance")
		if got := os.Getenv("LIMA_HOME"); got != external {
			t.Fatalf("hookCurrentLima changed process LIMA_HOME to %q, want %q", got, external)
		}
		val, ok := runHelper(t, s)
		if !ok || val != external {
			t.Fatalf("child LIMA_HOME = (%q, %v), want (%q, true) after hookCurrentLima", val, ok, external)
		}

		// Also verify runCage restores external LIMA_HOME if vm.NewLima mutated it directly.
		if _, err := vm.NewLima(s.deviceResetLimaHome(), filepath.Join(s.profile, "state")); err != nil {
			t.Fatal(err)
		}
		val, ok = runHelper(t, s)
		if !ok || val != external {
			t.Fatalf("child LIMA_HOME = (%q, %v), want (%q, true) after direct vm.NewLima", val, ok, external)
		}
	})

	t.Run("genuine user conflict with Cage LIMA_HOME is preserved for child conflict check", func(t *testing.T) {
		s := testServer(t)
		cageLima := s.deviceResetLimaHome()
		if err := os.Setenv("LIMA_HOME", cageLima); err != nil {
			t.Fatal(err)
		}
		_, _ = s.hookCurrentLima(context.Background(), "nonexistent-instance")
		if got := os.Getenv("LIMA_HOME"); got != cageLima {
			t.Fatalf("process LIMA_HOME = %q, want %q", got, cageLima)
		}
		val, ok := runHelper(t, s)
		if !ok || val != cageLima {
			t.Fatalf("child LIMA_HOME = (%q, %v), want (%q, true) for genuine conflict", val, ok, cageLima)
		}
	})
}
