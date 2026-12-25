package desktopclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/controlapi"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

type MigrationSelection struct {
	ID     string `json:"id"`
	Email  string `json:"email"`
	Number int    `json:"number"`
}

type MigrationSummary struct {
	Label   string `json:"label"`
	Number  int    `json:"number"`
	Browser bool   `json:"browser"`
	Code    bool   `json:"code"`
	Desktop bool   `json:"desktop"`
}

type PreparedMigration struct {
	Summary  MigrationSummary `json:"summary"`
	Transfer json.RawMessage  `json:"transfer"`
	Error    string           `json:"error"`
}

type MigrationResult struct {
	Partial bool   `json:"partial,omitempty"`
	Cookies string `json:"cookies"`
	Code    string `json:"code"`
	Desktop string `json:"desktop"`
	Error   string `json:"error,omitempty"`
}

// A queued client login is restored on first launch. Missing outcomes for
// data included in the snapshot must never discard the retryable transfer.
func (result MigrationResult) complete(summary MigrationSummary) bool {
	restored := func(status string) bool { return status == "restored" || status == "queued" }
	return result.Error == "" && result.Cookies != "pending" &&
		(!summary.Browser || result.Cookies == "restored" || result.Cookies == "kept") &&
		(!summary.Code || restored(result.Code)) && (!summary.Desktop || restored(result.Desktop))
}

// Only the authenticated target owns the handoff across the page reload.
// Never serialize the package in ClientContext or give it to either WebView.
type migrationSlot struct {
	mu      sync.Mutex
	data    *PreparedMigration
	timer   *time.Timer
	sending bool
}

func (m *migrationSlot) store(session *remotehost.Session, data *PreparedMigration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = data
	m.timer = time.AfterFunc(15*time.Minute, m.discard)
	context.AfterFunc(session.Context, m.discard)
}

func (m *migrationSlot) discard() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clearLocked()
}

func (m *migrationSlot) clearLocked() {
	if m.timer != nil {
		m.timer.Stop()
	}
	if m.data != nil && !m.sending {
		clear(m.data.Transfer)
	}
	m.data = nil
}

func (m *migrationSlot) pending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data != nil
}

func (s *Endpoint) clientMigration(w http.ResponseWriter, r *http.Request) {
	d := s.Remote.Desktop
	if d == nil || !s.approvalFromWindow(r) || r.Header.Get(ConnectionHeader) == "" {
		http.Error(w, "请在已连接 SSH 的本机桌面窗口操作", 403)
		return
	}
	d.Mu.RLock()
	t := d.Active
	if d.closed || d.departing || d.Generation != r.Header.Get(ConnectionHeader) || t == nil || t.Mode != "remote" {
		d.Mu.RUnlock()
		http.Error(w, ErrViewChanged.Error(), 409)
		return
	}
	session, err := t.acquire()
	d.Mu.RUnlock()
	if err != nil {
		http.Error(w, ErrViewChanged.Error(), 409)
		return
	}
	m := &t.migration
	m.mu.Lock()
	data := m.data
	if m.sending || (data == nil && r.Method != http.MethodDelete) {
		m.mu.Unlock()
		http.Error(w, "迁移正在进行或已失效，请核对远端账号。", 409)
		return
	}
	switch r.Method {
	case http.MethodGet:
		m.mu.Unlock()
		JSONReply(w, data.Summary)
	case http.MethodDelete:
		m.clearLocked()
		m.mu.Unlock()
		JSONReply(w, map[string]bool{"cancelled": true})
	case http.MethodPost:
		m.sending = true
		m.mu.Unlock()
		result, err := sendMigration(r.Context(), session, data.Transfer)
		result.Partial = !result.complete(data.Summary)
		m.mu.Lock()
		m.sending = false
		if m.data == nil {
			clear(data.Transfer)
		} else if err == nil && !result.Partial {
			m.clearLocked()
		}
		m.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		JSONReply(w, result)
	default:
		m.mu.Unlock()
		http.Error(w, "Method not allowed", 405)
	}
}

func sendMigration(ctx context.Context, session *remotehost.Session, data []byte) (MigrationResult, error) {
	var result MigrationResult
	// Plugin sync can still be finishing when the user unlocks the server.
	// Check readiness before sending any account data.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		var body io.Reader
		if method == http.MethodPost {
			body = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, session.Origin+controlapi.SSHImportPath, body)
		if err != nil {
			return result, ErrViewChanged
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := session.Client.Do(req)
		if err != nil {
			return result, errors.New("SSH 连接中断，请先核对远端账号和导入结果。")
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusLocked {
			return result, errors.New("请先解锁远端工作台。")
		}
		if method == http.MethodGet {
			var ready struct {
				Ready bool `json:"ready"`
			}
			if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&ready) != nil || !ready.Ready {
				return result, errors.New("远端尚未就绪。请确认容器已启动、网络已通过检查，且容器迁移插件已同步并启用。")
			}
			continue
		}
		if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&result) != nil || (result.Error == "" && result.Cookies == "") {
			return result, errors.New("未收到有效的导入结果，请先核对远端账号。")
		}
	}
	return result, nil
}
