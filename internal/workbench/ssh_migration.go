package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/controlapi"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

func (s *Server) migrationPlugin() (string, error) {
	const name = "environment-import"
	manifest, ok := s.hostViewManifest(name)
	dir := filepath.Join(s.hostViewProfile(), "plugins", name)
	root, rootErr := os.Lstat(dir)
	script, err := os.Lstat(filepath.Join(dir, "transfer.py"))
	if !ok || manifest.Kind != hostbridge.KindHost || rootErr != nil || root.Mode().Type() != os.ModeDir || err != nil || !script.Mode().IsRegular() {
		return "", errors.New("请先更新并启用支持 SSH 的容器迁移插件。")
	}
	return dir, nil
}

// Pass data on private pipes only. Never copy a helper's stdout or stderr
// into a diagnostic or a page response.
func (s *Server) runMigration(ctx context.Context, dir, action string, input io.Reader, output any) error {
	cmd, err := hostbridge.PythonHelper(ctx, dir, "transfer.py", action, s.exe)
	if err != nil {
		return errors.New("无法启动容器迁移插件，请检查 Python 3。")
	}
	cmd.Stdin = input
	raw, err := cmd.Output()
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, output) != nil {
		return errors.New("迁移插件未返回有效结果，请核对账号状态。")
	}
	return nil
}

func (s *Server) prepareSSHMigration(ctx context.Context, selection desktopclient.MigrationSelection) (*desktopclient.PreparedMigration, error) {
	dir, err := s.migrationPlugin()
	if err != nil {
		return nil, err
	}
	input, err := json.Marshal(selection)
	if err != nil {
		return nil, err
	}
	var data desktopclient.PreparedMigration
	// Let the helper's finally block restore any windows closed for the snapshot
	// even when the originating page disappears.
	if err = s.runMigration(context.WithoutCancel(ctx), dir, "prepare", bytes.NewReader(input), &data); err != nil {
		return nil, err
	}
	if data.Error != "" {
		return nil, errors.New(data.Error)
	}
	if data.Summary.Label == "" || len(data.Transfer) == 0 || len(data.Transfer) > controlapi.SSHImportLimit {
		return nil, errors.New("账号迁移包无效或超出大小限制。")
	}
	data.Summary.Number = selection.Number
	return &data, nil
}

func (s *Server) receiveSSHMigration(w http.ResponseWriter, r *http.Request) {
	if !s.endpoint().HasRemoteDesktopView(r) || desktopclient.RequestInitiator(r) != desktopclient.JobInitiatorDesktop {
		http.Error(w, "请通过 SSH 桌面连接导入", 403)
		return
	}
	dir, err := s.migrationPlugin()
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	s.mu.Lock()
	ready := s.ready && !s.closing && !s.networkPaused && s.networkOpenLocked(time.Now())
	s.mu.Unlock()
	if !ready {
		http.Error(w, "请先启动远端容器并通过网络检查。", 409)
		return
	}
	if r.Method == http.MethodGet {
		jsonReply(w, map[string]bool{"ready": true})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, controlapi.SSHImportLimit))
	if err != nil || !json.Valid(raw) {
		http.Error(w, "无法读取迁移包", 400)
		return
	}
	defer clear(raw)
	var result desktopclient.MigrationResult
	if err = s.runMigration(r.Context(), dir, "receive", bytes.NewReader(raw), &result); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	jsonReply(w, result)
}
