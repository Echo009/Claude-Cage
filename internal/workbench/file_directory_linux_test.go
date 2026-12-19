package workbench

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/lima-vm/sshocker/pkg/reversesshfs"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

// Exercise the actual workbench protocol against a temporary Linux guest home.
// The optional FUSE test uses the production reverse SFTP stream, no network.
type directoryHarness struct {
	t      *testing.T
	server *Server
	guest  *localGuest
	roots  directoryRoots
}

func newDirectoryHarness(t *testing.T) *directoryHarness {
	t.Helper()
	for _, name := range []string{"/usr/bin/python3", "/usr/bin/timeout"} {
		if _, err := os.Stat(name); err != nil {
			t.Skip(name + " is unavailable")
		}
	}
	s := &Server{ready: true, fileContext: t.Context(), fileGeneration: randomToken()}
	return &directoryHarness{t, s, newLocalGuest(t), directoryRoots{key: s.fileGeneration, host: map[string]desktopclient.ProjectFiles{}, generations: map[string]string{}}}
}

func (h *directoryHarness) request(in fileDirectoryRequest, want int) []byte {
	h.t.Helper()
	if !in.valid(false) {
		h.t.Fatalf("invalid %s request", in.Action)
	}
	w := httptest.NewRecorder()
	h.server.serveDirectory(w, httptest.NewRequest("POST", "/api/file-directory", nil), in, h.roots, h.guest, true, false)
	if w.Code != want {
		h.t.Fatalf("%s: HTTP %d, want %d: %s", in.Action, w.Code, want, w.Body)
	}
	return w.Body.Bytes()
}

func (h *directoryHarness) list(dir string) directoryListing {
	h.t.Helper()
	var page directoryListing
	if err := json.Unmarshal(h.request(fileDirectoryRequest{Action: "list", Directory: []byte(dir)}, 200), &page); err != nil {
		h.t.Fatal(err)
	}
	if page.Readonly || page.Directory.Path != dir {
		h.t.Fatalf("wrong directory or access: %+v", page.Directory)
	}
	return page
}

func (h *directoryHarness) copy(source, dest directoryItem) string {
	h.t.Helper()
	var result guestDirectoryReply
	body := h.request(fileDirectoryRequest{Action: "copy", Source: source.ID, SourceMount: source.Mount, SourceVersion: source.Version,
		Directory: dest.ID, Mount: dest.Mount, DirectoryVersion: dest.Version}, 200)
	if err := json.Unmarshal(body, &result); err != nil {
		h.t.Fatal(err)
	}
	return string(result.Created)
}

