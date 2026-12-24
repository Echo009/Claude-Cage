//go:build !windows

package workbench

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Exercise the same SSH transport and curl request as desktop-files. The file
// service receives the image name only through the URL, not the Go argument.
func TestDesktopImagePasteReachesBoundInstance(t *testing.T) {
	for _, account := range []string{"", "4295dfac4ad11cb5923ae09f"} {
		t.Run("desktop-"+account, func(t *testing.T) {
			s := testServer(t)
			s.ready = true
			const transfer = "10000000-2222-4333-8444-123456789abc"
			home, err := os.MkdirTemp("/tmp", "paste-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(home) })
			socket := filepath.Join(home, "files.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var calls []string
			uploads := 0
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, r.URL.Path)
				switch r.URL.Path {
				case "/start":
					fmt.Fprintf(w, `{"id":%q}`, transfer)
					return
				case "/upload":
					uploads++
					if uploads == 2 {
						http.Error(w, "window closed", http.StatusConflict)
						return
					}
					if r.URL.Query().Get("name") != "image.png" || r.URL.Query().Get("id") != transfer || !strings.HasPrefix(string(body), "\x89PNG") {
						t.Errorf("invalid desktop image upload: %s", r.URL)
					}
				case "/finish-image", "/cancel":
					if !strings.Contains(string(body), transfer) {
						t.Error("lost original binding")
					}
				default:
					t.Error("unexpected broker request", r.URL)
				}
				fmt.Fprint(w, `{"ok":true}`)
			}))
			_ = server.Listener.Close()
			server.Listener = listener
			server.Start()
			t.Cleanup(server.Close)
			path, err := desktopFileSocket(account)
			if err != nil {
				t.Fatal(err)
			}
			mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/local/bin"}, func(command string) string {
				if !strings.Contains(command, path) {
					return "exit 1"
				}
				command = strings.ReplaceAll(command, "sudo -H -u cage ", "")
				return strings.ReplaceAll(command, path, socket)
			})
			post := func(route, desktop string, want int) {
				t.Helper()
				body := fmt.Sprintf(`{"target":"desktop","desktop":%q}`, desktop)
				if route != "paste/start" {
					body = fmt.Sprintf(`{"target":"desktop","desktop":%q,"transfer":%q,"png":%q}`, desktop, transfer, testPNG(t))
				}
				if w := request(s, "POST", "/api/input/"+route, s.origin, body, true); w.Code != want {
					t.Fatalf("%s: %d %s", route, w.Code, w.Body.String())
				}
			}
			post("paste/start", account, 200)
			other := "5295dfac4ad11cb5923ae09e"
			if account != "" {
				other = ""
			}
			post("image", other, 409)
			post("paste/cancel", other, 409)
			post("image", account, 200)
			post("image", account, 409)
			post("paste/start", account, 200)
			post("paste/cancel", account, 200)
			post("image", account, 409)
			post("paste/start", account, 200)
			post("image", account, 409)
			post("paste/cancel", account, 200)
			post("image", account, 409)
			server.Close()
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(calls, " ") != "/start /upload /finish-image /start /cancel /start /upload /cancel" {
				t.Fatal(calls)
			}
		})
	}
}
