//go:build linux || darwin || windows

package reversesshfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectEntriesStayWithExport(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "project")
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("notes", "source")
	write("other", "keep")
	share, err := OpenCloudShare(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer share.Close()
	entries := &share.Entries
	version := entries.Version("notes")
	if !entries.Matches(root) || version == "" || entries.Version(".") == "" {
		t.Fatal("live grant missing")
	}
	if err := os.Symlink("notes", filepath.Join(root, "link")); err == nil && entries.Version("link") != "" {
		t.Fatal("accepted symlink")
	}
	for _, rel := range []string{"", "/", "../notes", "a/../notes", "notes/", "a\\b", "\x00", "unavailable"} {
		if entries.Version(rel) != "" {
			t.Fatalf("accepted %q", rel)
		}
	}
	for _, name := range []string{"", "..", "/other", "a/b", "."} {
		if entries.Rename("notes", name, version) == nil {
			t.Fatalf("renamed to %q", name)
		}
	}
	if err := entries.Rename("notes", "other", version); !errors.Is(err, os.ErrExist) {
		t.Fatalf("clobber: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "other")); string(b) != "keep" {
		t.Fatal("target overwritten")
	}
	if err := os.Rename(filepath.Join(root, "notes"), filepath.Join(root, "previous")); err != nil {
		t.Fatal(err)
	}
	write("notes", "changed")
	if entries.Rename("notes", "new", version) == nil {
		t.Fatal("stale selection")
	}
	if err := entries.Rename("notes", "new", entries.Version("notes")); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenCloudShare(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if ro.Entries.Rename("new", "other2", ro.Entries.Version("new")) == nil {
		t.Fatal("read-only grant")
	}
	ro.Close()
	if err := os.Rename(root, root+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if entries.Matches(root) {
		t.Fatal("accepted replacement root")
	}
	share.Close()
	if entries.Version("new") != "" {
		t.Fatal("revoked grant")
	}
}

func TestProjectEntriesRequireOriginalCreation(t *testing.T) {
	root := t.TempDir()
	share, client := cloudClient(t, root, false)
	entries := &share.Entries
	const name = ".cage-pending.part"
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := entries.ExpectCreation(name)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Match(entries.Version(name)) != nil {
		t.Fatal("pre-existing name accepted")
	}
	if err := client.Remove("/" + name); err != nil {
		t.Fatal(err)
	}
	create := func() {
		f, err := client.OpenFile("/"+name, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	create()
	if c.Match(entries.Version(name)) == nil {
		t.Fatal("exclusive create not recorded")
	}
	if err := client.Rename("/"+name, "/moved"); err != nil {
		t.Fatal(err)
	}
	create()
	if c.Match(entries.Version(name)) != nil {
		t.Fatal("intervening delete and re-create accepted")
	}
	c.Close()
	second, err := entries.ExpectCreation("folder")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := client.Mkdir("/folder"); err != nil {
		t.Fatal(err)
	}
	if second.Match(entries.Version("folder")) == nil {
		t.Fatal("mkdir not recorded")
	}
	if err := client.Rename("/folder", "/other"); err != nil {
		t.Fatal(err)
	}
	if err := client.Mkdir("/folder"); err != nil {
		t.Fatal(err)
	}
	if second.Match(entries.Version("folder")) != nil {
		t.Fatal("replacement folder accepted")
	}
}

func TestProjectEntriesKeepGuardAndSerializeRename(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client, _, h := serveRooted(t, root, false)
	var entries ProjectEntries
	entries.set(h)
	if err := os.WriteFile(filepath.Join(root, "source"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	checked, release := make(chan struct{}), make(chan struct{})
	prev := Guard
	t.Cleanup(func() { Guard = prev })
	Guard = func(dir, rel string, entry bool) bool {
		if dir != root || !entry {
			return false
		}
		switch rel {
		case "protected":
			return false
		case "target":
			close(checked)
			<-release
		}
		return true
	}
	version := entries.Version("source")
	if entries.Rename("source", "protected", version) == nil {
		t.Fatal("ignored Guard")
	}
	done := make(chan error, 1)
	go func() { done <- entries.Rename("source", "target", version) }()
	select {
	case <-checked:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("target was not checked")
	}
	if h.entries.TryLock() {
		h.entries.Unlock()
		t.Error("SFTP namespace unprotected during Guard")
	}
	other := make(chan error, 1)
	go func() { other <- client.Rename(filepath.Join(root, "source"), filepath.Join(root, "other")) }()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-other; err == nil {
		t.Fatal("moved a stale source twice")
	}
	if data, err := os.ReadFile(filepath.Join(root, "target")); err != nil || string(data) != "original" {
		t.Fatal("lost source")
	}
}