func TestFileDirectoryLinuxGuest(t *testing.T) {
	h := newDirectoryHarness(t)
	home := h.guest.home
	if err := os.WriteFile(filepath.Join(home, "demo.txt"), []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	page := h.list(home)
	if len(page.Entries) != 1 || page.Entries[0].HostPath != "" || page.Directory.HostPath != "" {
		t.Fatal("private guest file acquired a host path")
	}
	if created := h.copy(page.Entries[0], page.Directory); created != filepath.Join(home, "demo (2).txt") {
		t.Fatalf("wrong copy %q", created)
	}
	entry := page.Entries[0]
	rename := fileDirectoryRequest{Action: "rename", Source: entry.ID, SourceVersion: entry.Version, Name: "demo (2).txt"}
	h.request(rename, 409)
	rename.Name = "new name"
	h.request(rename, 200)
	h.request(rename, 412)
	if b, err := os.ReadFile(filepath.Join(home, "new name")); err != nil || string(b) != "demo" {
		t.Fatal("rename failed")
	}
}

func TestFileDirectorySSHFS(t *testing.T) {
	if os.Getenv("CAGE_TEST_SSHFS") != "1" {
		t.Skip("opt in on a disposable Linux host with SSHFS and FUSE")
	}
	if os.Geteuid() == 0 {
		t.Fatal("run the guest test as a regular user")
	}
	for _, cached := range []bool{false, true} {
		t.Run("cache="+strconv.FormatBool(cached), func(t *testing.T) {
			h := newDirectoryHarness(t)
			host, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			mount := t.TempDir()
			const name = "notes 中文.txt"
			if err := os.WriteFile(filepath.Join(host, name), []byte("file"), 0600); err != nil {
				t.Fatal(err)
			}
			owner := &reversesshfs.Owner{UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
			cmd := exec.CommandContext(t.Context(), "sshfs", ":"+host, mount, "-o", projectShareOptions(owner, cached))
			cmd.Stderr = os.Stderr
			share, err := startProjectTransport(cmd, host, owner)
			if err != nil {
				t.Fatal(err)
			}
			defer share.close()
			defer exec.Command("fusermount3", "-uz", mount).Run()
			deadline := time.After(12 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(mount, name)); err == nil {
					break
				}
				select {
				case <-time.After(30 * time.Millisecond):
				case <-share.done:
					t.Fatal("SSHFS exited", cmd.ProcessState)
				case <-deadline:
					t.Fatal("mount timed out")
				}
			}
			h.server.projectShares = map[string]*projectShare{host: share}
			h.roots.Projects = []string{mount}
			h.roots.generations[mount] = share.generation
			h.roots.host[mount] = desktopclient.ProjectFiles{Host: host, Guest: mount, Entries: &share.entries}
			page := h.list(mount)
			if len(page.Entries) != 1 || page.Directory.HostPath != host || page.Entries[0].HostPath != filepath.Join(host, name) {
				t.Fatal("shared mapping failed")
			}
			file, dir := page.Entries[0], page.Directory
			h.request(fileDirectoryRequest{Action: "mkdir", Directory: dir.ID, DirectoryVersion: dir.Version, Mount: mount, Name: "folder.v1"}, 200)
			dest := h.list(filepath.Join(mount, "folder.v1")).Directory
			if created := h.copy(file, dest); created != filepath.Join(mount, "folder.v1", name) {
				t.Fatal("wrong destination")
			}
			if b, err := os.ReadFile(filepath.Join(host, "folder.v1", name)); err != nil || string(b) != "file" {
				t.Fatal("host content mismatch", err)
			}
			if created := h.copy(file, dir); created != filepath.Join(mount, "notes 中文 (2).txt") {
				t.Fatal("did not resolve name collision")
			}
			private := h.list(h.guest.home)
			h.copy(file, private.Directory)
			if b, err := os.ReadFile(filepath.Join(h.guest.home, name)); err != nil || string(b) != "file" {
				t.Fatal("guest content mismatch", err)
			}
			h.copy(h.list(h.guest.home).Entries[0], dir)
			// The shared-mount cache must not hide new names committed by
			// the host. Treat the directory row as a paste destination too.
			find := func(name string) directoryItem {
				t.Helper()
				for _, row := range h.list(mount).Entries {
					if row.Name == name && row.HostPath == filepath.Join(host, name) {
						return row
					}
				}
				t.Fatalf("missing committed entry %q", name)
				return directoryItem{}
			}
			find("notes 中文 (3).txt")
			folder := find("folder.v1")
			if created := h.copy(folder, dir); created != filepath.Join(mount, "folder.v1 (2)") {
				t.Fatal("folder not published")
			}
			if b, err := os.ReadFile(filepath.Join(host, "folder.v1 (2)", name)); err != nil || string(b) != "file" {
				t.Fatal("missing copied child", err)
			}
			rename := fileDirectoryRequest{Action: "rename", Source: file.ID, SourceMount: mount, SourceVersion: file.Version, Name: "folder.v1"}
			h.request(rename, 409)
			rename.Name = "updated.txt"
			h.request(rename, 200)
			if b, err := os.ReadFile(filepath.Join(host, rename.Name)); err != nil || string(b) != "file" {
				t.Fatal("exclusive shared rename failed", err)
			}
			find(rename.Name)
			h.request(rename, 412)
		})
	}
}
