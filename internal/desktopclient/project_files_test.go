package desktopclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
	"github.com/lima-vm/sshocker/pkg/reversesshfs"
	"github.com/pkg/sftp"
)

func TestClientProjectFiles(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef0123456789abcdef"
	const mount = ClientMountRoot + "/" + id
	const target = mount + "/notes.txt"
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	export, err := reversesshfs.OpenCloudShare(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer export.Close()
	serverEnd, clientEnd := net.Pipe()
	go export.Serve(serverEnd)
	defer clientEnd.Close()
	client, err := sftp.NewClientPipe(clientEnd, clientEnd)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var calls atomic.Int32
	var lie, revoke atomic.Bool
	life, cancel := context.WithCancel(t.Context())
	defer cancel()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "POST" || r.URL.Path != "/api/file-directory" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" ||
			bytes.Contains(body, []byte("host_version")) || bytes.Contains(body, []byte(dir)) || bytes.Contains(body, []byte("new name")) {
			t.Errorf("unexpected request to remote")
		}
		var in struct {
			Action           string `json:"action"`
			Source           []byte `json:"source"`
			Directory        []byte `json:"directory"`
			Partial          string `json:"partial"`
			SourceVersion    string `json:"source_version"`
			Name             string `json:"name"`
			DirectoryVersion string `json:"directory_version"`
		}
		if err := json.Unmarshal(body, &in); err != nil {
			t.Error(err)
			return
		}
		if in.Action == "mkdir" {
			if string(in.Directory) != mount || in.Name != "folder" || in.DirectoryVersion != "destination" {
				t.Error("unbound mkdir request")
				return
			}
			if err := os.Mkdir(filepath.Join(dir, "folder"), 0700); os.IsExist(err) {
				http.Error(w, "untrusted message", http.StatusConflict)
				return
			} else if err != nil {
				t.Error(err)
			}
			JSONReply(w, map[string][]byte{"created": []byte(path.Join(mount, "folder"))})
			return
		}
		if string(in.Source) != target || in.SourceVersion != "guest-selection" {
			t.Error("wrong guest selection")
		}
		if revoke.Load() {
			cancel()
		}
		if in.Action == "copy" {
			if string(in.Directory) != mount || !strings.HasPrefix(in.Partial, ".cage-") || filepath.Base(in.Partial) != in.Partial || !strings.HasSuffix(in.Partial, ".part") {
				t.Error("invalid partial")
				return
			}
			// Use the actual authenticated export for the exclusive create.
			f, err := client.OpenFile("/"+in.Partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := f.Write([]byte("copy")); err != nil {
				t.Error(err)
			}
			if err := f.Close(); err != nil {
				t.Error(err)
			}
			saved := path.Join(mount, in.Partial)
			if lie.Load() {
				saved = target
			}
			JSONReply(w, map[string][]byte{"created": []byte(saved)})
			return
		}
		if in.Action != "check" && in.Action != "check_rename" {
			t.Error("unexpected action")
		}
		JSONReply(w, map[string]any{"ok": true, "path": "/not-a-client-path"})
	}))
	defer remote.Close()
	session := &remotehost.Session{Manifest: remotehost.PublicManifest{Capabilities: map[string]bool{"file_directory": true}},
		Context: t.Context(), Origin: remote.URL, Transport: remote.Client().Transport}
	grant := &clientProjectGrant{generation: RandomToken(), ClientProjectShare: ClientProjectShare{ID: id, GuestPath: mount, Path: dir}, session: session, grantContext: life, entries: &export.Entries, ready: true}
	s := &Endpoint{Origin: "http://localhost:12489", Token: RandomToken(), Remote: &Gateway{ClientShares: map[string]*clientProjectGrant{id: grant}}}
	request := func(body projectFileRequest, role string, want int) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", s.Origin+"/api/client/project-shares/files", bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		if role != "" {
			r.AddCookie(&http.Cookie{Name: s.CookieName() + "-desktop", Value: TrustedViewProof(s.Token)})
		}
		r.Header.Set(JobInitiatorHeader, role)
		w := httptest.NewRecorder()
		s.clientProjectFiles(w, r, session)
		if w.Code != want {
			t.Fatalf("%s: %d, expected %d, %s", body.Action, w.Code, want, w.Body.String())
		}
		return w
	}
	list := projectFileRequest{Action: "list", Paths: []string{mount, target, mount + "/../outside", "/other"}}
	request(list, "", 403)
	request(list, JobInitiatorAgent, 403)
	request(list, JobInitiatorSetup, 403)
	request(projectFileRequest{Action: "list", Paths: make([]string, 102)}, JobInitiatorDesktop, 400)
	get := func() map[string]ProjectFile {
		w := request(list, JobInitiatorDesktop, 200)
		var items map[string]ProjectFile
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		return items
	}
	items := get()
	if len(items) != 2 || items[target].Path != filepath.Join(dir, "notes.txt") || items[mount].Path != dir || calls.Load() != 0 {
		t.Fatalf("bad local mapping: %#v", items)
	}
	check := projectFileRequest{Action: "check", Paths: []string{target}, Version: "guest-selection", HostVersion: items[target].Version}
	grant.generation = RandomToken()
	request(check, JobInitiatorDesktop, 412)
	if calls.Load() != 0 {
		t.Fatal("stale selection left the client")
	}
	items = get()
	check.HostVersion = items[target].Version
	if !bytes.Contains(request(check, JobInitiatorDesktop, 200).Body.Bytes(), []byte("notes.txt")) {
		t.Fatal("verified selection missing")
	}
	rename := check
	rename.Action, rename.Name = "rename", "new name"
	copy := projectFileRequest{Action: "copy", Paths: []string{mount}, Version: "destination", HostVersion: items[mount].Version, Source: []byte(target), SourceVersion: "guest-selection", SourceMount: mount}
	mkdir := projectFileRequest{Action: "mkdir", Name: "folder", Paths: []string{mount}, Version: "destination", HostVersion: items[mount].Version}
	grant.Readonly = true
	request(mkdir, JobInitiatorDesktop, 403)
	request(rename, JobInitiatorDesktop, 403)
	request(copy, JobInitiatorDesktop, 403)
	grant.Readonly = false
	request(mkdir, JobInitiatorDesktop, 200)
	if w := request(mkdir, JobInitiatorDesktop, 409); strings.TrimSpace(w.Body.String()) != "已存在同名文件或文件夹" {
		t.Fatal("lost conflict status or reflected server text")
	}
	for _, action := range []string{"mkdir", "rename"} {
		tooLong := mkdir
		tooLong.Action = action
		tooLong.Paths = []string{mount + strings.Repeat("/a", 2000) + "/f"}
		tooLong.Name = strings.Repeat("n", 200)
		request(tooLong, JobInitiatorDesktop, 400)
	}
	lie.Store(true)
	request(copy, JobInitiatorDesktop, 503)
	if b, err := os.ReadFile(filepath.Join(dir, "notes.txt")); err != nil || string(b) != "original" {
		t.Fatal("remote changed final name")
	}
	lie.Store(false)
	request(copy, JobInitiatorDesktop, 200)
	if b, err := os.ReadFile(filepath.Join(dir, "notes (2).txt")); err != nil || string(b) != "copy" {
		t.Fatalf("no copy: %v", err)
	}
	revoke.Store(true)
	request(rename, JobInitiatorDesktop, 412)
	if b, err := os.ReadFile(filepath.Join(dir, "notes.txt")); err != nil || string(b) != "original" {
		t.Fatal("revocation lost")
	}
	if len(get()) != 0 {
		t.Fatal("revoked mapping")
	}
}
