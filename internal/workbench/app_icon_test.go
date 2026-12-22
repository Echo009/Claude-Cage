package workbench

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func TestAppIconStaysOnDesktopProfileAndKeepsLastGoodIcon(t *testing.T) {
	s := testServer(t)
	s.remote = desktopclient.NewGateway(s.profile)
	s.remote.SetRemote(true)
	t.Cleanup(s.remote.Close)
	desktop := t.TempDir()
	s.appUpdateConfigPath = filepath.Join(desktop, "config.json")
	endpoint := "/api/client/app-icon"
	path := filepath.Join(desktop, desktopclient.AppIconFile)
	type view struct {
		Custom      bool   `json:"custom"`
		PNG         []byte `json:"png"`
		MenuBarIcon bool   `json:"menu_bar_icon"`
		MaxBytes    int    `json:"max_bytes"`
	}
	call := func(method, body string, want int) view {
		t.Helper()
		w := request(s, method, endpoint, s.origin, body, true)
		var v view
		if w.Code != want || (want == 200 && json.Unmarshal(w.Body.Bytes(), &v) != nil) {
			t.Fatalf("%s %s: %d %s", method, body, w.Code, w.Body.String())
		}
		return v
	}

	if got := request(s, "GET", endpoint, "", "", false).Code; got != 401 {
		t.Fatalf("unauthenticated: %d", got)
	}
	if got := request(s, "POST", endpoint, "https://untrusted.example", `{"action":"reset"}`, true).Code; got != 403 {
		t.Fatalf("foreign origin: %d", got)
	}
	if v := call("GET", "", 200); v.Custom || v.MenuBarIcon || v.MaxBytes != desktopclient.AppIconSourceLimit {
		t.Fatalf("defaults: %+v", v)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading a fresh profile wrote a preference: %v", err)
	}

	img := image.NewNRGBA(image.Rect(0, 0, 40, 20))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	var source bytes.Buffer
	if err := png.Encode(&source, img); err != nil {
		t.Fatal(err)
	}
	replace := func(data []byte) string {
		return `{"action":"replace","image":"` + base64.StdEncoding.EncodeToString(data) + `"}`
	}
	saved := call("POST", replace(source.Bytes()), 200)
	config, err := png.DecodeConfig(bytes.NewReader(saved.PNG))
	if !saved.Custom || err != nil || config.Width != 40 || config.Height != 40 {
		t.Fatalf("replaced icon is not a square PNG: %+v %v", config, err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(original, []byte(desktop)) || bytes.Contains(original, []byte(base64.StdEncoding.EncodeToString(source.Bytes()))) {
		t.Fatal("saved preference must hold only the normalized image, not the source file")
	}

	// Rejected files and unknown actions leave the saved icon untouched.
	for _, body := range []string{replace([]byte("not an icon")), replace(source.Bytes()[:20]), `{"action":"remove"}`, `{"action":"replace","image":"%%%"}`} {
		call("POST", body, 400)
		if stored, _ := os.ReadFile(path); !bytes.Equal(stored, original) {
			t.Fatalf("rejected request %.40s replaced the saved icon", body)
		}
	}

	if v := call("POST", `{"action":"menu_bar","enabled":true}`, 200); !v.Custom || !v.MenuBarIcon {
		t.Fatalf("menu bar toggle lost the icon: %+v", v)
	}
	// A restarted shell reads the same profile.
	if v := call("GET", "", 200); !v.Custom || !bytes.Equal(v.PNG, saved.PNG) || !v.MenuBarIcon {
		t.Fatalf("icon did not persist: %+v", v)
	}
	if v := call("POST", `{"action":"reset"}`, 200); v.Custom || v.PNG != nil || !v.MenuBarIcon {
		t.Fatalf("reset must restore the default icon and keep the toggle: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(s.profile, desktopclient.AppIconFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrote into the workload profile: %v", err)
	}
}
