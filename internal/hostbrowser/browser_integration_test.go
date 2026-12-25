package hostbrowser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/gorilla/websocket"
)

// Supply a complete upstream ZIP for an offline test, or point
// CAMOUCAT_TEST_CACHE at a disposable directory for a real installation.
// All test sites are local fixtures, including when a proxy disappears.
func localEngine(t *testing.T) string {
	t.Helper()
	path := os.Getenv("CAMOUCAT_TEST_ARCHIVE")
	if dir := os.Getenv("CAMOUCAT_TEST_CACHE"); path == "" && dir != "" {
		binary, err := ensureEngine(t.Context(), dir, func(int64, int64) {})
		if err != nil {
			t.Fatal(err)
		}
		return binary
	}
	if path == "" {
		t.Skip("set CAMOUCAT_TEST_ARCHIVE to a verified upstream ZIP for this platform")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	r := releases[runtime.GOOS+"/"+runtime.GOARCH]
	start := time.Now()
	binary, err := r.install(context.Background(), t.TempDir(), &http.Client{Transport: &rangeServer{t: t, reader: f, size: info.Size()}}, func(n, total int64) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("installed %.1f MiB from pinned ranges in %v", float64(r.downloadSize())/(1<<20), time.Since(start))
	return binary
}

func openTestBrowser(t *testing.T, binary, root string, proxy cage.BrowserProxy) (*websocket.Conn, *Files, func()) {
	t.Helper()
	files := new(Files)
	closed := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(closed)
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.Close()
		in := readInput(ctx, ws, cancel)
		err = browse(ctx, ws, in, binary, root, proxy, files)
		if err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	}))
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		cancel()
		_ = conn.Close()
		select {
		case <-closed:
		case <-time.After(8 * time.Second):
			t.Error("did not shut down browser")
		}
		srv.Close()
	})
	t.Cleanup(stop)
	_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	if err = conn.WriteJSON(map[string]any{"type": "view", "width": 880, "height": 680, "visible": true}); err != nil {
		t.Fatal(err)
	}
	return conn, files, stop
}

