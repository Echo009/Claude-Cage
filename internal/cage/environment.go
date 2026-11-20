package cage

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sylvinus/agent-vm/internal/mounts"
	"github.com/sylvinus/agent-vm/internal/paths"
	"github.com/sylvinus/agent-vm/internal/vmname"
)

type EnvironmentRecord struct {
	Directory         string `json:"directory"`
	IdentityDirectory string `json:"identity_directory,omitempty"`
}

func LoadEnvironmentRecord(profile string) (EnvironmentRecord, error) {
	var saved EnvironmentRecord
	data, err := os.ReadFile(filepath.Join(profile, "environment.json"))
	if errors.Is(err, os.ErrNotExist) {
		return saved, nil
	}
	if err != nil {
		return saved, err
	}
	if json.Unmarshal(data, &saved) != nil || !filepath.IsAbs(saved.Directory) ||
		saved.IdentityDirectory != "" && !filepath.IsAbs(saved.IdentityDirectory) {
		return saved, errors.New("环境工作目录记录无效，请保留原配置并导出诊断记录")
	}
	return saved, nil
}

// DefaultEnvironmentDir keeps download transfers outside the default profile,
// including independent profiles stored below that profile's directory. When
// that sibling path cannot be mounted by Lima (for example because the user's
// home directory contains whitespace), it selects a space-free fallback path.
func DefaultEnvironmentDir(profile string) string {
	return EnvironmentDirCandidates(profile)[0]
}

// EnvironmentDirCandidates returns preferred transfer directory locations for
// profile in priority order. When the standard sibling "<profile>-downloads"
// is mountable by Lima, it is the sole candidate; otherwise space-free
// fallback locations (beside custom storage, then platform persistent roots)
// are returned.
func EnvironmentDirCandidates(profile string) []string {
	return environmentDirCandidates(profile, runtime.GOOS, os.Getenv, os.TempDir())
}

func primaryEnvironmentDir(profile string) string {
	path := filepath.Clean(profile) + "-downloads"
	if home, err := os.UserHomeDir(); err == nil {
		defaultProfile := filepath.Join(home, ".claude-cage")
		if !paths.Equal(profile, defaultProfile) && StorageContains(defaultProfile, profile) {
			if relative, err := filepath.Rel(defaultProfile, profile); err == nil {
				path = filepath.Join(defaultProfile+"-downloads", relative)
			}
		}
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

func isMountableEnvironmentPath(path string) bool {
	if path == "" {
		return false
	}
	check := path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		check = real
	} else if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		check = filepath.Join(parent, filepath.Base(path))
	}
	_, bad := mounts.Unmountable(paths.Host(check))
	return !bad
}

