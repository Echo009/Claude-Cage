package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirefoxPackageMigration(t *testing.T) {
	skipGuestScriptOnWindows(t)
	start := strings.Index(guestStart, "if [[ ! -x /usr/bin/firefox-esr")
	if start < 0 {
		t.Fatal("existing guests have no Firefox package migration")
	}
	end := strings.Index(guestStart[start:], "\nfi\n")
	if end < 0 {
		t.Fatal("unterminated migration")
	}
	script := "set -euo pipefail\n" + guestTools + "\n" + guestStart[start:start+end+4] + "\nprintf continued\n"
	script = strings.ReplaceAll(script, "/usr/bin/firefox-esr", `"$FIXTURE/installed"`)
	script = strings.ReplaceAll(script, "/var/lib/apt/lists", `"$FIXTURE/lists"`)
	for _, mode := range []string{"installed", "missing", "update-failure", "install-failure"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			lists := filepath.Join(dir, "lists")
			if err := os.Mkdir(lists, 0700); err != nil {
				t.Fatal(err)
			}
			for name, contents := range map[string]string{
				"security_Packages.lz4": "",
				"archive_Packages":      "package index",
				"lock":                  "",
			} {
				if err := os.WriteFile(filepath.Join(lists, name), []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "installed" {
				if err := os.WriteFile(filepath.Join(dir, "installed"), []byte("ok"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			commands := map[string]string{
				"sudo": "#!/bin/sh\nexec \"$@\"\n",
				"apt-get": `#!/bin/sh
set -eu
[ "$DEBIAN_FRONTEND" = noninteractive ]
[ "$APT_CONFIG" = "$FIXTURE/apt.conf" ]
printf '%s\n' "$*" >> "$FIXTURE/requests"
[ "$1" = -o ]
case "$2" in DPkg::Lock::Timeout=*) ;; *) exit 92;; esac
shift 2
case "$1" in
 -o)
  [ "$#" = 5 ]
  case "$2" in
   APT::Update::Pre-Invoke::=*) sh -ec "${2#*=}";;
   *) exit 92;;
  esac
  [ ! -e "$FIXTURE/lists/security_Packages.lz4" ]
  [ -s "$FIXTURE/lists/archive_Packages" ]
  [ -f "$FIXTURE/lists/lock" ]
  [ "$3" = -o ]
  [ "$4" = 'APT::Update::Error-Mode=any' ]
  [ "$5" = update ]
  [ "$MODE" != update-failure ];;
 install)
  [ "$MODE" != install-failure ] || exit 100
  [ "$*" = 'install -y --no-install-recommends --no-remove firefox-esr' ]
  touch "$FIXTURE/installed"; chmod +x "$FIXTURE/installed";;
 *) exit 91;;
esac
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			run := func() ([]byte, error) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+mode, "CAGE_APT_CONFIG="+filepath.Join(dir, "apt.conf"))
				return cmd.CombinedOutput()
			}
			out, err := run()
			failed := strings.HasSuffix(mode, "failure")
			if (err != nil) != failed || strings.Contains(string(out), "continued") == failed {
				t.Fatalf("migration %s: %v %s", mode, err, out)
			}
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			if mode == "installed" && len(requests) != 0 {
				t.Fatal("installed Firefox package triggered network access")
			}
			if mode == "update-failure" && strings.Contains(string(requests), "install") {
				t.Fatal("installation continued after failed package index update")
			}
			if mode == "missing" {
				if out, err := run(); err != nil {
					t.Fatalf("second startup: %v %s", err, out)
				}
				again, _ := os.ReadFile(filepath.Join(dir, "requests"))
				if string(again) != string(requests) {
					t.Fatal("second startup reinstalled Firefox package")
				}
			}
		})
	}
}
