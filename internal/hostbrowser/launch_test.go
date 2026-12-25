package hostbrowser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func sampleProxy() cage.BrowserProxy {
	return cage.BrowserProxy{Language: "zh-Hant-TW", Timezone: "Asia/Taipei", Port: 39117, Token: strings.Repeat("b", 64)}
}

func TestLaunchIsolatedFromHostAndPersistentSecrets(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://secret-user:token@127.0.0.1:7891")
	t.Setenv("MOZ_DISABLE_CONTENT_SANDBOX", "1")
	t.Setenv("EXAMPLE_PRIVATE_ENV", "private")
	root := filepath.Join(t.TempDir(), "private-app-name", "browser")
	dir := t.TempDir()
	p := sampleProxy()
	cmd, err := command(filepath.Join(dir, "browser"), root, dir, p)
	if err != nil {
		t.Fatal(err)
	}
	passed := strings.Join(append(cmd.Args, cmd.Env...), "\n")
	data, err := os.ReadFile(filepath.Join(root, "profile", "user.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{p.Token, "HTTPS_PROXY", "secret-user", "MOZ_DISABLE_CONTENT_SANDBOX", "EXAMPLE_PRIVATE_ENV", "private-app-name", "-start-debugger-server", "-remote-debugging-port"} {
		if strings.Contains(passed, secret) || strings.Contains(string(data), secret) {
			t.Errorf("exposed %s", secret)
		}
	}
	if !strings.Contains(passed, "Asia/Taipei") || !strings.Contains(passed, "zh-Hant-TW") || !strings.Contains(passed, "locale:script") {
		t.Error("locale not applied")
	}
	if !strings.Contains(string(data), `"intl.accept_languages","zh-Hant-TW,zh"`) || strings.Contains(passed, "intl.accept_languages") {
		t.Error("localized browser defaults must not replace the explicit profile language list")
	}
	for _, pref := range []string{`"network.proxy.http_port",39117`, `"network.proxy.ssl_port",39117`, `"network.proxy.failover_direct",false`, `"media.peerconnection.enabled",false`, `"network.proxy.allow_hijacking_localhost",true`, `"network.proxy.no_proxies_on",""`, `"geo.enabled",false`} {
		if !strings.Contains(string(data), pref) {
			t.Errorf("unprotected preference %s", pref)
		}
	}
	p.Token = ""
	if _, err := command("unused", root, dir, p); err == nil {
		t.Fatal("allowed missing browser proxy")
	}
}
