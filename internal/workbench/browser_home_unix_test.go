//go:build !windows

package workbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the real preference endpoint and guest scripts, redirecting the
// privileged Chromium policy write into a disposable directory.
func TestAccountBrowserFollowsBrowserPreferences(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil || sshExecutable() == "" {
		t.Skip("requires Python and OpenSSH to run the Linux guest scripts")
	}
	s := testServer(t)
	s.ready = true
	home := t.TempDir()
	const sudo = `#!/bin/bash
set -eu
[[ $1 == -n && $2 == /usr/bin/python3 && $3 == -I && $4 == -c ]] || exit 2
export SUDO_GID=$(id -g)
exec python3 -I -c '
import sys
from pathlib import Path
scope = {"__name__": "fixture"}
exec(sys.argv[1], scope)
scope["publish"](Path.home() / "policies", sys.stdin.read())
' "$5"
`
	if err := os.WriteFile(filepath.Join(home, "sudo"), []byte(sudo), 0700); err != nil {
		t.Fatal(err)
	}
	mobileTestSSH(t, s, home, []string{"HOME=" + home, "PATH=" + home + ":/usr/bin:/bin"})
	var regular string
	installMockBrowserTransport(s, func(r *http.Request) (*http.Response, error) {
		var input browserInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, err
		}
		regular = input.URL
		return okHealthResponse(), nil
	})
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(home, "policies", "new-tab.json"))
		if err != nil {
			t.Fatal(err)
		}
		var policy map[string]any
		if json.Unmarshal(data, &policy) != nil || policy["NewTabPageLocation"] != want || regular != want {
			t.Fatalf("ordinary browser %q, account browser policy %s, want %q", regular, data, want)
		}
	}
	if err := s.setBrowserHome(t.Context(), "token", browserHomeURL(s.preferences)); err != nil {
		t.Fatal(err)
	}
	check("https://www.bing.com/")
	bridge := workspaceControlBridge{owner: s}
	response := httptest.NewRecorder()
	bridge.handlePreferences(response, httptest.NewRequest("POST", "/preferences", strings.NewReader(
		`{"browser_home_url":"https://example.test/workspace","clock_12_hour":true}`)))
	if response.Code != http.StatusOK || !s.preferences.Clock12Hour {
		t.Fatal("workspace preference update failed")
	}
	check("https://example.test/workspace")
	const custom = "https://example.test/search?x=1&y=2#saved"
	save := func(url string) int {
		return request(s, "POST", "/api/browser/preferences", s.origin, `{"browser_home_url":"`+url+`"}`, true).Code
	}
	if save(custom) != 200 {
		t.Fatal("custom homepage rejected")
	}
	check(custom)
	if err := os.Rename(filepath.Join(home, "policies"), filepath.Join(home, "saved")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "policies"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if save("https://example.test/failure") == 200 || regular != custom || s.preferences.BrowserHomeURL != custom {
		t.Fatal("failed account browser update changed the saved or ordinary homepage")
	}
}
