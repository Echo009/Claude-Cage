package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lima-vm/sshocker/pkg/reversesshfs"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

func TestFileDirectoryWindowOnly(t *testing.T) {
	s := testServer(t)
	for _, tc := range []struct {
		view, initiator, route string
		code                   int
	}{
		{"", "", "", 403}, {"desktop", "agent", "", 403}, {"remote-desktop", "agent", "", 403},
		{"remote-desktop", "", "/host", 403}, {"desktop", "setup", "", 403},
		{"desktop", "", "", 503}, {"remote-desktop", "", "", 503},
	} {
		req := httptest.NewRequest("POST", s.origin+"/api/file-directory"+tc.route, strings.NewReader(`{"action":"list"}`))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(desktopclient.JobInitiatorHeader, tc.initiator)
		req.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
		if tc.view != "" {
			proof := desktopclient.TrustedViewProof(s.token)
			if tc.view == "remote-desktop" {
				proof = desktopclient.RemoteDesktopProof(s.token)
			}
			req.AddCookie(&http.Cookie{Name: s.cookieName() + "-" + tc.view, Value: proof})
		}
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Errorf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
	}
}

type directoryGuest struct {
	Guest
	inputs      [][]byte
	reply       string
	beforeReply func()
}

func (g *directoryGuest) QuickInput(_ context.Context, command string, body []byte, limit int) ([]byte, string, error) {
	g.inputs = append(g.inputs, body)
	if g.beforeReply != nil {
		g.beforeReply()
	}
	return []byte(g.reply), "unused", nil
}

