//go:build !windows

package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func TestStartRepairsInterruptedGuestBeforeCheckingRestartedProxy(t *testing.T) {
	t.Setenv("TMPDIR", "/tmp")
	s := transferMountServer(t, true, "current")
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	physical, validate, start := physicalProxyInterface, validateProxyCore, startProxyCore
	t.Cleanup(func() { physicalProxyInterface, validateProxyCore, startProxyCore = physical, validate, start })
	physicalProxyInterface = func(context.Context) (string, error) { return "test-uplink", nil }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	home := t.TempDir()
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if strings.Contains(command, "/etc/workbench/components.updating") {
			return `printf '{"token":"guest-token"}\nvnc-secret\nnull\nupdating\n'`
		}
		return ":"
	})
	// Stop at the repair command. A failed repair must still leave the
	// guest offline, even though the proxy has restarted successfully.
	s.exe = filepath.Join(home, "controller")
	marker := filepath.Join(home, "repair-attempted")
	if err := os.WriteFile(s.exe, []byte("#!/bin/sh\n[ \"$1\" = vm-start ] && touch "+shellescape.Quote(marker)+"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	err = s.startEnvironment(false)
	if _, statErr := os.Stat(marker); statErr != nil || err == nil || gate.Status().Mode != cage.GateClosed {
		t.Fatalf("repair not reached or failed open: marker=%v err=%v gate=%s", statErr, err, gate.Status().Mode)
	}
}

func TestAttachRetriesTransientSSHWithCurrentManifest(t *testing.T) {
	s := transferMountServer(t, true, "current")
	manifest, err := json.Marshal(cage.RequiredGuestManifest())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := "{\"token\":\"guest-token\"}\nvnc-secret\n" + string(manifest)
	var attempts atomic.Int32
	home := t.TempDir()
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if !strings.Contains(command, "/etc/workbench/components.updating") {
			return ":"
		}
		if attempts.Add(1) == 1 {
			return "exit 255"
		}
		return "printf '%s\\n' " + shellescape.Quote(snapshot)
	})
	installMockBrowserTransport(s, func(*http.Request) (*http.Response, error) { return okHealthResponse(), nil })
	if err := s.attach(); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 || !s.ready || s.guestUpdateRequired {
		t.Fatalf("after SSH retry: attempts=%d ready=%t update=%t", attempts.Load(), s.ready, s.guestUpdateRequired)
	}
}
