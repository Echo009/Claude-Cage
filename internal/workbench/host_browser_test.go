package workbench

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func installBrowserManifest(t *testing.T, plugins string) {
	t.Helper()
	dir := filepath.Join(plugins, "camoucat")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"camoucat","version":"0.1.0","displayName":"Camoucat","description":"Local browser","kind":"host","engines":{"cage":">=0.2.9"},"permissions":["commands","files","network"],"contributes":{"hostBrowser":"camoucat"}}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHostBrowserAccessAndLifecycle(t *testing.T) {
	s := testServer(t)
	const path = "/api/host-browser"
	request := func(trusted bool, initiator string) int {
		req := httptest.NewRequest("GET", s.origin+path, nil)
		if trusted {
			req = trustedPluginRequest(s, "GET", s.origin+path, "")
		}
		req.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
		req.Header.Set("Origin", s.origin)
		req.Header.Set(desktopclient.JobInitiatorHeader, initiator)
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		return w.Code
	}
	if got := request(true, ""); got != 404 {
		t.Fatalf("browser without plugin: %d", got)
	}
	installBrowserManifest(t, s.hostPluginDir())
	if got := request(false, ""); got != 403 {
		t.Fatalf("ordinary web client: %d", got)
	}
	if got := request(true, desktopclient.JobInitiatorAgent); got != 403 {
		t.Fatalf("agent: %d", got)
	}
	if got := request(true, ""); got != 400 {
		t.Fatalf("local desktop must reach the websocket upgrade: %d", got)
	}
	view := s.hostToolsView()
	found := false
	for _, plugin := range view.Plugins {
		if plugin.Name == "camoucat" && plugin.Supported && plugin.Enabled && plugin.Contributes != nil && plugin.Contributes.HostBrowser == "camoucat" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing local browser page")
	}
	if err := s.setHostPluginOn("camoucat", false); err != nil {
		t.Fatal(err)
	}
	if got := request(true, ""); got != 404 {
		t.Fatalf("disabled plugin: %d", got)
	}
}

func TestHostBrowserDisableDuringAdmission(t *testing.T) {
	s := testServer(t)
	installBrowserManifest(t, s.hostPluginDir())
	canceled := false
	s.localBrowser = &localBrowser{cancel: func() { canceled = true }}
	bridge := workspaceControlBridge{owner: s}
	// Another request is checking the manifest and establishing the socket.
	s.hostPagesMu.Lock()
	w := httptest.NewRecorder()
	bridge.handleExtensions(w, httptest.NewRequest("POST", "/extensions", strings.NewReader(`{"action":"disable","name":"camoucat"}`)))
	s.hostPagesMu.Unlock()
	if w.Code != http.StatusConflict || canceled {
		t.Fatal("extension control raced with plugin admission", w.Code)
	}
	r := trustedPluginRequest(s, "POST", s.origin+"/api/host-tools", `{"plugin":"camoucat","on":false}`)
	r.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
	r.Header.Set("Origin", s.origin)
	w = httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	if w.Code != 200 || !canceled {
		t.Fatal("disabled plugin still running", w.Code)
	}
}

func TestNativeFilePickerAuthenticatesLocalBrowser(t *testing.T) {
	s := testServer(t)
	s.localBrowser = &localBrowser{}
	handler := s.handler()
	serveFileController(t, s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/input/files/browser/") {
			if s.browserFiles(r) == nil {
				http.Error(w, "untrusted", 403)
				return
			}
			jsonReply(w, map[string]bool{"ok": true})
			return
		}
		handler.ServeHTTP(w, r)
	}))
	path := filepath.Join(t.TempDir(), "picked.txt")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := desktopclient.UploadHostFiles(s.configPath, "browser", testBrowserFileID, []string{path}); err != nil {
		t.Fatal(err)
	}
}