func TestFileDirectoryMappingAndSelection(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err = os.MkdirTemp(root, "project")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a file"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	_, share := startTestProjectShare(t, root)
	const mount = "/d/Project"
	const stamp = "0123456789abcdef0123456789abcdef"
	host := desktopclient.ProjectFiles{Host: root, Guest: mount, Entries: &share.entries}
	roots := directoryRoots{key: randomToken(), host: map[string]desktopclient.ProjectFiles{mount: host}, generations: map[string]string{mount: share.generation}, Projects: []string{mount}, Transfer: "/staging"}
	reply := guestDirectoryReply{
		Directory: []byte(mount), Home: []byte("/home/dev"), Mount: mount, Stamp: stamp,
		Roots: [][]byte{[]byte(mount), []byte("/untrusted")},
		Entries: []guestFile{
			{Name: []byte("a file"), Kind: "file", Stamp: stamp},
			{Name: []byte("missing"), Kind: "file", Stamp: stamp},
			{Name: []byte("link"), Kind: "link"},
			{Name: []byte{0xfe}, Kind: "file", Stamp: stamp},
		},
	}
	listing, err := roots.listing(reply, true)
	if err != nil {
		t.Fatal(err)
	}
	a := listing.Entries[0]
	if len(listing.Roots) != 3 || a.Path != mount+"/a file" || a.HostPath != filepath.Join(root, "a file") || !listing.Entries[3].Raw {
		t.Fatalf("unexpected mapping: %#v", listing)
	}
	for _, item := range listing.Entries[1:] {
		if item.HostPath != "" {
			t.Fatal("unverified path acquired mapping")
		}
	}
	remote, err := roots.listing(reply, false)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(remote)
	if bytes.Contains(data, []byte("host_path")) || bytes.Contains(data, []byte(root)) {
		t.Fatal("host path in remote payload")
	}
	check := fileDirectoryRequest{Action: "check", Source: a.ID, SourceMount: a.Mount, SourceVersion: a.Version}
	body, _ := roots.guestInput(check, "", stamp)
	if bytes.Contains(body, []byte(root)) || bytes.Contains(body, []byte(a.Version)) || bytes.Contains(body, []byte(roots.key)) {
		t.Fatal("local metadata in guest stdin")
	}
	if _, _, ok := roots.verify(a.Path, mount, a.Version); !ok {
		t.Fatal("current selection rejected")
	}
	if _, _, ok := roots.verify(a.Path+"2", mount, a.Version); ok {
		t.Fatal("changed path accepted")
	}
	old := roots.version(a.Path, mount, stamp, host.Lookup(a.Path).Version, time.Now().Unix()-1)
	if _, _, ok := roots.verify(a.Path, mount, old); ok {
		t.Fatal("expired selection accepted")
	}
	roots.generations[mount] = "replacement"
	if _, _, ok := roots.verify(a.Path, mount, a.Version); ok {
		t.Fatal("replacement grant accepted")
	}
	roots.generations[mount] = share.generation
	s := &Server{ready: true, fileGeneration: roots.key, fileContext: t.Context(), projectShares: map[string]*projectShare{root: share}}
	guest := &directoryGuest{reply: `{"ok":true}`}
	act := func(in fileDirectoryRequest, host bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.serveDirectory(w, httptest.NewRequest("POST", "/", nil), in, roots, guest, true, host)
		return w
	}
	if w := act(check, true); w.Code != 200 {
		t.Fatalf("check: %d %s", w.Code, w.Body.String())
	}
	rename := check
	rename.Action, rename.Name = "rename", "renamed"
	guest.reply = `{"error":"denied"}`
	if w := act(rename, false); w.Code != 403 {
		t.Fatalf("guest denied: %d", w.Code)
	}
	guest.reply = `{"ok":true}`
	if w := act(rename, false); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if b, err := os.ReadFile(filepath.Join(root, "renamed")); err != nil || string(b) != "keep" {
		t.Fatal("missing renamed file")
	}
	if w := act(check, true); w.Code != 412 || len(guest.inputs) != 3 {
		t.Fatal("stale action reached guest")
	}
	data, _ = json.Marshal(reply)
	guest.reply = string(data)
	guest.beforeReply = func() {
		if err := os.Rename(root, root+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if w := act(fileDirectoryRequest{Action: "list"}, false); w.Code != 412 || strings.Contains(w.Body.String(), "host_path") {
		t.Fatalf("root replaced while reading: %d", w.Code)
	}
	reply.Entries[0].Name = []byte("../outside")
	if _, err = roots.listing(reply, true); err == nil {
		t.Fatal("malformed name accepted")
	}
}

func TestFileDirectoryRejectsAmbiguousOperations(t *testing.T) {
	for _, in := range []fileDirectoryRequest{
		{Action: "list", Directory: []byte("/a/../b")},
		{Action: "list", Sort: "unexpected"},
		{Action: "list", Source: []byte("/tmp/source")},
		{Action: "copy", Directory: []byte("/tmp"), Source: []byte("/")},
		{Action: "rename", Source: []byte("/tmp/name"), Name: "../other", SourceVersion: "x"},
		{Action: "mkdir", Directory: []byte("/tmp"), Name: ".", DirectoryVersion: "x"},
		{Action: "check", Source: []byte("/project-other/entry"), SourceVersion: "x", SourceMount: "/project"},
		{Action: "reveal", Source: []byte("/tmp/source"), SourceVersion: "x"},
	} {
		if in.valid(false) {
			t.Errorf("accepted %#v", in)
		}
	}
}

func TestFileDirectoryTransferLifetime(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "Downloads"), 0700); err != nil {
		t.Fatal(err)
	}
	staging := captureDirectoryTransfer(dir)
	if staging.version == "" {
		t.Fatal("no initial transfer identity")
	}
	mount := "/staging/Downloads"
	prepare := func(stale bool) *reversesshfs.CloudShare {
		roots := directoryRoots{staging: staging, Transfer: "/staging", host: map[string]desktopclient.ProjectFiles{}}
		defer roots.close()
		if !roots.prepare("") || roots.transfer != nil {
			t.Fatal("guest-only lookup opened a host directory")
		}
		if stale {
			roots.staging.version = "another directory"
		}
		if roots.prepare(mount) == stale || roots.transfer == nil {
			t.Fatal("wrong transfer identity or missing handle")
		}
		if !stale {
			first := roots.transfer
			if !roots.prepare(mount) || roots.transfer != first {
				t.Fatal("opened the same transfer twice")
			}
			file := roots.host[mount].Lookup(mount)
			if file.Path != filepath.Join(dir, "Downloads") || !file.Readonly {
				t.Fatal("staging location not anchored and read-only")
			}
		}
		return roots.transfer
	}
	for _, stale := range []bool{false, true, false} {
		if prepare(stale).Entries.Version(".") != "" {
			t.Fatal("transfer root survived the request")
		}
	}
}

func TestFileDirectoryGuestInputAndReadOnlyDestination(t *testing.T) {
	const project = "/example/project"
	const stamp = "0123456789abcdef0123456789abcdef"
	s := &Server{ready: true, fileGeneration: randomToken()}
	roots := directoryRoots{key: s.fileGeneration, Projects: []string{project}, Transfer: "/example/staging",
		generations: map[string]string{project: "first"}, host: map[string]desktopclient.ProjectFiles{project: {Guest: project, Host: project}}}
	body, err := roots.guestInput(fileDirectoryRequest{Action: "list", Workspace: project}, "", "")
	if err != nil || bytes.Contains(body, []byte("/example")) || !bytes.Contains(body, []byte(guestMountKey(project))) {
		t.Fatal("unrelated guest request disclosed a path or lost the mount lookup")
	}
	result, err := roots.listing(guestDirectoryReply{Directory: []byte(project), Home: []byte("/home/dev"), Stamp: stamp, Mount: project, Roots: [][]byte{[]byte(project)}}, true)
	if err != nil || !result.Readonly {
		t.Fatal("unmapped host not read-only")
	}
	w := httptest.NewRecorder()
	in := fileDirectoryRequest{Action: "mkdir", Directory: result.Directory.ID, DirectoryVersion: result.Directory.Version, Mount: project, Name: "folder"}
	s.serveDirectory(w, httptest.NewRequest("POST", "/", nil), in, roots, nil, true, false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("unmapped root accepted a write: %d", w.Code)
	}
}

