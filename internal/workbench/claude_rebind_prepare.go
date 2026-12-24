package workbench

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
)

//go:embed claude-rebind-prepare.py
var prepareRebindScript string

// Bind the confirmation to the displayed identity and the exact profiles that
// will be signed out. Neither an account number nor a label identifies them.
func (list *claudeAccountList) resetIdentity(a *claudeAccount) string {
	if a.Source != "managed" || a.subject() == "" {
		return ""
	}
	key := strings.Join([]string{a.ID, a.subject(), a.Status, a.guestID(), a.BrowserInstanceID, a.DesktopInstanceID, fmt.Sprint(list.alsoUsesOriginal(a))}, "\n")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

func (s *Server) prepareClaudeRebind(parent context.Context, input claudeAccountInput) error {
	epoch, ok := s.account.access()
	if !ok {
		return errClaudeAccessLost
	}
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	stop := context.AfterFunc(epoch, cancel)
	defer func() { stop(); cancel() }()
	list, err := s.lockAccountRoute(ctx, input.ID, true)
	if err != nil {
		return err
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	defer m.mu.Unlock()
	a := list.find(input.ID)
	if a == nil || input.Identity == "" || input.Identity != list.resetIdentity(a) {
		return errRebindChanged
	}
	s.mu.Lock()
	ready := s.ready && !s.closing && !s.guestUpdateRequired && !s.networkPaused
	s.mu.Unlock()
	if !ready || s.busy() || m.migrating.Load() || m.refreshing[a.ID] != nil {
		return errors.New("请等待环境就绪和账号检查结束后再更换账号")
	}
	if err := s.checkRebindIdle(a); err != nil {
		return err
	}
	// The account browser often shares the Desktop service. Never stop or
	// clear an unassigned display, even if its ID matches a legacy account ID.
	displays := list.accountDisplayIDs(a)
	defer s.desktopStatus.invalidate()
	for _, id := range displays {
		if err := s.stopDesktopInstance(ctx, id); err != nil {
			return errors.New("无法关闭该账号的浏览器或 Desktop，未清理登录凭据")
		}
	}
	if stopped, err := s.displaysStopped(ctx, displays); err != nil || !stopped {
		return errors.New("无法确认该账号的浏览器和 Desktop 已关闭，未清理登录凭据")
	}
	// Preserve the previous subject for the existing old/new identity check,
	// but stop scheduling before any credentials can be removed.
	a.Status, a.CodeUnlinked = "signed_out", false
	a.Quota, a.UsageStatus, a.UsageCheckedAt = nil, "", 0
	if a.DesktopInstanceID != "" || list.alsoUsesOriginal(a) {
		a.DesktopStatus = "signed_out"
	}
	if a.Rebind == nil {
		a.Rebind = &claudeRebindHistory{GuestID: a.guestID()}
	}
	a.Rebind.clearDesktop()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		return err
	}
	if m.replacement != nil && m.replacement.ID == a.ID {
		m.replacement = nil
	}
	if m.loginAccount == a.ID {
		m.loginNotice = ""
	}
	browser := a.BrowserInstanceID
	if browser == "" && validClaudeID(a.DesktopInstanceID) {
		// prepareAccountBrowser will reuse this display's HOME for older cards.
		browser = a.DesktopInstanceID
	}
	cmd := "exec /usr/bin/python3 -I -c " + shellescape.Quote(prepareRebindScript) + " " + a.guestID() + " " + shellescape.Quote(browser) + " " + shellescape.Quote(a.DesktopInstanceID)
	if list.alsoUsesOriginal(a) {
		cmd += " default"
	}
	if _, err := s.guest(ctx, cmd); err != nil {
		return errors.New("旧登录未能完全清理，部分登录可能已退出。请关闭确认框后重试。")
	}
	return nil
}
