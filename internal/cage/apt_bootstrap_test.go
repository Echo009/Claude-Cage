package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPTBootstrapUpgradeFailureAndRetry(t *testing.T) {
	for _, mode := range []string{"current", "upgrade", "download-failure", "stale-candidate", "unconfigured", "no-utils"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			version := "3.0.3"
			if mode == "current" {
				version = "3.0.4"
			}
			os.WriteFile(filepath.Join(dir, "version"), []byte(version), 0600)
			os.WriteFile(filepath.Join(dir, "os-release"), []byte("ID=debian\nVERSION_ID=13\n"), 0600)
			os.WriteFile(filepath.Join(dir, "sentinel"), []byte("personal data stays"), 0600)
			commands := map[string]string{
				"sudo": "#!/bin/sh\nexec \"$@\"\n",
				"dpkg-query": `#!/bin/sh
case "$*" in
 *apt-utils*)
  case "$MODE" in no-utils) exit 1;; unconfigured) echo 'install ok unpacked';; *) echo 'install ok installed';; esac;;
 *) cat "$FIXTURE/version";;
esac
`,
				"dpkg": `#!/bin/sh
[ "$2" != 3.0.3 ]
`,
				"apt-get": `#!/bin/sh
printf '%s\n' "$*" >> "$FIXTURE/requests"
case "$*" in
 *Acquire::Retries=0*) ;; *) exit 92;;
esac
case "$*" in
 *'install '*)
  [ "$MODE" != download-failure ] || exit 100
  [ "$MODE" = stale-candidate ] || echo 3.0.4 > "$FIXTURE/version";;
esac
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(APTBootstrapScript, ". /etc/os-release", ". \"$FIXTURE/os-release\"")
			run := func() ([]byte, error) {
				cmd := exec.Command("sh", "-c", script+"\nprintf continued >> \"$FIXTURE/continued\"\n")
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+mode, "TMPDIR="+dir)
				return cmd.CombinedOutput()
			}
			out, err := run()
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			fail := mode == "download-failure" || mode == "stale-candidate"
			if fail {
				if err == nil {
					t.Fatalf("failure continued: %s", out)
				}
				if mode == "download-failure" && !strings.Contains(string(out), "APT_FAILED exit=100 command=apt-get ") {
					t.Fatalf("failed bootstrap did not report its APT command: %s", out)
				}
				if _, err := os.Stat(filepath.Join(dir, "continued")); !os.IsNotExist(err) {
					t.Fatal("continued after failed bootstrap")
				}
				mode = "upgrade"
				if out, err := run(); err != nil {
					t.Fatalf("retry failed: %v %s", err, out)
				}
			} else if err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if mode == "current" && len(requests) != 0 {
				t.Fatal("current version used network")
			}
			if strings.Contains(string(requests), "apt-utils") && (mode == "unconfigured" || mode == "no-utils") {
				t.Fatal("upgraded uninstalled apt-utils")
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "sentinel")); string(data) != "personal data stays" {
				t.Fatal("personal data changed")
			}
		})
	}
}

func TestGuestInstallEntrypointsCheckAPTFirst(t *testing.T) {
	for name, script := range map[string]string{"lima": DebianPrepareScript, "services": GuestSetup, "start": DefaultConfig().StartScript(), "tools": ToolsUpdateScript()} {
		gate := strings.Index(script, "CAGE_APT_BOOTSTRAP")
		install := strings.Index(script, "apt-get install")
		if gate < 0 || (install >= 0 && gate > install) {
			t.Fatalf("%s installs before APT check", name)
		}
		if !strings.Contains(script, "dpkg --force-confdef --force-confold --configure -a") {
			t.Fatalf("%s omits non-interactive dpkg self-healing", name)
		}
	}
}

func TestAPTBootstrapRepairsInterruptedDpkgAndWaitsOnLock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lockFails int
		hardFail  bool
		wantCalls string
		wantErr   bool
	}{
		{"repairs-when-apt-current", 0, false, "1", false},
		{"retries-transient-lock", 2, false, "3", false},
		{"stops-on-non-lock-error", 0, true, "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "os-release"), []byte("ID=debian\nVERSION_ID=13\n"), 0600)
			commands := map[string]string{
				"sudo":       "#!/bin/sh\nexec \"$@\"\n",
				"sleep":      "#!/bin/sh\nexit 0\n",
				"dpkg-query": "#!/bin/sh\necho 3.0.4\n",
				"dpkg": `#!/bin/sh
if [ "$1" = --compare-versions ]; then exit 0; fi
[ "$DEBIAN_FRONTEND" = noninteractive ] || exit 91
count=0
if [ -f "$FIXTURE/dpkg-calls" ]; then count=$(cat "$FIXTURE/dpkg-calls"); fi
count=$((count + 1))
printf '%s' "$count" > "$FIXTURE/dpkg-calls"
if [ "$HARD_FAIL" = 1 ]; then
  echo "dpkg: error processing package broken (--configure):" >&2
  exit 1
fi
if [ "$count" -le "$LOCK_FAILS" ]; then
  echo "dpkg: error: dpkg frontend lock was locked by another process with pid 42" >&2
  exit 2
fi
exit 0
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(APTBootstrapScript, ". /etc/os-release", ". \"$FIXTURE/os-release\"")
			hardFail := "0"
			if tc.hardFail {
				hardFail = "1"
			}
			cmd := exec.Command("sh", "-c", script)
			cmd.Env = append(os.Environ(),
				"PATH="+dir+":"+os.Getenv("PATH"),
				"FIXTURE="+dir,
				"TMPDIR="+dir,
				"LOCK_FAILS="+string(rune('0'+tc.lockFails)),
				"HARD_FAIL="+hardFail,
			)
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.wantErr {
				t.Fatalf("wantErr=%v got err=%v out=%s", tc.wantErr, err, out)
			}
			calls, readErr := os.ReadFile(filepath.Join(dir, "dpkg-calls"))
			if readErr != nil || string(calls) != tc.wantCalls {
				t.Fatalf("dpkg calls = %q (err=%v), want %q; out=%s", calls, readErr, tc.wantCalls, out)
			}
			if tc.hardFail && !strings.Contains(string(out), "error processing package broken") {
				t.Fatalf("dpkg diagnostic missing from stderr: %s", out)
			}
		})
	}
}
