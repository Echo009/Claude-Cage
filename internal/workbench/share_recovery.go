package workbench

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

const repairShareTarget = "repair-share"

// Only an explicit repair job may create a transport. A cached report is
// just a UI hint: the job checks the current layout and probe again.
func (s *Server) repairShare(w http.ResponseWriter, r *http.Request) {
	if !readJSON(w, r, &struct{}{}) {
		return
	}
	s.launchRequestWithTarget(w, r, "safety", repairShareTarget, func() error { return s.checkNetwork(true) })
}

func canRepairShare(layout, container bool, b guestObservation) bool {
	return layout && !container && b.PrivateFile == "unreachable" && !b.SharedFile && b.SharedFileStatus == "missing"
}

//go:embed share_recovery.py
var shareRecoveryGuard string

func recoveryCommand(target string) string {
	// Some processes deny even same-UID descriptor inspection. Only
	// the read-only check runs as root, never SSHFS or the UID lookup.
	return "sudo -n /usr/bin/python3 -I -S -B -c " + shellescape.Quote(shareRecoveryGuard) + " " + shellescape.Quote(target)
}

// Called under the lifecycle lock while the network gate is checking.
// Never use ShareMount.Prepare: it can detach an existing mount.
func (s *Server) recoverBaseShare(ctx context.Context, root, probe, challenge string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	verified, err := desktopclient.ValidateWorkspace(root, s.profile)
	if err != nil || !paths.Equal(filepath.Clean(root), verified) || root != s.environmentDir() {
		return errors.New("基础共享路径已变化，请核对原目录后重试")
	}
	s.mu.Lock()
	current, closing := s.baseShare, s.closing
	s.mu.Unlock()
	if closing {
		return errJobsClosed
	}
	if current != nil {
		select {
		case <-current.done:
		default:
			return errors.New("基础共享连接仍在运行，请检查挂载状态后重试")
		}
	}
	target := guestPath(root)
	guard := recoveryCommand(target)
	output, err := s.guestQuick(ctx, guard+" && id -u && id -g")
	owner := parseGuestOwner(output)
	if err != nil || owner == nil || owner.UID == 0 {
		return errors.New("无法确认客机共享目录为空且未被占用，请先检查并导出目录中的文件，再重试")
	}
	mount := containerenv.NewShareMount(s.profile, target)
	// Check again on the actual SSH channel immediately before exec. Keep
	// stdout exclusively for SFTP and never force a non-empty mount.
	script := guard + " >/dev/null && " + mount.Command(filepath.ToSlash(verified), projectShareOptions(owner, false))
	cmd := s.sshCommand(s.lifetimeContext(), "-T", s.sshTarget(), "--", script)
	share, err := startProjectTransport(cmd, verified, owner)
	if err != nil {
		return errors.New("无法建立基础共享连接，请检查环境控制通道")
	}
	return s.adoptBaseShare(ctx, share, s.shareProbe(ctx, root, probe, challenge))
}

func (s *Server) adoptBaseShare(ctx context.Context, share *projectShare, ready func() bool) error {
	if share.waitReady(ctx, ready) {
		s.mu.Lock()
		if !s.closing && ctx.Err() == nil {
			s.baseShare = share
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
	}
	share.close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("基础共享连接已结束，请检查目录和挂载状态")
}
