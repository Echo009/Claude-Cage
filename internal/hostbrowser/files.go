package hostbrowser

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/google/uuid"
)

// Files joins a browser session to the workbench's authenticated file picker
// and Save As routes. Paths are generated here, never taken from the page.
// Only the event loop talks to Gecko. HTTP uploads need not block that loop.
type Files struct {
	mu           sync.Mutex
	dir, chooser string
	limit        int
	paths        []string
	completed    map[string]string
}

func (f *Files) init(scratch string) (string, error) {
	root, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "downloads")
	if err = os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dir = dir
	f.completed = make(map[string]string)
	return dir, nil
}

func (f *Files) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dir, f.chooser, f.completed, f.paths = "", "", nil, nil
}

func (f *Files) begin(multiple bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chooser = uuid.NewString()
	f.limit = 1
	if multiple {
		f.limit = 100
	}
	return f.chooser
}

func (f *Files) HasUpload(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return id != "" && id == f.chooser
}

var errChooserClosed = errors.New("上传窗口已关闭，请重新点击网页上传按钮")

func (f *Files) Stage(id, name string, src io.Reader) error {
	if !desktopclient.BrowserFileName(name) || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return errors.New("文件名无效")
	}
	f.mu.Lock()
	valid := id != "" && id == f.chooser && len(f.paths) < f.limit
	dir := f.dir
	f.mu.Unlock()
	if !valid {
		return errChooserClosed
	}
	// Different selections may have the same base name. Preserve both names.
	temp, err := os.MkdirTemp(dir, "input-")
	if err != nil {
		return errors.New("无法暂存所选文件")
	}
	path := filepath.Join(temp, name)
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_, err = io.Copy(dst, src)
		if e := dst.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		_ = os.RemoveAll(temp)
		return errors.New("无法暂存所选文件")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.chooser != id || len(f.paths) >= f.limit {
		_ = os.RemoveAll(temp)
		return errChooserClosed
	}
	f.paths = append(f.paths, path)
	return nil
}

func (f *Files) end(id string, accept bool) []string {
	f.mu.Lock()
	if id == "" || id != f.chooser {
		f.mu.Unlock()
		return nil
	}
	paths := f.paths
	f.paths, f.chooser = nil, ""
	f.mu.Unlock()
	if !accept {
		for _, path := range paths {
			_ = os.RemoveAll(filepath.Dir(path))
		}
		return nil
	}
	// A document can read its File objects again until the session ends.
	return paths
}

func (f *Files) Download(id string) (desktopclient.BrowserDownloadInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name, ok := f.completed[id]
	if !ok {
		return desktopclient.BrowserDownloadInfo{}, false
	}
	return desktopclient.BrowserDownloadInfo{ID: id, Name: name, Path: filepath.Join(f.dir, id), State: "temporary"}, true
}

type chooser struct {
	ID                       string `json:"id"`
	Multiple                 bool   `json:"multiple"`
	tab                      *tab
	execution, object, frame string
	query                    int
}

func (s *session) openChooser(t *tab, execution, object string) {
	frame := t.contexts[execution]
	if t != s.active || !s.visible || frame == "" || object == "" || s.chooser != nil {
		return
	}
	c := &chooser{tab: t, frame: frame, execution: execution, object: object}
	c.query = s.call(t, "Runtime.callFunction", fields{"executionContextId": execution, "functionDeclaration": "e => e.webkitdirectory ? 'directory' : e.multiple ? 'multiple' : 'single'", "args": []fields{{"objectId": object}}, "returnByValue": true})
	s.chooser = c
}

func (s *session) chooserReady(kind string) {
	c := s.chooser
	if kind != "multiple" && kind != "single" {
		s.finishChooser(false)
		s.notice("file")
		return
	}
	c.Multiple = kind == "multiple"
	c.ID = s.files.begin(c.Multiple)
}

func (s *session) finishChooser(accept bool) {
	c := s.chooser
	s.chooser = nil
	paths := s.files.end(c.ID, accept)
	if len(paths) > 0 {
		s.fileRequest = s.call(c.tab, "Page.setFileInputFiles", fields{"frameId": c.frame, "objectId": c.object, "files": paths})
	}
	s.call(c.tab, "Runtime.disposeObject", fields{"executionContextId": c.execution, "objectId": c.object})
}

func (s *session) download(ev event) {
	p := &ev.Params
	if !desktopclient.BrowserFileID.MatchString(p.UUID) {
		return
	}
	if ev.Method == "Browser.downloadCreated" {
		// Attachment responses have no document load event to stop the spinner.
		for _, t := range s.tabs {
			if t.frame == p.FrameID && t.Loading {
				t.abort(false)
				break
			}
		}
		name := p.SuggestedFileName
		if !desktopclient.BrowserFileName(name) || !filepath.IsLocal(name) {
			name = "download"
		}
		item := desktopclient.BrowserDownloadInfo{ID: p.UUID, Name: name, State: "downloading"}
		s.downloads = append([]desktopclient.BrowserDownloadInfo{item}, s.downloads...)
		return
	}
	for i := range s.downloads {
		item := &s.downloads[i]
		if item.ID != p.UUID || item.State != "downloading" {
			continue
		}
		switch {
		case p.Canceled:
			item.State = "canceled"
		case p.Error != "":
			item.State = "failed"
		default:
			item.State = "temporary"
			s.files.mu.Lock()
			s.files.completed[item.ID] = item.Name
			s.files.mu.Unlock()
		}
		return
	}
}
