package workbench

import (
	"context"
	"net/http"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbrowser"
)

type localBrowser struct {
	files  hostbrowser.Files
	cancel context.CancelFunc
	done   chan struct{}
}

// An active file ID is scoped to the session that sent it to the local UI.
// Do not forward a picker or a temporary download to another session.
func (s *Server) browserFiles(r *http.Request) *hostbrowser.Files {
	if s.clientOnly || !s.endpoint().CanUseHostBrowser(r) {
		return nil
	}
	s.hostPagesMu.Lock()
	defer s.hostPagesMu.Unlock()
	if s.localBrowser == nil {
		return nil
	}
	return &s.localBrowser.files
}

// The workbench request already belongs to the account and service lifetime.
// Serialize admission with plugin changes. Only one process owns the profile,
// including while a previous window is closing and flushing its cookies.
func (s *Server) hostBrowser(w http.ResponseWriter, r *http.Request) {
	if s.clientOnly || !s.endpoint().CanUseHostBrowser(r) {
		http.Error(w, "请在本机桌面工作台打开浏览器", http.StatusForbidden)
		return
	}
	s.hostPagesMu.Lock()
	m, ok := s.hostViewManifest(hostbridge.HostBrowserName)
	if !ok || m.Contributes == nil || m.Contributes.HostBrowser != hostbridge.HostBrowserName {
		s.hostPagesMu.Unlock()
		http.NotFound(w, r)
		return
	}
	ws, err := s.upgrade(w, r)
	if err != nil {
		s.hostPagesMu.Unlock()
		return
	}
	defer ws.Close()
	previous := s.localBrowser
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	browser := &localBrowser{cancel: cancel, done: make(chan struct{})}
	s.localBrowser = browser
	s.hostPagesMu.Unlock()
	defer func() {
		close(browser.done)
		s.hostPagesMu.Lock()
		if s.localBrowser == browser {
			s.localBrowser = nil
		}
		s.hostPagesMu.Unlock()
	}()
	if previous != nil {
		previous.cancel()
		<-previous.done
	}
	if ctx.Err() != nil {
		return
	}
	hostbrowser.Serve(ctx, ws, s.profile, &browser.files, func(ctx context.Context) (cage.BrowserProxy, error) {
		control, err := s.gateClient()
		if err != nil {
			return cage.BrowserProxy{}, err
		}
		return control.BrowserProxy(ctx)
	})
}

// Called under hostPagesMu when disabling, replacing or removing a plugin.
func (s *Server) stopHostBrowser(name string) {
	if name == hostbridge.HostBrowserName && s.localBrowser != nil {
		s.localBrowser.cancel()
	}
}
