package hostbrowser

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowserProfileBinding(t *testing.T) {
	root := t.TempDir()
	native := filepath.Join(root, "user")
	a, b := filepath.Join(root, "private-app-name", "first"), filepath.Join(root, "private-app-name", "second")
	resolve := func(env string) string {
		t.Helper()
		dir, err := profileRoot(env, native)
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir := resolve(a)
	if !strings.HasPrefix(dir, filepath.Join(native, "Camoucat", "Profiles")+string(os.PathSeparator)) || strings.Contains(dir, "private-app-name") {
		t.Fatalf("Firefox expands that path into its child arguments: %q", dir)
	}
	cmd, err := command("browser", dir, t.TempDir(), sampleProxy())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd.Dir, "private-app-name") {
		t.Errorf("exposed working directory %q", cmd.Dir)
	}
	cookie := filepath.Join(dir, "profile", "cookies.sqlite")
	if err = os.WriteFile(cookie, []byte("persist"), 0600); err != nil {
		t.Fatal(err)
	}
	other := resolve(b)
	if other == dir || resolve(a) != dir {
		t.Fatal("lost separation or stable binding")
	}
	if err = os.CopyFS(filepath.Join(root, "copy"), os.DirFS(a)); err != nil {
		t.Fatal(err)
	}
	if _, err = profileRoot(filepath.Join(root, "copy"), native); err == nil {
		t.Fatal("a copied workbench opened the original browser profile")
	}
	if err = os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(other, dir); err != nil {
		t.Fatal(err)
	}
	if _, err = profileRoot(a, native); err == nil {
		t.Fatal("different profile accepted after replacement")
	}
	if err = os.Rename(dir, other); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(dir+".saved", dir); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(resolve(a), "profile", "cookies.sqlite"))
	if err != nil || !bytes.Equal(saved, []byte("persist")) {
		t.Fatal("did not preserve login data")
	}
}
