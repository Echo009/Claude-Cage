package cage

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func TestInstallTLS12PreludeOptInAndCleanup(t *testing.T) {
	if got := InstallTLS12Prelude(false); got != "" {
		t.Fatalf("TLS 1.2 compatibility must be off by default, got: %q", got)
	}
	if strings.Contains(ToolsUpdateScript(), "tls-max") || strings.Contains(ToolsUpdateScript(), "CURL_HOME") {
		t.Fatal("default ToolsUpdateScript must not force TLS 1.2")
	}
	prelude := InstallTLS12Prelude(true)
	if !strings.Contains(prelude, `tls-max = "1.2"`) || !strings.Contains(prelude, "CURL_HOME") {
		t.Fatalf("opt-in prelude missing curl TLS 1.2 configuration: %q", prelude)
	}
	if strings.Contains(strings.ToLower(prelude), "cage") {
		t.Fatalf("install curl prelude must not expose project identity: %q", prelude)
	}
	if !strings.Contains(ToolsUpdateScriptFor(true), `tls-max = "1.2"`) {
		t.Fatal("ToolsUpdateScriptFor(true) missing opt-in TLS 1.2 prelude")
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", "set -euo pipefail\n"+prelude+`printf '%s\n' "$CURL_HOME"; cat "$CURL_HOME/.curlrc"`)
	cmd.Env = append(os.Environ(), "HOME="+dir, "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash execution failed: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || lines[1] != `tls-max = "1.2"` {
		t.Fatalf("unexpected curlrc output: %q", out)
	}
	if _, err := os.Stat(lines[0]); !os.IsNotExist(err) {
		t.Fatalf("temporary CURL_HOME %q was not cleaned up on exit: %v", lines[0], err)
	}
}

// The TLS 1.2 cap lives in CURL_HOME, which sudo's env_reset drops. Every curl
// Cage runs during installation must therefore run as the invoking user, in
// the shell that exported CURL_HOME: never on a sudo command line or inside a
// script that sudo runs (a heredoc fed to a sudo shell).
func TestInstallCurlNeverRunsUnderSudo(t *testing.T) {
	setup, err := os.ReadFile("../../agent-vm.setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{
		"tools update":   ToolsUpdateScriptFor(true),
		"tool prelude":   ToolInstallPrelude(),
		"claude desktop": ClaudeDesktopInstallScript(),
		"guest setup":    GuestSetup,
		"debian prepare": DebianPrepareScript,
		"setup script":   string(setup),
	}
	if offenders := curlUnderSudo("sudo curl -fsSL https://example.com -o /tmp/x\nsudo env A=1 sh -s <<'X'\ncurl https://example.com\nX\n"); len(offenders) != 2 {
		t.Fatalf("checker missed sudo curl: %v", offenders)
	}
	for name, script := range scripts {
		if offenders := curlUnderSudo(script); len(offenders) > 0 {
			t.Errorf("%s runs curl under sudo, outside the TLS 1.2 CURL_HOME cap: %q", name, offenders)
		}
	}
}

func curlUnderSudo(script string) []string {
	download := regexp.MustCompile(`\b(curl|cage_curl_download|cage_download_tool)\b`)
	heredoc := regexp.MustCompile(`<<-?\s*'?"?([A-Za-z_][A-Za-z0-9_]*)'?"?`)
	var offenders []string
	terminator := ""
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if terminator != "" {
			if trimmed == terminator {
				terminator = ""
			} else if !strings.HasPrefix(trimmed, "#") && download.MatchString(trimmed) {
				offenders = append(offenders, trimmed)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		at := regexp.MustCompile(`(^|[\s;&|(])sudo\s`).FindStringIndex(trimmed)
		if at == nil {
			continue
		}
		command := trimmed[at[0]:]
		// Package names in an APT transaction are not downloads.
		if !strings.Contains(command, "apt-get") && download.MatchString(command) {
			offenders = append(offenders, trimmed)
		}
		if m := heredoc.FindStringSubmatch(command); m != nil && regexp.MustCompile(`\b(sh|bash|python3)\b`).MatchString(command) {
			terminator = m[1]
		}
	}
	return offenders
}

type recordWriteConn struct {
	net.Conn
	mu          sync.Mutex
	writes      [][]byte
	closeWrote  bool
}

func (c *recordWriteConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.writes = append(c.writes, append([]byte(nil), p...))
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *recordWriteConn) CloseWrite() error {
	c.mu.Lock()
	c.closeWrote = true
	c.mu.Unlock()
	return nil
}

func TestClientHelloSplitConnSplitsOnlyLargeInitialClientHello(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	defer clientSide.Close()
	defer serverSide.Close()
	rec := &recordWriteConn{Conn: clientSide}
	wrapped := &clientHelloSplitConn{Conn: rec, delay: time.Millisecond}

	// Build a synthetic 1522-byte TLS ClientHello record.
	hello := make([]byte, 1522)
	hello[0] = 0x16 // Handshake
	hello[1] = 0x03 // TLS 1.x legacy
	hello[2] = 0x01
	hello[5] = 0x01 // ClientHello
	for i := 6; i < len(hello); i++ {
		hello[i] = byte(i)
	}
	followUp := []byte("application-data")

	readDone := make(chan []byte, 1)
	go func() {
		buf := make([]byte, len(hello)+len(followUp))
		_, _ = io.ReadFull(serverSide, buf)
		readDone <- buf
	}()

	n, err := wrapped.Write(hello)
	if err != nil || n != len(hello) {
		t.Fatalf("split write = %d, %v; want %d, nil", n, err, len(hello))
	}
	if _, err := wrapped.Write(followUp); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	got := <-readDone
	if !bytes.Equal(got, append(append([]byte(nil), hello...), followUp...)) {
		t.Fatal("split write corrupted ClientHello bytes")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.writes) != 3 || len(rec.writes[0]) != clientHelloSplitSize || len(rec.writes[1]) != len(hello)-clientHelloSplitSize || len(rec.writes[2]) != len(followUp) {
		t.Fatalf("unexpected write chunking: lengths=[%d, %d, %d] total=%d", len(rec.writes[0]), len(rec.writes[1]), len(rec.writes[2]), len(rec.writes))
	}
	if !rec.closeWrote {
		t.Fatal("CloseWrite was not forwarded")
	}

	// Non-TLS or small writes pass through in a single Write call.
	c2, s2 := net.Pipe()
	defer c2.Close()
	defer s2.Close()
	rec2 := &recordWriteConn{Conn: c2}
	w2 := &clientHelloSplitConn{Conn: rec2, delay: time.Millisecond}
	plain := bytes.Repeat([]byte("GET / HTTP/1.1\r\n"), 100)
	go func() { _, _ = io.CopyN(io.Discard, s2, int64(len(plain))) }()
	if _, err := w2.Write(plain); err != nil {
		t.Fatal(err)
	}
	if len(rec2.writes) != 1 || len(rec2.writes[0]) != len(plain) {
		t.Fatalf("non-TLS write was unexpectedly split into %d chunks", len(rec2.writes))
	}
}

func TestEgressTLSCompatModesPreserveDefaultTLS13AndSupportOptIn(t *testing.T) {
	previousDelay := clientHelloSplitDelay
	clientHelloSplitDelay = time.Millisecond
	t.Cleanup(func() { clientHelloSplitDelay = previousDelay })

	for _, tc := range []struct {
		name        string
		env         string
		wantVersion uint16
	}{
		{"default-tls13", "", tls.VersionTLS13},
		{"split-preserves-tls13", "split", tls.VersionTLS13},
		{"tls12-caps-at-1.2", "tls12", tls.VersionTLS12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(TLSCompatEnv, tc.env)
			var negotiated uint16
			doh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS != nil {
					negotiated = r.TLS.Version
				}
				body, _ := io.ReadAll(r.Body)
				q := new(dns.Msg)
				if err := q.Unpack(body); err != nil {
					t.Error(err)
					return
				}
				answer := new(dns.Msg).SetReply(q)
				body, _ = answer.Pack()
				w.Write(body)
			}))
			defer doh.Close()

			p, _ := testProxy(t)
			cfg := DefaultConfig()
			cfg.ProxyURL = p.URL
			cfg.DNSURL = doh.URL
			e, err := NewEgress(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.client.CloseIdleConnections()

			transport := e.client.Transport.(*http.Transport)
			roots := doh.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			if transport.TLSClientConfig == nil {
				if tc.env == "tls12" {
					t.Fatal("tls12 mode must configure TLSClientConfig")
				}
				transport.TLSClientConfig = &tls.Config{RootCAs: roots}
			} else {
				transport.TLSClientConfig = transport.TLSClientConfig.Clone()
				transport.TLSClientConfig.RootCAs = roots
			}

			q := new(dns.Msg).SetQuestion("example.com.", dns.TypeA)
			if _, err := e.ExchangeDNS(context.Background(), q); err != nil {
				t.Fatalf("ExchangeDNS failed under mode %q: %v", tc.env, err)
			}
			if negotiated != tc.wantVersion {
				t.Fatalf("mode %q negotiated TLS %#x, want %#x", tc.env, negotiated, tc.wantVersion)
			}
		})
	}
}
