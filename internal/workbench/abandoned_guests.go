package workbench

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sylvinus/agent-vm/internal/cage"
	"github.com/sylvinus/agent-vm/internal/diagnostics"
	"github.com/sylvinus/agent-vm/internal/guestos"
	"github.com/sylvinus/agent-vm/internal/host"
	"github.com/sylvinus/agent-vm/internal/hostimage"
)

// abandonedGuestData lists, per guest system Cage no longer runs, the profile
// entries such a guest left behind. Entries are glob patterns relative to the
// profile directory.
var abandonedGuestData = []struct {
	system   string
	patterns []string
}{
	{"macos", []string{"macos-guest.json", filepath.Join("state", "lima", "mac"), filepath.Join("state", "guest-media", "macos")}},
	{"windows", []string{"windows-guest.json", filepath.Join("state", "windows-*")}},
	{"ubuntu", []string{filepath.Join("state", "guest-media", "ubuntu-*")}},
}

// abandonedGuestName maps a guest system ID to its name in abandoned_guests.
func abandonedGuestName(system string) string {
	switch {
	case system == guestos.MacOS:
		return "macos"
	case system == guestos.Windows11:
		return "windows"
	case hostimage.AbandonedLinux(system):
		return "ubuntu"
	}
	return ""
}

// abandonedGuestSystem reports whether a requested guest system is one Cage
// no longer installs or starts.
func abandonedGuestSystem(system string) bool {
	return abandonedGuestName(system) != ""
}

// abandonedGuests reports which no longer supported guest systems still have
// data in the profile. It only checks existence: the files stay where they
// are so the user can export or remove them deliberately.
func abandonedGuests(profile string) []string {
	found := []string{}
	for _, guest := range abandonedGuestData {
		for _, pattern := range guest.patterns {
			if matches, _ := filepath.Glob(filepath.Join(profile, pattern)); len(matches) != 0 {
				found = append(found, guest.system)
				break
			}
		}
	}
	return found
}