func TestFileDirectoryRequestBoundToEnvironmentAndBothMounts(t *testing.T) {
	const client = "/run/client-projects/0123456789abcdef0123456789abcdef"
	for _, revoke := range []string{"environment", "source", "destination"} {
		t.Run(revoke, func(t *testing.T) {
			env, reset := context.WithCancel(t.Context())
			source, closeSource := context.WithCancel(t.Context())
			dest, closeDest := context.WithCancel(t.Context())
			defer reset()
			defer closeSource()
			defer closeDest()
			s := &Server{ready: true, fileContext: env, fileCancel: reset, fileGeneration: "session",
				projectShares: map[string]*projectShare{"project": {ctx: source, generation: "source"}},
				clientMounts:  map[string]*guestClientMount{client: {ctx: dest, generation: "dest", ready: true}}}
			roots := directoryRoots{key: "session", host: map[string]desktopclient.ProjectFiles{"/source": {Host: "project"}}, generations: map[string]string{"/source": "source", client: "dest"}}
			in := fileDirectoryRequest{Action: "copy", SourceMount: "/source", Mount: client}
			ctx, finish, ok := s.directoryContext(t.Context(), roots, in)
			if !ok {
				t.Fatal("live request rejected")
			}
			defer finish()
			switch revoke {
			case "environment":
				s.mu.Lock()
				s.markNotReadyLocked()
				s.mu.Unlock()
			case "source":
				closeSource()
			case "destination":
				closeDest()
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("request outlived authority")
			}
			if _, stop, ok := s.directoryContext(t.Context(), roots, in); ok {
				stop()
				t.Fatal("stale operation admitted")
			}
		})
	}
}

func TestFileDirectorySurvivesHealthChecks(t *testing.T) {
	s := &Server{}
	defer s.markNotReadyLocked()
	guest := guestCredentials{Token: "one"}
	transfer := directoryTransfer{host: "/staging", version: "a"}
	s.markReadyLocked(guest, transfer)
	ctx, key := s.fileContext, s.fileGeneration

	guest.DisplayScale = 2
	s.markReadyLocked(guest, transfer)
	if ctx.Err() != nil || s.fileGeneration != key || s.credentials != guest {
		t.Fatal("reattaching to the running environment invalidated a file selection")
	}
	transfer.version = "b"
	s.markReadyLocked(guest, transfer)
	if ctx.Err() == nil || s.fileGeneration == key {
		t.Fatal("replacement transfer root retained its old authority")
	}
	ctx, key = s.fileContext, s.fileGeneration
	guest.Token = "two"
	s.markReadyLocked(guest, transfer)
	if ctx.Err() == nil || s.fileGeneration == key {
		t.Fatal("replacement guest retained old file selections")
	}
}

// Exercise the real router as well as the workbench handler. A desktop
// gateway authenticates to the upstream service on the caller's behalf.
func TestFileDirectoryGatewayRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/file-directory" || r.Method != "POST" {
			t.Errorf("private request forwarded to server: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	s := testServer(t)
	s.desktopEntry = true
	s.remote = desktopclient.NewDesktopGateway(s.profile, &gatewayLocalFixture{endpoint: upstream})
	t.Cleanup(s.remote.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session := &remotehost.Session{Origin: upstream.URL, Context: ctx, Transport: upstream.Client().Transport,
		Manifest: remotehost.PublicManifest{Capabilities: map[string]bool{"client_project_share": true, "file_directory": true}}}
	s.remote.Desktop.Active = &desktopclient.DesktopTarget{Id: "test", Mode: "remote", Ctx: ctx, Cancel: cancel, Session: session}
	s.remote.Desktop.Generation = "test"
	window := launchWindowSession(t, s, `{"token":"`+s.token+`","trusted_view":true}`)
	browser := launchWindowSession(t, s, `{"token":"`+s.token+`"}`)
	check := func(method, route, body string, cookies []*http.Cookie, status int) {
		t.Helper()
		req := httptest.NewRequest(method, s.origin+"/api/"+route, strings.NewReader(body))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(desktopclient.ConnectionHeader, "test")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		if w.Code != status {
			t.Errorf("%s %s = %d, want %d: %s", method, route, w.Code, status, w.Body.String())
		}
	}
	const shares = "client/project-shares"
	const files = shares + "/files"
	const list = `{"action":"list","paths":["/run/client-projects/0123456789abcdef0123456789abcdef"]}`
	check("POST", "file-directory", "{}", window, 204)
	check("POST", "file-directory", "{}", browser, 403)
	check("POST", "file-directory/host", "{}", window, 403)
	check("POST", files, list, window, 200)
	check("POST", files, list, browser, 403)
	check("GET", shares, "", window, 200)
	check("POST", shares, "{}", window, 403)
	check("DELETE", shares+"/unknown", "", window, 404)
}
