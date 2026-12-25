package desktopclient

import (
	"context"
	"net/http"
	"sync"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
)

// State is private to one local listener. In particular, tickets, approval
// requests and native actions never follow a connection to another computer.
type State struct {
	windows           windowOwners
	Tickets           sessionTickets
	UIApprovals       UIApprovalBroker
	DiagnosticMu      sync.Mutex
	diagnosticReports eventBudget
	agentNativeQueue  agentNativeQueue
	aboutChecks       appupdate.AboutChecks
}

type Endpoint struct {
	PrepareMigration func(context.Context, MigrationSelection) (*PreparedMigration, error)
	Updater          appupdate.Updater
	*State
	Remote                                   *Gateway
	Profile, ConfigPath, AppUpdateConfigPath string
	Token, Session                           string
	Origin                                   string
	Identity                                 ControllerIdentity
	DesktopEntry, ClientOnly                 bool
	Lifetime                                 func() context.Context
	Shutdown                                 func()
}

type entryHandoff struct {
	Token  string `json:"token"`
	Update bool   `json:"update,omitempty"`
}

func (s *Endpoint) HandoffEntry(w http.ResponseWriter, r *http.Request) {
	input, ok := s.readHandoff(w, r)
	if !ok {
		return
	}
	if !s.windows.handoff(input.Update) {
		http.Error(w, windowInUse, http.StatusConflict)
		return
	}
	JSONReply(w, map[string]bool{"stopping": true})
	_ = http.NewResponseController(w).Flush()
	go s.Shutdown()
}

func (s *Endpoint) LauncherAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.readHandoff(w, r)
	return ok
}

func (s *Endpoint) readHandoff(w http.ResponseWriter, r *http.Request) (entryHandoff, bool) {
	var input entryHandoff
	if !ReadJSON(w, r, &input) {
		return input, false
	}
	if !EqualSecret(input.Token, s.Token) {
		http.Error(w, "Launcher refused", http.StatusUnauthorized)
		return input, false
	}
	if input.Update && !s.DesktopEntry && !s.ClientOnly {
		http.Error(w, "仅桌面连接服务支持此请求", http.StatusBadRequest)
		return input, false
	}
	return input, true
}
