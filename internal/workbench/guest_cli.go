package workbench

import (
	"context"
	"errors"
	"time"
)

// This is a terminal-scoped account channel, never a host command runner.
// The guest retains cwd, stdio and argv. Only the controller selects a profile.
type guestCLIRequest struct {
	ID           int
	Session, Cwd string
	Args         []string
	Done         bool
}

type guestCLIReply struct {
	ID      int    `json:"id"`
	Error   string `json:"error,omitempty"`
	Output  string `json:"output,omitempty"`
	Start   int    `json:"start,omitempty"`
	Login   bool   `json:"login,omitempty"`
	Profile string `json:"profile,omitempty"`
	Subject string `json:"subject,omitempty"`
	Display string `json:"display,omitempty"`
}

func (s *Server) guestCLI(ctx context.Context, req guestCLIRequest, reply *guestCLIReply) (*hostCLIUse, error) {
	if len(req.Session) != 32 {
		return nil, errMobileLocked
	}
	t := s.terminals.loginSource(req.Session)
	if t == nil || (t.kind != "" && t.kind != "shell") || !t.ownsConversation() {
		return nil, errTerminalsClosed
	}
	s.account.mu.Lock()
	allowed := s.mobileAuthorized(ctx)
	s.account.mu.Unlock()
	if !allowed {
		return nil, errMobileLocked
	}
	if len(req.Args) == 0 || req.Args[0] == "help" || req.Args[0] == "--help" || req.Args[0] == "-h" {
		reply.Output = "cage claude [参数]  ·  cage <账号名称> [参数]  ·  cage login\ncage account list | use <账号或 auto> | rename <账号> <名称> | run <账号> [--] [参数]\n"
		return nil, nil
	}
	action, args := "run-by-name", req.Args
	switch args[0] {
	case "claude":
		action, args = "run", args[1:]
	case "account":
		action, args = "account", args[1:]
	case "login":
		if len(args) != 1 {
			return nil, errors.New("用法：cage login")
		}
		reply.Login = true
		action, args = "run", []string{"auth", "login", "--claudeai"}
	}
	in, err := parseCLIAccount(action, args)
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case "accounts":
		list, e := s.cliAccountRoster()
		if e == nil {
			reply.Output = list.cliAccountTable(nil)
		}
		return nil, e
	case "use-account":
		reply.Output = "默认账号设置已保存。\n"
		return nil, s.setDefaultAccount(ctx, in.Account)
	case "rename-account":
		reply.Output = "账号名称已保存。\n"
		return nil, s.renameHostCLIAccount(ctx, in.Account, in.Name)
	}
	if err = s.lockCompletion(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	s.mu.Lock()
	ready, update := s.ready && !s.closing, s.guestUpdateRequired
	s.mu.Unlock()
	if !ready || !t.ownsConversation() {
		return nil, errTerminalNotReady
	}
	if update {
		return nil, errGuestUpdateRequired
	}
	var account claudeSelection
	explicit := in.Action == "run-by-name" || in.Account != ""
	if explicit {
		account, err = s.explicitCLIAccount(in)
	} else if !cliInfo(in.Args) {
		account, err = s.hostCLIHistoryAccount(ctx, in.Args, t.workspace, req.Cwd)
		// The auth subcommand must be able to repair the selected profile.
		if errors.Is(err, errClaudeNeedsLogin) && len(in.Args) > 0 && in.Args[0] == "auth" {
			list, e := s.cliAccountRoster()
			if e != nil {
				return nil, e
			}
			if a := list.find(list.DefaultAccount); a != nil && a.subject() != "" {
				account = claudeSelection{ID: a.ID, GuestID: a.guestID(), Subject: a.subject()}
				err = nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	use, err := s.checkCLILaunch(account, in.Args, t)
	if err != nil {
		return nil, err
	}
	if account.ID != "" {
		a, e := s.browserForLink(account.ID)
		if e != nil {
			return nil, e
		}
		reply.Profile, reply.Subject, reply.Display = account.GuestID, account.Subject, a.BrowserInstanceID
		if !explicit {
			s.noteClaudeSelection(account.ID, t.workspace)
		}
	}
	use.shell = t
	use.display = reply.Display
	use.workspace = t.workspace
	use.folders, err = s.projectFolders(t.workspace)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.registerCLIUse(use)
	reply.Start = 1 + len(req.Args) - len(in.Args)
	if reply.Login {
		reply.Start = 1
	}
	return use, nil
}

func (s *Server) finishGuestCLI(ctx context.Context, use *hostCLIUse) {
	defer s.releaseCLIProcess(use)
	if !use.changesAuth || ctx.Err() != nil {
		return
	}
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if use.profile == "default" {
		_, _, _ = s.inspectClaudeDefault(check, true)
	} else if use.account != "" {
		_ = s.refreshClaudeAccount(check, use.account)
	}
}

// A shell can outlive many invocations. A named invocation keeps its own
// browser even if another command changes the default during authorization.
func (s *Server) terminalLoginOwner(t *terminalSession, display string) (string, string, error) {
	t.mu.Lock()
	account, profile := t.claudeAccountID, t.physicalProfile
	t.mu.Unlock()
	if t.kind != "shell" && t.kind != "" {
		return account, profile, nil
	}
	owner, err := s.shellLoginUse(t, display)
	if err != nil {
		return "", "", err
	}
	if owner != nil {
		return owner.account, owner.profile, nil
	}
	if display != "" {
		return "", "", errAccountBrowserIdentity
	}
	if account != "" || profile != "" {
		return account, profile, nil
	}
	// A manually opened link without a live command must never go to the
	// first browser just because the intended default was reordered.
	list, err := s.cliAccountRoster()
	if err != nil {
		return "", "", err
	}
	if a := list.find(list.DefaultAccount); a != nil {
		return a.ID, a.guestID(), nil
	}
	if len(list.Accounts) > 1 || validClaudeID(list.DefaultAccount) {
		return "", "", errAccountBrowserIdentity
	}
	return "", "", nil
}

func (s *Server) shellLoginUse(t *terminalSession, display string) (*hostCLIUse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var owner *hostCLIUse
	for use := range s.hostCLIUses {
		if use.shell != t || use.profile == "" || display != "" && display != use.display {
			continue
		}
		if owner != nil && (owner.account != use.account || owner.profile != use.profile) {
			return nil, errAccountBrowserIdentity
		}
		owner = use
	}
	return owner, nil
}
