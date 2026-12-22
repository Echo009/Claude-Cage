package remotehost

import (
	"context"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestLocalSessionMarksRefusedControllerLostButAllowsRequestCancellation(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://localhost:" + strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	u, _ := url.Parse(origin)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: "private", Value: "test", Path: "/"}})
	s, err := LocalSession(context.Background(), origin, PublicManifest{}, jar)
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", origin+"/api/account", nil)
	if _, err = s.Client.Do(req); err == nil || s.Context.Err() != nil {
		l.Close()
		t.Fatal("cancelled request invalidated view", err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Client.Get(origin + "/api/account"); err == nil {
		t.Fatal("closed controller accepted request")
	}
	select {
	case <-s.Context.Done():
	case <-time.After(time.Second):
		t.Fatal("closed controller retained a ready view")
	}
}

func TestSessionFileTimeoutPreservesOriginAndCredentials(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://controller.invalid" || r.Header.Get("Cookie") != "session=pinned" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("lost session boundary")
		}
		select {
		case <-time.After(45 * time.Millisecond):
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	}))
	defer backend.Close()
	origin := "http://controller.invalid"
	u, _ := url.Parse(origin)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "pinned"}})
	base := &http.Transport{ResponseHeaderTimeout: 5 * time.Millisecond, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, backend.Listener.Addr().String())
	}}
	transport := bindSessionTransport(base, jar, origin, t.Context())
	defer transport.closeIdle()
	for _, tc := range []struct {
		method, url string
		allowed     bool
	}{
		{"POST", origin + "/api/file-directory", true},
		{"GET", origin + "/api/file-directory", false},
		{"POST", origin + "/api/file-directory/host", false},
		{"POST", backend.URL + "/api/file-directory", false},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), tc.method, tc.url, nil)
		req.Header.Set("Cookie", "local=private")
		req.Header.Set("Authorization", "local")
		req.Header.Set("Idempotency-Key", "no-replay")
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		if (err == nil) != tc.allowed {
			t.Errorf("%s %s: %v", tc.method, tc.url, err)
		}
	}
}
