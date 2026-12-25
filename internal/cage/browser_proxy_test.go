package cage

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBrowserLeaseFollowsRunningGate(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "8.8.8.8:443" || r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.Host)
			w.WriteHeader(400)
			return
		}
		conn, buffer, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		_, _ = buffer.WriteString("HTTP/1.1 200 OK\r\n\r\n")
		_ = buffer.Flush()
		_, _ = io.Copy(conn, buffer)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.ProxyURL = upstream.URL
	cfg.Timezone = "Europe/Berlin"
	cfg.BrowserLanguage = "de-DE"
	path := filepath.Join(dir, "config.json")
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := StartGateControl(path, dir, gate)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client, err := OpenGateClient(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := client.BrowserProxy(ctx); err == nil {
		t.Fatal("created proxy before gate opened")
	}
	fixtureGrant(t, gate)
	bad := *client
	bad.record.Token = strings.Repeat("0", 64)
	if _, err := bad.BrowserProxy(ctx); err == nil {
		t.Fatal("bad controller credential accepted")
	}
	lease, err := client.BrowserProxy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Language != "de-DE" || lease.Timezone != "Europe/Berlin" || lease.Port <= 0 {
		t.Fatal("browser did not inherit active environment")
	}
	connect := func(dst string, want int) net.Conn {
		t.Helper()
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", lease.Port), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		r := &http.Request{Header: http.Header{}}
		r.SetBasicAuth("proxy", lease.Token)
		fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n", dst, dst, r.Header.Get("Authorization"))
		reply, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "CONNECT"})
		if err != nil {
			t.Fatal(err)
		}
		if reply.StatusCode != want {
			t.Fatalf("CONNECT %s: %d", dst, reply.StatusCode)
		}
		return conn
	}
	connect("127.0.0.1:80", 403)
	connect("[::1]:80", 403)
	connect("169.254.169.254:80", 403)
	connect("10.1.1.20:80", 403)
	connect(DiagnosticAddress, 403)
	tunnel := connect("8.8.8.8:443", 200)
	_, _ = tunnel.Write([]byte("A"))
	var b [1]byte
	if _, err := io.ReadFull(tunnel, b[:]); err != nil || b[0] != 'A' {
		t.Fatal("gate tunnel did not echo", err)
	}
	gate.Close("pause")
	if n, err := tunnel.Read(b[:]); n != 0 || err == nil || os.IsTimeout(err) {
		t.Fatal("existing tunnel survived gate closure", err)
	}
	connect("8.8.8.8:443", 403)
	fixtureGrant(t, gate)
	tunnel = connect("8.8.8.8:443", 200)
	cancel()
	select {
	case <-lease.Done:
	case <-time.After(time.Second):
		t.Fatal("lease not released")
	}
	if n, err := tunnel.Read(b[:]); n != 0 || err == nil || os.IsTimeout(err) {
		t.Fatal("browser disconnect left an active tunnel", err)
	}
}
