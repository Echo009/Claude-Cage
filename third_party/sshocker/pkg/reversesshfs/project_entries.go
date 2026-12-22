//go:build linux || darwin || windows

package reversesshfs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ProjectEntries belongs to a single live SFTP export. The desktop can
// identify an entry and request an exclusive rename in its current parent.
// Neither operation accepts an absolute path or follows a symlink.
type ProjectEntries struct {
	mu sync.RWMutex
	h  *rootedHandlers
}

func (p *ProjectEntries) set(h *rootedHandlers) {
	p.mu.Lock()
	p.h = h
	p.mu.Unlock()
}

func (p *ProjectEntries) Serve(transport io.ReadWriteCloser, directory string, owner *Owner) error {
	return serveConfined(transport, directory, false, nil, owner, p.set)
}

// LocalProjectPath is a preflight for desktop actions, not a grant. Check
// mount metadata before opening a path that might trigger a remote mount.
// The caller must still check the pinned root and walk without following links.
func LocalProjectPath(directory string) bool {
	return filepath.IsAbs(directory) && filepath.Clean(directory) == directory &&
		filepath.Dir(directory) != directory && !strings.ContainsRune(directory, 0) && localProjectPath(directory)
}

// Check the path's current binding against the descriptor that SFTP owns.
// A renamed or replaced export must never reveal its replacement.
func (p *ProjectEntries) Matches(directory string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	h := p.h
	if h == nil || h.guardRoot != directory || !LocalProjectPath(directory) || !h.rootAvailable() {
		return false
	}
	current, err := openCloudRoot(directory)
	if err != nil {
		return false
	}
	defer current.close()
	before := h.entryVersion(".")
	after := (&rootedHandlers{cloud: true, rootedSys: current}).entryVersion(".")
	return before != "" && before == after
}

func validEntry(rel string) bool {
	return fs.ValidPath(rel) && !strings.ContainsAny(rel, "\\\x00") && writableName(rel)
}

// Version detects replacement of the item or its parent between selection
// and a desktop action. It is not a capability: the caller must check the
// current window and grant, independently of this value.
func (p *ProjectEntries) Version(rel string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.h == nil || !validEntry(rel) {
		return ""
	}
	return p.h.entryVersion(rel)
}

func entryVersion(rel, parent, entry string) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s", rel, parent, entry)))
	return hex.EncodeToString(digest[:16])
}

func (p *ProjectEntries) Rename(rel, name, expected string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	h := p.h
	if h == nil || h.readonly || rel == "." || !validEntry(rel) || name == "." || !validEntry(name) || strings.Contains(name, "/") ||
		expected == "" {
		return os.ErrPermission
	}
	h.entries.Lock()
	defer h.entries.Unlock()
	return h.renameEntry(rel, name, expected)
}
