package workbench

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/controlapi"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func TestSSHMigrationHandoff(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3 host plugin support")
	}
	s, local := gatewayFixture(t)
	s.desktopEntry = true
	d := s.remote.Desktop
	original := chooseLocal(t, d, d.Context().ConnectionID)
	remote := initializationWaitServer(t)
	session, cancel := startTestRemoteSession(t, remote, true)
	session.Manifest.Capabilities["ssh_import"] = true
	target := &desktopclient.DesktopTarget{Id: "verified", Mode: "remote", Ctx: session.Context, Cancel: cancel, Session: session}
	d.Mu.Lock()
	d.Pending = target
	d.Mu.Unlock()
	const helper = `import json,sys
from pathlib import Path
data=json.load(sys.stdin.buffer)
if sys.argv[1]=="prepare":
    assert data["id"]=="selected"
    result={"summary":{"label":"Selected","browser":True},"transfer":{"package":"private-data","password":"private-key"}}
else:
    assert sys.argv[1]=="receive" and data=={"package":"private-data","password":"private-key"}
    Path("received").touch(exist_ok=False)
    result={"cookies":"restored","desktop":"missing","code":"missing"}
print(json.dumps(result))
`
	for _, server := range []*Server{s, remote} {
		dir := server.hostPluginDir()
		writeRemoteTestPlugin(t, dir, "environment-import", "1.0.0", "host", []string{"files", "commands"}, nil, "")
		if err := os.WriteFile(filepath.Join(dir, "environment-import", "transfer.py"), []byte(helper), 0600); err != nil {
			t.Fatal(err)
		}
	}
	window := launchWindowSession(t, s, `{"token":"`+s.token+`","trusted_view":true}`)
	call := func(method, path, connection, body, initiator string, expected int) string {
		t.Helper()
		r := httptest.NewRequest(method, s.origin+"/api/client/"+path, strings.NewReader(body))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(desktopclient.ConnectionHeader, connection)
		r.Header.Set(desktopclient.JobInitiatorHeader, initiator)
		for _, c := range window {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		text := w.Body.String()
		if strings.Contains(text, "private-") {
			t.Fatal("transfer escaped to the page")
		}
		if w.Code != expected {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, text)
		}
		return text
	}
	body, _ := json.Marshal(desktopclient.SwitchRequest{ConnectionID: original, CandidateID: target.Id, LocalAction: "keep", Migration: &desktopclient.MigrationSelection{ID: "selected"}})
	call("POST", "commit", original, string(body), "agent", 403)
	call("POST", "commit", original, string(body), "", 200)
	if local.suspended.Load() != 1 || !d.Context().MigrationPending {
		t.Fatal("source was not locked or handoff lost")
	}
	if got := call("GET", "migration", target.Id, "", "", 200); !strings.Contains(got, "Selected") {
		t.Fatal("no summary")
	}
	call("POST", "migration", original, "{}", "", 409)
	call("POST", "migration", target.Id, "{}", "agent", 403)
	remote.mu.Lock()
	remote.networkPaused = true
	remote.mu.Unlock()
	call("POST", "migration", target.Id, "{}", "", 409)
	marker := filepath.Join(remote.hostPluginDir(), "environment-import", "received")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("delivered before confirmation or while offline")
	}
	remote.mu.Lock()
	remote.networkPaused = false
	remote.mu.Unlock()
	if got := call("POST", "migration", target.Id, "{}", "", 200); !strings.Contains(got, "restored") {
		t.Fatal("missing result")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	call("POST", "migration", target.Id, "{}", "", 409)
	if d.Context().MigrationPending {
		t.Fatal("retained completed transfer")
	}
	if w := request(remote, "GET", controlapi.SSHImportPath, "", "", true); w.Code != 403 {
		t.Fatal("plain session admitted")
	}
}
