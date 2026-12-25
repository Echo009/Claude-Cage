package hostbrowser

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestCanceledSelectionCannotReachNextChooser(t *testing.T) {
	var f Files
	dir, err := f.init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	old := f.begin(true)
	if err := f.Stage(old, "a.txt", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	defer w.Close()
	defer r.Close()
	result := make(chan error, 1)
	go func() { result <- f.Stage(old, "b.txt", r) }()
	if _, err := io.WriteString(w, "second"); err != nil {
		t.Fatal(err)
	}
	f.end(old, false)
	current := f.begin(false)
	w.Close()
	if err := <-result; err == nil {
		t.Fatal("accepted a stale selection")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("partial selection survived", entries, err)
	}
	if err := f.Stage(current, "a.txt", strings.NewReader("new")); err != nil {
		t.Fatal(err)
	}
	if err := f.Stage(current, "b.txt", strings.NewReader("extra")); err == nil {
		t.Fatal("single chooser accepted more files")
	}
	chosen := f.end(current, true)
	if len(chosen) != 1 {
		t.Fatalf("wrong set %v", chosen)
	}
	if data, err := os.ReadFile(chosen[0]); err != nil || string(data) != "new" {
		t.Fatal("wrong file reached the page")
	}
}