func TestLocalBrowser(t *testing.T) {
	binary := localEngine(t)
	root := t.TempDir()
	proxy := sampleProxy()
	proxy.Language = "de-DE"
	proxy.Timezone = "Europe/Berlin"
	var direct atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { direct.Add(1) }))
	defer local.Close()
	cookies := make(chan string, 4)
	facts := make(chan []string, 10)
	typed := make(chan string, 4)
	tunnels := make(chan bool, 10)
	intercepted := make(chan bool, 10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("proxy:"+proxy.Token)) {
			w.Header().Set("Proxy-Authenticate", `Basic realm="proxy"`)
			w.WriteHeader(407)
			return
		}
		if req.Method == "CONNECT" && req.Host == "asset.invalid:443" {
			tunnels <- true
			w.WriteHeader(403)
			return
		}
		if strings.HasPrefix(req.URL.String(), local.URL+"/") {
			intercepted <- true
			w.WriteHeader(403)
			return
		}
		if req.Host != "demo.invalid" {
			w.WriteHeader(403)
			return
		}
		params := req.URL.Query()
		switch req.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			cookies <- req.Header.Get("Cookie")
			http.SetCookie(w, &http.Cookie{Name: "test", Value: "saved", Path: "/", MaxAge: 300})
			fmt.Fprintf(w, `<!DOCTYPE html><meta charset="utf-8"><title>Local demo</title><style>body{margin:0}input{width:400px;height:80px}</style>
<input onkeydown="if(event.key=='Enter'){this.select();fetch('/typed?v='+encodeURIComponent(this.value))}">
<script>fetch('/facts?v='+encodeURIComponent([navigator.language,navigator.languages.toString(),Intl.DateTimeFormat().resolvedOptions().timeZone,Intl.DateTimeFormat().resolvedOptions().locale,typeof RTCPeerConnection,!!navigator.geolocation].join('|')));</script>
<img src="%s/denied"><img src="https://asset.invalid/pixel">`, local.URL)
		case "/facts":
			facts <- []string{params.Get("v"), req.Header.Get("Accept-Language"), req.Header.Get("Cookie")}
		case "/typed":
			typed <- params.Get("v")
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	proxy.Port = upstream.Listener.Addr().(*net.TCPAddr).Port
	for launch := 0; launch < 2; launch++ {
		start := time.Now()
		conn, _, stop := openTestBrowser(t, binary, root, proxy)
		send := func(v string) {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(v)); err != nil {
				t.Fatal(err)
			}
		}
		ready, frame, title := false, false, false
		for !frame || !title {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if kind == websocket.BinaryMessage {
				cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
				if err != nil || cfg.Width != 880 || cfg.Height != 680 {
					t.Fatalf("unexpected JPEG %v %v", cfg, err)
				}
				if !frame {
					t.Logf("launch %d: first frame after %s", launch+1, time.Since(start))
				}
				frame = true
				send(`{"type":"ack","tab":1}`)
				continue
			}
			if bytes.Contains(data, []byte(proxy.Token)) || bytes.Contains(data, []byte("sessionId")) {
				t.Fatal("control data escaped")
			}
			if !ready && bytes.Contains(data, []byte(`"type":"state"`)) {
				send(`{"type":"navigate","url":"http://demo.invalid/"}`)
				ready = true
			}
			if bytes.Contains(data, []byte("Local demo")) {
				title = true
			}
		}
		if cookie := <-cookies; (launch == 0 && cookie != "") || (launch == 1 && cookie != "test=saved") {
			t.Errorf("launch %d cookie %q", launch, cookie)
		}
		select {
		case f := <-facts:
			t.Log("browser environment", f)
			if !strings.HasPrefix(f[0], "de-DE|de-DE,de|Europe/Berlin|de-DE|undefined|false") || f[1] != "de-DE,de;q=0.5" {
				t.Fatalf("environment %v", f)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("missing origin request via session proxy")
		}
		select {
		case <-tunnels:
		case <-time.After(3 * time.Second):
			t.Error("HTTPS did not use the authenticated proxy")
		}
		select {
		case <-intercepted:
		case <-time.After(2 * time.Second):
			t.Errorf("loopback request missed proxy (direct=%d)", direct.Load())
		}
		send(`{"type":"mousedown","x":22,"y":30,"buttons":1,"clickCount":1}`)
		send(`{"type":"mouseup","x":22,"y":30,"buttons":0,"clickCount":1}`)
		send(`{"type":"text","text":"输入 test"}`)
		send(`{"type":"keydown","key":"Enter","code":"Enter","keyCode":13}`)
		send(`{"type":"keyup","key":"Enter","code":"Enter","keyCode":13}`)
		select {
		case got := <-typed:
			if got != "输入 test" {
				t.Errorf("typed %q", got)
			}
		case <-time.After(3 * time.Second):
			t.Error("input did not arrive")
		}
		_, wait := browserEvents(t, conn)
		_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		send(`{"type":"copy","id":"manual"}`)
		data := wait(`"type":"selection"`)
		var copyResult struct{ ID, Text string }
		if err := json.Unmarshal(data, &copyResult); err != nil || copyResult.ID != "manual" || copyResult.Text != "输入 test" {
			t.Fatal("wrong user selection", err)
		}
		send(`{"type":"cut","id":"manual","text":"输入 test"}`)
		send(`{"type":"copy","id":"after"}`)
		if err := json.Unmarshal(wait(`"type":"selection"`), &copyResult); err != nil || copyResult.ID != "after" || copyResult.Text != "" {
			t.Fatal("selection not cut", err)
		}
		stop()
	}
	if direct.Load() != 0 {
		t.Fatalf("leaked %d loopback requests", direct.Load())
	}
}

