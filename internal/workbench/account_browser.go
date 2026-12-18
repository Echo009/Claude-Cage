package workbench

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	pendingBrowserLabel      = "待登录账号"
	accountBrowserOpener     = "/usr/local/lib/desktop-auth-browser.py"
	accountBrowserClaudePage = "https://claude.ai/"
)

var errAccountBrowserIdentity = errors.New("登录身份与账号浏览器不匹配，请使用对应账号重新授权。")

func (s *Server) newAccountBrowser(w http.ResponseWriter, r *http.Request) {
	var input struct {
		AccountID string `json:"account_id"`
		Label     string `json:"label"`
		Node      string `json:"proxy_node_id"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.Node != "" {
		http.Error(w, errUnsupportedAccountNetwork.Error(), http.StatusBadRequest)
		return
	}
	if !s.accountDesktopsSupported() {
		http.Error(w, "此环境尚未支持账号浏览器", http.StatusNotImplemented)
		return
	}
	if !s.op.TryLock() {
		http.Error(w, "环境正在处理其他操作，请稍后重试", http.StatusConflict)
		return
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err == nil {
		var id string
		id, err = s.configureAccountBrowser(&list, input.AccountID, input.Label)
		if err == nil {
			err = s.saveClaudeAccounts(list)
		}
		if err == nil {
			jsonReply(w, list.desktopEntry(id))
			return
		}
	}
	requestError(w, err)
}

func (s *Server) configureAccountBrowser(list *claudeAccountList, accountID, label string) (string, error) {
	if accountID == "" {
		label = strings.TrimSpace(label)
		if !validClaudeLabel(label) {
			return "", errors.New("请填写账号浏览器名称，最多 64 个字符，不能含控制字符")
		}
		accountID = randomToken()[:24]
		if list.find(accountID) != nil || list.PendingLogin == accountID {
			return "", errors.New("账号浏览器标识冲突，请重试")
		}
		list.Accounts = append(list.Accounts, claudeAccount{ID: accountID, Source: "managed", Status: "signed_out", Label: label})
	}
	a := list.find(accountID)
	if a == nil {
		return "", errors.New("未找到 Claude 账号，请刷新面板")
	}
	if a.BrowserProfile {
		a.BrowserRemoved = false
		return a.BrowserInstanceID, nil
	}
	if s.claudeLoginActive(a.ID) {
		return "", errors.New("请先结束该账号的登录，再启用账号浏览器")
	}
	id := a.DesktopInstanceID
	if !validClaudeID(id) {
		id = a.ID
		if list.displayOwner(id) != nil || list.DesktopRedirects[id] != "" || id == list.PendingDesktop {
			id = randomToken()[:24]
		}
	}
	a.BrowserProfile = true
	a.BrowserInstanceID = id
	// A direct terminal login gets a browser first. Reserve Desktop once
	// the CLI confirms the identity, so abandoned links don't add Desktops.
	if label != "" || a.Email != "" {
		if _, err := list.createDesktop(a.ID); err != nil {
			return "", err
		}
	}
	return id, nil
}

// First login reserves a distinct account before the CLI opens its URL.
// A retry can reopen the same profile, even before the client knows the email.
func (s *Server) prepareAccountBrowser(id, guest string) (claudeAccount, error) {
	var empty claudeAccount
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return empty, err
	}
	a := list.find(id)
	if a == nil {
		if !validClaudeID(guest) || list.find(guest) != nil || (id != "" && (id != list.PendingLogin || id != guest)) {
			return empty, errors.New("账号记录已变化，请重新选择账号")
		}
		a = &claudeAccount{ID: guest, Source: "managed", Status: "signed_out", Label: pendingBrowserLabel}
		if id != "" {
			a.ProxyNodeID = list.PendingProxyNode
			list.PendingLogin, list.PendingProxyNode = "", ""
		}
		list.Accounts = append(list.Accounts, *a)
		a = &list.Accounts[len(list.Accounts)-1]
	}
	if a.hasBrowser() {
		return *a, nil
	}
	if _, err = s.configureAccountBrowser(&list, a.ID, ""); err != nil {
		return empty, err
	}
	if err = s.saveClaudeAccounts(list); err != nil {
		return empty, err
	}
	return *a, nil
}

// Start the registered profile and send the address under the same operation
// lock used to remove the instance.
func (s *Server) openAccountBrowserPage(ctx context.Context, a claudeAccount, address string) error {
	if !a.hasBrowser() {
		return errors.New("此账号没有独立浏览器配置")
	}
	if err := s.changeAccountDesktop(ctx, a.BrowserInstanceID, a, "browser"); err != nil {
		return err
	}
	return s.sendAccountBrowser(ctx, a, address)
}

// Send the URL on stdin so SSH command arguments and sudo logs do not carry
// official authorization links. The guest opens it in the account display.
func (s *Server) sendAccountBrowser(parent context.Context, a claudeAccount, address string) error {
	if !a.BrowserProfile || !validClaudeID(a.BrowserInstanceID) {
		return errors.New("账号浏览器配置无效")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	command := "exec " + accountBrowserOpener + " --account-id " + a.BrowserInstanceID + " --stdin"
	cmd := s.sshCommand(ctx, "-T", s.sshTarget(), "--", command)
	cmd.Stdin = strings.NewReader(address)
	if err := cmd.Run(); err != nil {
		return errors.New("账号浏览器未能打开页面，请确认配置已打开。")
	}
	return nil
}

// Unregister only the browser. Its reserved profile must never be handed to
// another account, even after the user removes the corresponding Desktop.
func (s *Server) removeAccountBrowser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validClaudeID(id) || !s.accountDesktopsSupported() {
		http.NotFound(w, r)
		return
	}
	if !s.op.TryLock() {
		http.Error(w, "另一个操作仍在进行，请稍候", http.StatusConflict)
		return
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err != nil {
		requestError(w, err)
		return
	}
	a := list.displayOwner(id)
	if a == nil || a.BrowserInstanceID != id || a.BrowserRemoved {
		http.NotFound(w, r)
		return
	}
	if s.claudeLoginActive(a.ID) {
		http.Error(w, "请先关闭账号浏览器和 Desktop。", http.StatusConflict)
		return
	}
	if s.vmRunning() {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		observed, err := s.inspectDesktops(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if state := observed[id]; state.Running {
			if !state.BrowserOnly {
				http.Error(w, "请先关闭账号浏览器和 Desktop。", http.StatusConflict)
				return
			}
			if err := s.changeAccountDesktop(ctx, id, *a, "stop"); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err = s.loadClaudeAccounts()
	if err != nil {
		requestError(w, err)
		return
	}
	owner := list.displayOwner(id)
	if owner == nil || owner.ID != a.ID || owner.BrowserInstanceID != id || s.claudeLoginActive(owner.ID) {
		http.Error(w, "账号记录已变化，请重新选择账号", http.StatusConflict)
		return
	}
	owner.BrowserRemoved = true
	if err := s.saveClaudeAccounts(list); err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, map[string]bool{"ok": true})
}
