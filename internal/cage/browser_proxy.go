package cage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"
)

// BrowserProxy is a session, not the configured upstream. Only the controller
// and the launched browser receive this short-lived loopback credential.
type BrowserProxy struct {
	Port     int
	Token    string
	Language string
	Timezone string
	Done     <-chan struct{} `json:"-"`
}

// The lifetime of the private control request owns the listener. Disconnects,
// including an unclean exit of the workbench, tear it down. A node switch
// revokes connections in the gate itself; the listener has no fallback.
func serveBrowserProxy(w http.ResponseWriter, r *http.Request, g *EgressGate) {
	g.mu.Lock()
	cfg := g.config
	open := g.state.Mode == GateOpen && g.validLocked(g.epoch)
	g.mu.Unlock()
	if !open {
		w.WriteHeader(http.StatusConflict)
		return
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	lease := BrowserProxy{Token: hex.EncodeToString(secret[:]), Language: cfg.BrowserLanguage, Timezone: cfg.Timezone}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	handler, err := gateProxy(ctx, g, lease.Token)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer ln.Close()
	lease.Port = ln.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	defer server.Close()
	go func() { _ = server.Serve(ln); cancel() }()
	control := http.NewResponseController(w)
	if control.SetReadDeadline(time.Time{}) != nil || control.SetWriteDeadline(time.Time{}) != nil || json.NewEncoder(w).Encode(lease) != nil || control.Flush() != nil {
		return
	}
	<-ctx.Done()
}

// BrowserProxy keeps a control connection open until cancellation. HTTP
// response data is never passed to the plugin page or persisted.
func (c *GateClient) BrowserProxy(ctx context.Context) (BrowserProxy, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://cage/browser-proxy", nil)
	if err != nil {
		return BrowserProxy{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.record.Token)
	resp, err := c.transport().RoundTrip(req)
	if err != nil {
		return BrowserProxy{}, ErrGateClosed
	}
	var lease BrowserProxy
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&lease) != nil ||
		lease.Port < 1 || lease.Port > 65535 || len(lease.Token) != 64 || lease.Language == "" || lease.Timezone == "" {
		resp.Body.Close()
		return BrowserProxy{}, ErrGateClosed
	}
	done := make(chan struct{})
	lease.Done = done
	go func() {
		defer close(done)
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	return lease, nil
}