// Exercise an actual proxy failure, independent of the gate closing tunnels.
// A loopback origin would be reachable immediately if Firefox retried direct.
func TestLocalBrowserProxyLoss(t *testing.T) {
	binary := localEngine(t)
	var direct, proxied atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct.Add(1); w.WriteHeader(204) }))
	defer trap.Close()
	p := sampleProxy()
	p.Language = "en-US"
	p.Timezone = "Etc/UTC"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == trap.Listener.Addr().String() {
			proxied.Add(1)
			w.WriteHeader(403)
			return
		}
		if r.Host != "test.invalid" || r.URL.Path != "/" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><title>Probe</title>
  <script>let n=0; window.onkeydown=async e=>{
   if(e.key!=="Enter")return;
   n++;
   try{await fetch("%s/test"+n,{mode:"no-cors",cache:"no-store"})}catch{}
   alert("attempt "+n);
  }</script>`, trap.URL)
	}))
	defer proxy.Close()
	p.Port = proxy.Listener.Addr().(*net.TCPAddr).Port
	conn, _, stop := openTestBrowser(t, binary, t.TempDir(), p)
	defer stop()
	send, wait := browserEvents(t, conn)
	wait(`"type":"state"`)
	send(`{"type":"navigate","url":"http://test.invalid/"}`)
	wait(`"title":"Probe"`)
	for attempt := 1; attempt <= 2; attempt++ {
		send(`{"type":"keydown","key":"Enter","code":"Enter","keyCode":13}`)
		send(`{"type":"keyup","key":"Enter","code":"Enter","keyCode":13}`)
		wait(fmt.Sprintf("attempt %d", attempt))
		if attempt == 1 {
			if proxied.Load() == 0 {
				t.Fatal("probe did not reach proxy")
			}
			proxy.Close()
			send(`{"type":"dialog","accept":true}`)
			wait(`"title":"Probe"`)
		}
	}
	if direct.Load() != 0 {
		t.Fatal("browser retried without its proxy")
	}
}

func browserEvents(t *testing.T, conn *websocket.Conn) (func(string), func(string) []byte) {
	t.Helper()
	send := func(text string) {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(want string) []byte {
		t.Helper()
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatal(want, err)
			}
			if kind == websocket.BinaryMessage {
				send(`{"type":"ack","tab":1}`)
				continue
			}
			if bytes.Contains(data, []byte(want)) {
				return data
			}
		}
	}
	return send, wait
}

// The chooser is tied to the exact input, including inside a child frame.
// A web page can neither supply a path nor select files just by opening it.
func TestLocalBrowserFiles(t *testing.T) {
	binary := localEngine(t)
	p := sampleProxy()
	p.Language, p.Timezone = "en-US", "Etc/UTC"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "test.invalid" {
			w.WriteHeader(403)
			return
		}
		if r.URL.Path == "/file" {
			w.Header().Set("Content-Disposition", "attachment; filename=hello.txt")
			fmt.Fprint(w, "saved content")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>File demo</title><style>*{margin:0;border:0}iframe,a{display:block;width:500px;height:100px}</style>
 <iframe srcdoc="<input type=file multiple style='height:80px' onchange='this.files[0].text().then(s=>alert(this.files[0].name+s))'>"></iframe>
 <a href="/file" download="hello.txt">save</a>`)
	}))
	defer proxy.Close()
	p.Port = proxy.Listener.Addr().(*net.TCPAddr).Port
	conn, files, stop := openTestBrowser(t, binary, t.TempDir(), p)
	send, wait := browserEvents(t, conn)
	click := func(y int) {
		send(fmt.Sprintf(`{"type":"mousedown","x":22,"y":%d,"buttons":1,"clickCount":1}`, y))
		send(fmt.Sprintf(`{"type":"mouseup","x":22,"y":%d,"buttons":0,"clickCount":1}`, y))
	}
	wait(`"type":"state"`)
	send(`{"type":"navigate","url":"http://test.invalid/"}`)
	wait(`"title":"File demo"`)
	click(34)
	var state struct {
		Upload *struct {
			ID       string
			Multiple bool
		}
		Downloads []desktopclient.BrowserDownloadInfo
		Tabs      []struct{ Loading bool }
	}
	if err := json.Unmarshal(wait(`"upload":{`), &state); err != nil || state.Upload == nil || !state.Upload.Multiple {
		t.Fatalf("chooser %v %v", state, err)
	}
	id := state.Upload.ID
	if !files.HasUpload(id) || files.HasUpload("random") {
		t.Fatal("chooser missing or not bound to id")
	}
	if err := files.Stage(id, "../escape", strings.NewReader("text")); err == nil {
		t.Fatal("traversal accepted")
	}
	if err := files.Stage(id, "example.txt", strings.NewReader(" contents")); err != nil {
		t.Fatal(err)
	}
	send(fmt.Sprintf(`{"type":"upload","id":%q,"accept":true}`, id))
	wait("example.txt contents")
	if files.HasUpload(id) {
		t.Fatal("already committed chooser still open")
	}
	send(`{"type":"dialog","accept":true}`)
	wait(`"title":"File demo"`)
	click(117)
	data := wait(`"state":"temporary"`)
	if err := json.Unmarshal(data, &state); err != nil || len(state.Downloads) != 1 || state.Downloads[0].Name != "hello.txt" || state.Downloads[0].Path != "" {
		t.Fatalf("download: %s %v", data, err)
	}
	if len(state.Tabs) != 1 || state.Tabs[0].Loading {
		t.Error("a completed download left the tab loading")
	}
	item, ok := files.Download(state.Downloads[0].ID)
	if !ok {
		t.Fatal("missing download")
	}
	file, err := desktopclient.OpenDownloadedFile(item.Path)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	_, err = body.ReadFrom(file)
	file.Close()
	if err != nil || body.String() != "saved content" {
		t.Fatal("wrong download")
	}
	stop()
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatal("session download survived shutdown")
	}
	if _, ok := files.Download(item.ID); ok {
		t.Fatal("closed session still accepting requests")
	}
}
