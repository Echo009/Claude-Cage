package workbench

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
)

// Keep reclaim separate from allocation saves: the old resources endpoint
// interprets a request with no allocation as an instruction to restart.
func (s *Server) memoryReclaim(w http.ResponseWriter, r *http.Request) {
	s.handleMemoryReclaim(w, r, runtime.GOOS)
}

func (s *Server) handleMemoryReclaim(w http.ResponseWriter, r *http.Request, goos string) {
	var in struct {
		Mode      *string `json:"mode"`
		Release   *bool   `json:"release"`
		RequestID *string `json:"request_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if (in.Mode == nil) == (in.Release == nil) || (in.Release != nil && !*in.Release) {
		http.Error(w, "请单独选择回收模式或请求一次内存回收。", http.StatusBadRequest)
		return
	}
	var raw [8]byte
	if in.RequestID != nil {
		id := *in.RequestID
		if in.Release == nil || len(id) != hex.EncodedLen(len(raw)) {
			http.Error(w, "无法提交内存回收请求。", http.StatusBadRequest)
			return
		}
		if _, err := hex.Decode(raw[:], []byte(id)); err != nil || hex.EncodeToString(raw[:]) != id {
			http.Error(w, "无法提交内存回收请求。", http.StatusBadRequest)
			return
		}
	}
	if !s.op.TryLock() {
		if in.Release != nil {
			s.reclaimLockContended.Store(true)
			w.Header().Set("X-Cage-Recovery", reclaimOperationBusy)
		}
		http.Error(w, "另一个操作仍在进行，请稍候", http.StatusConflict)
		return
	}
	defer s.op.Unlock()
	dir := s.instanceDir()
	if containerenv.Configured(s.profile) || !cage.VZMemoryControl(goos, dir) {
		http.Error(w, "此环境不支持内存回收设置。", http.StatusBadRequest)
		return
	}
	if in.Mode != nil {
		mode, valid := cage.ParseMemoryReclaimMode(*in.Mode)
		if !valid {
			http.Error(w, "无效的内存回收模式。", http.StatusBadRequest)
			return
		}
		if err := writePrivate(cage.MemoryReclaimPath(s.configPath), map[string]cage.MemoryReclaimMode{"mode": mode}); err != nil {
			http.Error(w, "保存内存回收模式失败。", http.StatusInternalServerError)
			return
		}
		jsonReply(w, map[string]any{"ok": true, "mode": mode})
		return
	}
	if !s.vmRunning() || cage.LoadMemoryReclaimMode(s.configPath) != cage.MemoryReclaimManual {
		// Another window can switch the mode away and back between two
		// samples: a later read showing manual mode outdates this refusal.
		w.Header().Set("X-Cage-Recovery", reclaimModeRequired)
		http.Error(w, "请在环境运行时选择手动回收。", http.StatusConflict)
		return
	}
	// The hostagent reads mode changes at sample time. An old or stale
	// agent must never accept work for a future instance.
	status, err := cage.ReadResourceStatus(dir)
	now := time.Now()
	age := now.Sub(status.ObservedAt)
	if err != nil || !runningAgentSample(dir, status) || status.Error != "" || status.Guest == nil || age < -5*time.Second || age > 10*time.Second ||
		status.Reclaim == nil || status.Reclaim.Mode != cage.MemoryReclaimManual ||
		status.Reclaim.Active || status.Reclaim.RestorePending {
		// Windows tell the refusals apart by code, never by the translated
		// text: this one is outdated by the next sample of the running agent.
		w.Header().Set("X-Cage-Recovery", reclaimWaitSample)
		http.Error(w, "请等待当前回收结束或新的内存采样。", http.StatusConflict)
		return
	}
	var id string
	if in.RequestID == nil {
		// Older clients rely on the server to assign the ID.
		id, err = cage.RequestMemoryRelease(dir, now)
	} else {
		if *in.RequestID == status.Reclaim.Request {
			http.Error(w, "无法提交内存回收请求。", http.StatusBadRequest)
			return
		}
		id, err = cage.RequestMemoryReleaseWithID(dir, now, raw)
	}
	if errors.Is(err, cage.ErrMemoryReleasePending) {
		w.Header().Set("X-Cage-Recovery", reclaimRequestPending)
		http.Error(w, "已有内存回收请求等待处理。", http.StatusConflict)
		return
	}
	if errors.Is(err, cage.ErrMemoryReleaseInvalid) {
		w.Header().Set("X-Cage-Recovery", reclaimRequestInvalid)
		http.Error(w, reclaimRequestInvalidMessage, http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "无法提交内存回收请求。", http.StatusInternalServerError)
		return
	}
	// Request IDs carry no order. Name the latest request published before
	// this one was accepted, so that a window that has not yet seen it can
	// still tell it from a newer one. The agent publishes a result before
	// releasing its reservation, so a result published after the check above
	// is already in the status file.
	previous := status.Reclaim.Request
	if after, err := cage.ReadResourceStatus(dir); err == nil && after.PID == status.PID && after.Reclaim != nil && after.Reclaim.Request != id {
		previous = after.Reclaim.Request
	}
	jsonReply(w, map[string]any{"ok": true, "request": id, "previous": previous})
}

// X-Cage-Recovery codes of a refused release.
const (
	reclaimOperationBusy  = "memory-reclaim-busy"
	reclaimWaitSample     = "memory-reclaim-sample"
	reclaimRequestPending = "memory-reclaim-pending"
	reclaimModeRequired   = "memory-reclaim-mode"
	// The reservation's name is taken by a directory, a link or an entry
	// that cannot be inspected. It is reported, never removed or followed.
	reclaimRequestInvalid = "memory-reclaim-invalid"
)

const reclaimRequestInvalidMessage = "内存回收请求记录异常，暂时无法释放内存。异常解除后会自动恢复；若持续出现，请在设置中导出诊断包。"

// A successful resource read says nothing about the operation lock. Only
// probe after a refused click so routine polling doesn't compete for s.op.
func (s *Server) reclaimBlocker(dir string) string {
	if s.reclaimLockContended.Load() {
		if !s.op.TryLock() {
			return reclaimOperationBusy
		}
		s.reclaimLockContended.Store(false)
		s.op.Unlock()
	}
	pending, err := cage.MemoryReleasePending(dir)
	switch {
	case err != nil:
		return reclaimRequestInvalid
	case pending:
		return reclaimRequestPending
	}
	return ""
}

// runningAgentSample reports whether the hostagent recorded for the running
// instance wrote status. It records the instance and samples resources in
// the same process. After a quick restart the previous agent's last sample
// stays within the freshness window for a few seconds; it must neither
// authorize a request nor speak for the new agent.
func runningAgentSample(dir string, status cage.ResourceStatus) bool {
	f, err := os.Open(filepath.Join(dir, "cage-running.json"))
	if err != nil {
		return false
	}
	defer f.Close()
	var record struct {
		PID int `json:"pid"`
	}
	return json.NewDecoder(io.LimitReader(f, 4096)).Decode(&record) == nil && record.PID > 0 && record.PID == status.PID
}