func environmentDirCandidates(profile, goos string, getenv func(string) string, tempDir string) []string {
	primary := primaryEnvironmentDir(profile)
	if isMountableEnvironmentPath(primary) {
		return []string{primary}
	}
	sum := sha256.Sum256([]byte(paths.Fold(paths.Host(filepath.Clean(profile)))))
	tag := fmt.Sprintf("claude-cage-downloads-%x", sum[:6])
	private := []string{profile}
	storageDir := ""
	if r, err := readStorageRecord(profile); err == nil {
		if r.Directory != "" {
			storageDir = r.Directory
			private = append(private, r.Directory)
		}
		private = append(private, r.Backups...)
	}
	home, _ := os.UserHomeDir()
	refs := mounts.Refs(paths.Host(home), "", paths.Host(profile))
	var candidates []string
	add := func(cand string) {
		if cand == "" {
			return
		}
		if goos == runtime.GOOS {
			cand = filepath.Clean(cand)
			if !isMountableEnvironmentPath(cand) {
				return
			}
		} else {
			if _, bad := mounts.Unmountable(paths.Host(cand)); bad {
				return
			}
		}
		for _, p := range private {
			if StoragePathsOverlap(cand, p) {
				return
			}
		}
		if _, cred := mounts.CredentialLocation(paths.Host(cand), refs); cred {
			return
		}
		for _, existing := range candidates {
			if paths.Equal(paths.Host(existing), paths.Host(cand)) {
				return
			}
		}
		candidates = append(candidates, cand)
	}
	if storageDir != "" {
		cleanStorage := filepath.Clean(storageDir)
		if filepath.Dir(cleanStorage) != cleanStorage {
			add(cleanStorage + "-downloads")
		}
	}
	for _, root := range fallbackEnvironmentRoots(goos, getenv, tempDir) {
		if root == "" {
			continue
		}
		hostRoot := paths.Host(root)
		if !paths.IsAbs(hostRoot) {
			continue
		}
		if goos == runtime.GOOS {
			if real, err := filepath.EvalSymlinks(root); err == nil {
				root = real
			}
			add(filepath.Join(root, tag))
		} else if goos == "windows" {
			add(strings.TrimRight(root, `\/`) + `\` + tag)
		} else {
			add(strings.TrimRight(root, "/") + "/" + tag)
		}
	}
	if len(candidates) == 0 {
		return []string{primary}
	}
	return candidates
}

func fallbackEnvironmentRoots(goos string, getenv func(string) string, tempDir string) []string {
	switch goos {
	case "windows":
		var roots []string
		if pd := strings.TrimSpace(getenv("ProgramData")); pd != "" {
			roots = append(roots, pd)
		}
		if pub := strings.TrimSpace(getenv("PUBLIC")); pub != "" {
			roots = append(roots, strings.TrimRight(pub, `\/`)+`\Downloads`)
		}
		if tempDir != "" {
			roots = append(roots, tempDir)
		}
		return roots
	case "darwin":
		return []string{"/Users/Shared", "/var/tmp", tempDir}
	default:
		return []string{"/var/tmp", tempDir}
	}
}

// EnvironmentDir is the internal transfer directory, independent of the selected
// project. Existing records and VM names retain their legacy paths.
func EnvironmentDir(profile string) string {
	if saved, err := LoadEnvironmentRecord(profile); err == nil && saved.Directory != "" {
		return saved.Directory
	}
	// CLI and desktop upgrades must retain the same existing virtual disk.
	var legacy struct {
		Workspace string `json:"workspace"`
	}
	if b, err := os.ReadFile(filepath.Join(profile, "workbench.json")); err == nil && json.Unmarshal(b, &legacy) == nil && filepath.IsAbs(legacy.Workspace) {
		if _, err := os.Stat(filepath.Join(profile, "state", "lima", InstanceName(profile, legacy.Workspace), "lima.yaml")); err == nil {
			return legacy.Workspace
		}
	}
	previous := filepath.Clean(profile) + "-workspace"
	if _, err := os.Stat(filepath.Join(profile, "state", "lima", InstanceName(profile, previous), "lima.yaml")); err == nil {
		return previous
	}
	return DefaultEnvironmentDir(profile)
}

func EnvironmentIdentityDir(profile string) string {
	if saved, err := LoadEnvironmentRecord(profile); err == nil && saved.IdentityDirectory != "" {
		return saved.IdentityDirectory
	}
	return EnvironmentDir(profile)
}

// InstanceName is shared by the controller and each Cage CLI subprocess.
// It uses the same spelling as the CLI's AbsDir, including Windows drives.
func InstanceName(profile, workspace string) string {
	if saved, err := LoadEnvironmentRecord(profile); err == nil && saved.IdentityDirectory != "" &&
		paths.Equal(paths.Host(filepath.Clean(workspace)), paths.Host(filepath.Clean(saved.Directory))) {
		workspace = saved.IdentityDirectory
	}
	home := filepath.Join(profile, "state", "lima")
	_, err := os.Stat(filepath.Join(profile, locationFile))
	logical := err == nil
	if logical {
		if real, e := filepath.EvalSymlinks(profile); e == nil {
			home = filepath.Join(real, "state", "lima")
		}
	}
	dir := paths.Host(filepath.Clean(workspace))
	expected := vmname.HomeLimit(home, logical).Name(dir)
	if _, err := os.Stat(filepath.Join(home, expected)); err == nil {
		return expected
	}
	// A profile restored from a different path can contain an instance made
	// under a previous socket limit. Only accept a unique, valid truncation
	// of this exact workspace's name, confirmed by a persistent Lima config.
	entries, _ := os.ReadDir(home)
	var old string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !strings.HasSuffix(name, expected[len(expected)-9:]) || vmname.Limit(len(name)).Name(dir) != name {
			continue
		}
		if _, err := os.Stat(filepath.Join(home, name, "lima.yaml")); err != nil {
			continue
		}
		if old != "" {
			return expected
		}
		old = name
	}
	if old != "" {
		return old
	}
	return expected
}
