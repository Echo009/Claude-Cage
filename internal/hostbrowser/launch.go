package hostbrowser

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"golang.org/x/text/language"
)

// These Firefox preferences take effect before the first document, including
// on a warm start. Only the session port goes to disk. Authentication travels
// over the inherited pipe and is revoked when the workbench disconnects.
func command(binary, root, scratch string, p cage.BrowserProxy) (*exec.Cmd, error) {
	tag, err := language.Parse(p.Language)
	if p.Port < 1 || p.Port > 65535 || len(p.Token) != 64 || p.Timezone == "" || err != nil {
		return nil, errors.New("browser requires a network and locale")
	}
	lang := tag.String()
	base, script, region := tag.Raw()
	languages, accept := lang, lang
	if lang != base.String() {
		languages += "," + base.String()
		accept += "," + base.String() + ";q=0.5"
	}
	locale := map[string]string{
		"timezone": p.Timezone, "locale:language": base.String(), "locale:all": languages,
		"navigator.language": lang, "headers.Accept-Language": accept,
	}
	if region.String() != "ZZ" {
		locale["locale:region"] = region.String()
	}
	if script.String() != "Zzzz" {
		locale["locale:script"] = script.String()
	}

	prefs := map[string]any{
		"network.proxy.type": 1, "network.proxy.http": "127.0.0.1", "network.proxy.http_port": p.Port,
		"network.proxy.ssl": "127.0.0.1", "network.proxy.ssl_port": p.Port, "network.proxy.share_proxy_settings": true,
		"network.proxy.no_proxies_on": "", "network.proxy.allow_hijacking_localhost": true, "network.proxy.failover_direct": false,
		"network.trr.mode": 5, "network.dns.disablePrefetch": true, "network.dns.disablePrefetchFromHTTPS": true,
		"network.http.speculative-parallel-limit": 0, "network.prefetch-next": false, "network.predictor.enabled": false,
		"network.http.http3.enable": false, "network.http.altsvc.enabled": false,
		"network.captive-portal-service.enabled": false, "network.connectivity-service.enabled": false,
		"media.peerconnection.enabled": false, "geo.enabled": false, "dom.push.enabled": false,
		"network.protocol-handler.external-default": false, "network.protocol-handler.external.mailto": false,
		"intl.locale.requested": lang, "intl.accept_languages": languages,
		"browser.startup.page": 0, "browser.startup.homepage": "about:blank", "browser.startup.firstrunSkipsHomepage": true,
		"browser.sessionstore.resume_from_crash": false, "browser.sessionstore.resume_session_once": false,
		"browser.shell.checkDefaultBrowser": false, "browser.newtabpage.enabled": false,
		"browser.cache.disk.capacity": 65536, "browser.cache.disk.smart_size.enabled": false,
		"dom.ipc.processPrelaunch.enabled": false, "gfx.bundled-fonts.activate": 0,
		"app.update.auto": false, "app.update.background.enabled": false, "extensions.update.enabled": false,
		"datareporting.healthreport.uploadEnabled": false, "toolkit.telemetry.enabled": false,
		"signon.rememberSignons": false, "browser.formfill.enable": false,
	}
	profile := filepath.Join(root, "profile")
	if err = os.MkdirAll(profile, 0700); err != nil {
		return nil, err
	}
	var user strings.Builder
	for key, value := range prefs {
		encoded, _ := json.Marshal(value)
		fmt.Fprintf(&user, "user_pref(%q,%s);\n", key, encoded)
	}
	if err = os.WriteFile(filepath.Join(profile, "user.js"), []byte(user.String()), 0600); err != nil {
		return nil, err
	}
	settings, _ := json.Marshal(locale)
	// Gecko resolves this localized default through its language pack.
	// Setting the same value on both branches drops the user preference,
	// making navigator.languages differ from Accept-Language on Linux.
	// Keep it on the profile's user branch only.
	delete(prefs, "intl.accept_languages")
	preferences, _ := json.Marshal(prefs)
	cmd := exec.Command(binary, "-no-remote", "-headless", "-profile", "profile", "-juggler-pipe", "about:blank")
	cmd.Dir = root
	cmd.Env = []string{"HOME=" + scratch, "TMPDIR=" + scratch + string(os.PathSeparator), "TZ=" + p.Timezone,
		"CAMOU_CONFIG_1=" + string(settings), "CAMOU_PREFS_1=" + string(preferences), "MOZ_CRASHREPORTER_DISABLE=1"}
	if runtime.GOOS == "windows" {
		win := os.Getenv("SystemRoot")
		cmd.Env = append(cmd.Env, "SystemRoot="+win, "PATH="+filepath.Join(win, "System32")+";"+win, "TEMP="+scratch, "TMP="+scratch, "USERPROFILE="+scratch, "APPDATA="+scratch, "LOCALAPPDATA="+scratch)
	} else {
		cmd.Env = append(cmd.Env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
	}
	return cmd, nil
}

type process struct {
	cmd      *exec.Cmd
	in, out  *os.File
	done     chan struct{}
	writes   chan []byte
	messages chan event
	scratch  string
}

func start(binary, root string, p cage.BrowserProxy) (*process, error) {
	scratch, err := os.MkdirTemp("", "browser-")
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(scratch)
		}
	}()
	cmd, err := command(binary, root, scratch, p)
	if err != nil {
		return nil, err
	}
	read, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer read.Close()
	out, write, err := os.Pipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	defer write.Close()
	if err = startWithPipes(cmd, read, write); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	started = true
	proc := &process{cmd: cmd, in: in, out: out, done: make(chan struct{}), writes: make(chan []byte, 32), messages: make(chan event, 16), scratch: scratch}
	go func() { _ = cmd.Wait(); close(proc.done) }()
	go proc.read()
	go proc.write()
	return proc, nil
}

func splitMessage(data []byte, eof bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if eof && len(data) > 0 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return 0, nil, nil
}
func (p *process) read() {
	defer close(p.messages)
	scanner := bufio.NewScanner(p.out)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	scanner.Split(splitMessage)
	for scanner.Scan() {
		var ev event
		if json.Unmarshal(scanner.Bytes(), &ev) != nil {
			continue
		}
		select {
		case p.messages <- ev:
		case <-p.done:
			return
		}
	}
}
func (p *process) write() {
	for {
		select {
		case <-p.done:
			return
		case b := <-p.writes:
			if _, err := p.in.Write(b); err != nil {
				return
			}
		}
	}
}

func (p *process) send(ctx context.Context, b []byte) error {
	select {
	case <-p.done:
		return io.EOF
	case <-ctx.Done():
		return ctx.Err()
	case p.writes <- append(b, 0):
		return nil
	}
}
func (p *process) close() {
	defer os.RemoveAll(p.scratch)
	defer p.out.Close()
	defer p.in.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = p.send(ctx, []byte(`{"id":-1,"method":"Browser.close","params":{}}`))
	messages := p.messages
	for {
		select {
		case <-p.done:
			return
		case <-ctx.Done():
			_ = p.cmd.Process.Kill()
			<-p.done
			return
		case _, ok := <-messages:
			if !ok {
				messages = nil
			}
			// Keep the pipe flowing until Firefox has flushed the profile.
		}
	}
}
