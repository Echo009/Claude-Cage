package workbench

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// #1860: Explorer requests DELETE even when no document in the project is open.
func TestWindowsSharedProjectRootCanBeRemovedOrMoved(t *testing.T) {
	for _, operation := range []string{"remove", "move"} {
		t.Run(operation, func(t *testing.T) {
			parent := t.TempDir()
			project := filepath.Join(parent, "demo")
			if err := os.Mkdir(project, 0700); err != nil {
				t.Fatal(err)
			}
			outer, parentShare := startTestProjectShare(t, parent)
			inner, share := startTestProjectShare(t, project)
			if _, err := inner.Stat(project); err != nil {
				t.Fatal(err)
			}
			if !share.entries.Matches(project) {
				t.Fatal("file directory cannot resolve the active share")
			}
			for _, dir := range []string{parent, project} {
				name, err := windows.UTF16PtrFromString(dir)
				if err != nil {
					t.Fatal(err)
				}
				h, err := windows.CreateFile(name, windows.DELETE,
					windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
					nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
				if err != nil {
					t.Fatalf("shared directory %s blocks Explorer DELETE access: %v", dir, err)
				}
				windows.CloseHandle(h)
			}
			note := filepath.Join(project, "note.txt")
			if err := os.WriteFile(note, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if operation == "remove" {
				// CI supplies a second drive. Keep all writes in our own new folder.
				dest, err := os.MkdirTemp(os.Getenv("CAGE_TEST_STORAGE_VOLUME"), "project-copy-*")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.RemoveAll(dest) })
				if err := os.CopyFS(dest, os.DirFS(project)); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(project); err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(filepath.Join(dest, "note.txt")); err != nil || string(data) != "original" {
					t.Fatalf("unshared copy changed: %q, %v", data, err)
				}
			} else {
				moved := filepath.Join(t.TempDir(), "renamed")
				if err := os.Rename(project, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(project, 0700); err != nil {
					t.Fatal(err)
				}
				// An old grant must not follow a rename or adopt a replacement.
				if err := os.WriteFile(note, []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
				if f, err := inner.Open(note); err == nil {
					f.Close()
					t.Fatal("old share still reads a moved or replaced directory")
				}
				if f, err := inner.Create(filepath.Join(project, "unexpected")); err == nil {
					f.Close()
					t.Fatal("old share still writes to a moved or replaced directory")
				}
			}
			if share.entries.Matches(project) || !parentShare.entries.Matches(parent) {
				t.Fatal("file directory did not invalidate just the displaced share")
			}
			select {
			case <-share.done:
			case <-time.After(5 * time.Second):
				t.Fatal("the idle share did not release the displaced directory")
			}
			if operation == "remove" {
				if err := os.Mkdir(project, 0700); err != nil {
					t.Fatalf("deleted directory name still in use: %v", err)
				}
			}
			if _, err := outer.Stat(project); err != nil {
				t.Fatalf("unaffected parent share stopped: %v", err)
			}
		})
	}
}
