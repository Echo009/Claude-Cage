//go:build linux || darwin || windows

package reversesshfs

import (
	"os"

	"github.com/pkg/sftp"
)

// ProjectCreation binds a desktop copy to the entry actually created by
// this SFTP stream. A guest reply and a matching temporary name are not
// sufficient: the name could have been removed and reused during the copy.
type ProjectCreation struct {
	owner *ProjectEntries
	h     *rootedHandlers
	rel   string
	first *os.File
	seen  bool
}

func (p *ProjectEntries) ExpectCreation(rel string) (*ProjectCreation, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	h := p.h
	if h == nil || h.readonly || !validEntry(rel) || rel == "." {
		return nil, os.ErrPermission
	}
	h.entries.Lock()
	defer h.entries.Unlock()
	if len(h.pending) >= 32 || h.pending[rel] != nil {
		return nil, os.ErrPermission
	}
	if h.pending == nil {
		h.pending = make(map[string]*ProjectCreation)
	}
	item := &ProjectCreation{owner: p, h: h, rel: rel}
	h.pending[rel] = item
	return item, nil
}

func (h *rootedHandlers) createDirectory(r *sftp.Request) error {
	err := h.mkdir(r)
	if err == nil && len(h.pending) > 0 {
		h.created(r.Filepath, nil)
	}
	return err
}

// Caller holds entries. Keep the original object live until publication or
// cancellation, even if a later request unlinks it and reuses its name.
func (h *rootedHandlers) created(name string, file *os.File) {
	rel, err := h.rel(name)
	item := h.pending[rel]
	if err != nil || item == nil || item.seen {
		return
	}
	item.seen = true
	current := item.open()
	if current == nil {
		return
	}
	if file != nil && sameEntry(current, file) == nil {
		current.Close()
		return
	}
	item.first = current
}

func (c *ProjectCreation) open() *os.File {
	confined := rootedHandlers{rootedSys: c.h.rootedSys, cloud: true}
	f, _ := confined.cloudOpenRead(c.rel)
	return f
}

func sameEntry(a, b *os.File) os.FileInfo {
	left, err := a.Stat()
	if err != nil {
		return nil
	}
	right, err := b.Stat()
	if err != nil || !os.SameFile(left, right) {
		return nil
	}
	return left
}

// Match returns the metadata of the original creation if the name still identifies it.
func (c *ProjectCreation) Match(version string) os.FileInfo {
	c.owner.mu.RLock()
	defer c.owner.mu.RUnlock()
	if c.owner.h != c.h || version == "" {
		return nil
	}
	c.h.entries.Lock()
	defer c.h.entries.Unlock()
	if c.first == nil || c.h.entryVersion(c.rel) != version {
		return nil
	}
	current := c.open()
	if current == nil {
		return nil
	}
	defer current.Close()
	return sameEntry(c.first, current)
}

// Close releases the observation only. Never unlink a user-writable name.
func (c *ProjectCreation) Close() {
	c.h.entries.Lock()
	defer c.h.entries.Unlock()
	if c.h.pending[c.rel] == c {
		delete(c.h.pending, c.rel)
	}
	if c.first != nil {
		c.first.Close()
		c.first = nil
	}
}