// abandonedGuestList also names the system of an installation that an earlier
// version recorded but can no longer continue, and of an existing environment
// that was created from a system Cage no longer runs.
func (s *Server) abandonedGuestList() []string {
	found := abandonedGuests(s.profile)
	systems := []string{hostimage.AbandonedEnvironment(filepath.Join(s.profile, "state"))}
	if pending, err := guestos.LoadInstallation(s.profile); err == nil && pending != nil {
		systems = append(systems, pending.System)
	}
	for _, system := range systems {
		if name := abandonedGuestName(system); name != "" && !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return found
}

func abandonedGuestMessage(system string) string {
	name := "所选"
	switch system {
	case "macos":
		name = "macOS"
	case "windows", "windows-11":
		name = "Windows"
	case "ubuntu", "ubuntu-22.04", "ubuntu-24.04":
		name = "Ubuntu"
	}
	return "Cage 已不再支持 " + name + " 客机，现在只提供 Debian 环境；原有客机数据仍保留在数据目录中，未被改动。"
}

func abandonedLinuxArchiveMessage(system string) string {
	return abandonedGuestMessage(system) + "如需在当前配置中创建新的 Debian 13 环境，请先在工作台首页点击「保留旧 Ubuntu 数据并创建 Debian 13 环境」，或调用 environment.archive-abandoned 将旧环境完整归档。"
}

// archivableAbandonedLinuxSystem names the blocking unsupported Linux guest
// system (such as ubuntu-22.04 or ubuntu-24.04) that can be non-destructively
// archived so this profile can create a fresh Debian 13 environment.
func (s *Server) archivableAbandonedLinuxSystem() string {
	if system := hostimage.AbandonedEnvironment(filepath.Join(s.profile, "state")); system != "" {
		return system
	}
	if pending, err := guestos.LoadInstallation(s.profile); err == nil && pending != nil && hostimage.AbandonedLinux(pending.System) {
		return pending.System
	}
	return ""
}

type abandonedLinuxArchiveResult struct {
	Archived     bool     `json:"archived"`
	System       string   `json:"system"`
	ArchiveDir   string   `json:"archive_dir"`
	MovedEntries []string `json:"moved_entries"`
}

type abandonedLinuxArchiveManifest struct {
	Version    int      `json:"version"`
	System     string   `json:"system"`
	ArchivedAt string   `json:"archived_at"`
	Entries    []string `json:"entries"`
}

func createAbandonedArchiveDir(stateDir, system string) (string, error) {
	root := filepath.Join(stateDir, "abandoned-archives")
	if err := host.EnsurePrivateDir(root); err != nil {
		return "", err
	}
	base := fmt.Sprintf("%s-%s", system, time.Now().UTC().Format("20060102-150405"))
	for i := 0; i < 100; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		dir := filepath.Join(root, name)
		err := os.Mkdir(dir, 0700)
		if err == nil {
			if permErr := host.EnsurePrivateDir(dir); permErr != nil {
				_ = os.Remove(dir)
				return "", permErr
			}
			return dir, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("无法创建旧环境归档目录，请稍后重试")
}

func copyPrivateFileDurable(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := host.EnsurePrivateDir(filepath.Dir(dst)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".archive-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := host.ProtectFile(tmpName); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	verify, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(verify, data) {
		return errors.New("归档校验失败，原文件已保留")
	}
	return nil
}

func (s *Server) archiveAbandonedLinux(w http.ResponseWriter, r *http.Request) {
	if !s.hasTrustedView(r) || !s.localVMStorage() {
		http.Error(w, "请在本机 Cage 窗口归档旧环境", http.StatusForbidden)
		return
	}
	if r.ContentLength != 0 {
		var body struct{}
		if !readJSON(w, r, &body) {
			return
		}
	}
	if !s.op.TryLock() {
		http.Error(w, errJobBusy.Error(), http.StatusConflict)
		return
	}
	defer s.op.Unlock()
	if s.busy() {
		http.Error(w, "环境操作仍在进行，请等待完成后继续", http.StatusConflict)
		return
	}
	if s.vmRunning() {
		http.Error(w, "请先停止当前运行的环境后再归档旧系统数据", http.StatusConflict)
		return
	}
	if err := s.requireStorageReady(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	lease, _, err := cage.AcquireStorageUse(s.profile)
	if err != nil {
		requestError(w, err)
		return
	}
	defer lease.Close()

	system := s.archivableAbandonedLinuxSystem()
	if system == "" {
		http.Error(w, "当前环境没有需要归档的旧 Ubuntu 客机", http.StatusConflict)
		return
	}

	stateDir := filepath.Join(s.profile, "state")
	archiveDir, err := createAbandonedArchiveDir(stateDir, system)
	if err != nil {
		requestError(w, fmt.Errorf("创建旧环境归档目录失败：%w", err))
		return
	}

	type archivedEntry struct {
		src, dst, rel string
		copied        bool
	}
	var moved []archivedEntry

	rollback := func() {
		allRestored := true
		for i := len(moved) - 1; i >= 0; i-- {
			item := moved[i]
			if item.copied {
				if err := copyPrivateFileDurable(item.dst, item.src); err != nil {
					allRestored = false
					continue
				}
				_ = os.Remove(item.dst)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(item.src), 0700); err != nil {
				allRestored = false
				continue
			}
			if err := os.Rename(item.dst, item.src); err != nil {
				allRestored = false
			}
		}
		if allRestored {
			_ = os.RemoveAll(archiveDir)
		} else {
			diagnostics.Log("warn", "environment", "abandoned guest archive rollback incomplete; archive retained")
		}
	}

	moveSameVolume := func(src, rel string) error {
		if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		dst := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := host.EnsurePrivateDir(filepath.Dir(dst)); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		moved = append(moved, archivedEntry{src: src, dst: dst, rel: rel})
		return nil
	}

	moveCrossVolumeFile := func(src, rel string) error {
		if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		dst := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := host.EnsurePrivateDir(filepath.Dir(dst)); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err == nil {
			moved = append(moved, archivedEntry{src: src, dst: dst, rel: rel})
			return nil
		}
		if err := copyPrivateFileDurable(src, dst); err != nil {
			return err
		}
		if err := os.Remove(src); err != nil {
			return err
		}
		moved = append(moved, archivedEntry{src: src, dst: dst, rel: rel, copied: true})
		return nil
	}

	fail := func(err error) {
		rollback()
		requestError(w, fmt.Errorf("归档旧 Ubuntu 环境失败，原有数据已保留：%w", err))
	}

	mediaDir := filepath.Join(stateDir, "guest-media")
	for _, name := range []string{"host-system.yaml", "host-system-source.json"} {
		if err := moveSameVolume(filepath.Join(mediaDir, name), "guest-media/"+name); err != nil {
			fail(err)
			return
		}
	}
	ubuntuMedia, err := filepath.Glob(filepath.Join(mediaDir, "ubuntu-*"))
	if err != nil {
		fail(err)
		return
	}
	slices.Sort(ubuntuMedia)
	for _, match := range ubuntuMedia {
		if err := moveSameVolume(match, "guest-media/"+filepath.Base(match)); err != nil {
			fail(err)
			return
		}
	}

	limaDir := filepath.Join(stateDir, "lima")
	if entries, err := os.ReadDir(limaDir); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "_") || name == "mac" {
				continue
			}
			if err := moveSameVolume(filepath.Join(limaDir, name), "lima/"+name); err != nil {
				fail(err)
				return
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fail(err)
		return
	}

	for _, marker := range []string{".agent-vm-base-version", ".agent-vm-base-built-by"} {
		if err := moveSameVolume(filepath.Join(stateDir, marker), marker); err != nil {
			fail(err)
			return
		}
	}

	if pending, err := guestos.LoadInstallation(s.profile); err != nil {
		fail(err)
		return
	} else if pending != nil && hostimage.AbandonedLinux(pending.System) {
		if err := moveCrossVolumeFile(filepath.Join(s.profile, "guest-install.json"), "guest-install.json"); err != nil {
			fail(err)
			return
		}
	}

	entryNames := make([]string, 0, len(moved))
	for _, item := range moved {
		entryNames = append(entryNames, item.rel)
	}
	manifest := abandonedLinuxArchiveManifest{
		Version:    1,
		System:     system,
		ArchivedAt: time.Now().UTC().Format(time.RFC3339),
		Entries:    entryNames,
	}
	if err := writePrivate(filepath.Join(archiveDir, "manifest.json"), manifest); err != nil {
		fail(err)
		return
	}

	_ = diagnostics.New(s.profile).Record("info", "environment", fmt.Sprintf("archived abandoned %s guest (%d entries)", system, len(entryNames)))
	jsonReply(w, abandonedLinuxArchiveResult{
		Archived:     true,
		System:       system,
		ArchiveDir:   archiveDir,
		MovedEntries: entryNames,
	})
}
