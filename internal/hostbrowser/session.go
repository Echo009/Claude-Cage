package hostbrowser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/gorilla/websocket"
)

type fields = map[string]any

// Serve is called only by the trusted local workbench. Resolve the environment
// after downloading: the user may start it or change settings during setup.
func Serve(parent context.Context, ws *websocket.Conn, profile string, files *Files, acquire func(context.Context) (cage.BrowserProxy, error)) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	in := readInput(ctx, ws, cancel)
	send := func(v fields) {
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if ws.WriteJSON(v) != nil {
			cancel()
		}
	}
	cache, err := os.UserCacheDir()
	var binary string
	if err == nil {
		binary, err = ensureEngine(ctx, filepath.Join(cache, "Camoucat", "engines"), func(n, total int64) {
			send(fields{"type": "download", "received": n, "total": total})
		})
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		send(fields{"type": "error", "code": "download"})
		return
	}
	send(fields{"type": "starting"})
	p, err := acquire(ctx)
	if err != nil {
		send(fields{"type": "error", "code": "network"})
		return
	}
	go func() {
		select {
		case <-p.Done:
			cancel()
		case <-ctx.Done():
		}
	}()
	config, err := os.UserConfigDir()
	var root string
	if err == nil {
		root, err = profileRoot(profile, config)
	}
	if err != nil {
		send(fields{"type": "error", "code": "profile"})
		return
	}
	err = browse(ctx, ws, in, binary, root, p, files)
	if ctx.Err() == nil && err != nil {
		send(fields{"type": "error", "code": "start"})
	}
}

type input struct {
	ID, Type, URL, Text, Key, Code                            string
	Tab, Width, Height                                        int
	Visible, Repeat, Accept                                   bool
	X, Y, DeltaX, DeltaY                                      float64
	Button, Buttons, Modifiers, ClickCount, Location, KeyCode int
}

func readInput(ctx context.Context, ws *websocket.Conn, cancel context.CancelFunc) <-chan input {
	ws.SetReadLimit(3 << 20)
	ch := make(chan input, 64)
	go func() {
		defer cancel()
		for {
			var v input
			if ws.ReadJSON(&v) != nil {
				return
			}
			select {
			case ch <- v:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

type dialog struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Default string `json:"default,omitempty"`
	id      string
}
type tab struct {
	selectionRequest                      int
	selectionID, selectionContext         string
	contexts                              map[string]string
	ID                                    int     `json:"id"`
	Title                                 string  `json:"title,omitempty"`
	URL                                   string  `json:"url"`
	Loading                               bool    `json:"loading,omitempty"`
	Failed                                bool    `json:"failed,omitempty"`
	Dialog                                *dialog `json:"dialog,omitempty"`
	session, frame, execution, navigation string
	requested                             string
	navigateRequest                       int
	ready                                 bool
	titleRequest                          int
}

type session struct {
	files                         *Files
	chooser                       *chooser
	fileRequest                   int
	downloads                     []desktopclient.BrowserDownloadInfo
	ctx                           context.Context
	proc                          *process
	ws                            *websocket.Conn
	language, timezone            string
	serial, nextTab, inputPending int
	tabs                          []*tab
	active                        *tab
	enabled                       int
	width, height                 int
	visible                       bool
	cast                          screencast
	lastState                     []byte
	err                           error
}

var errMissingInitialFrame = errors.New("browser opened a blank tab without a content frame")

func browse(ctx context.Context, ws *websocket.Conn, in <-chan input, binary, root string, p cage.BrowserProxy, files *Files) error {
	deadline := time.Now().Add(time.Minute)
	newSession := func() *session {
		return &session{files: files, ctx: ctx, ws: ws, language: p.Language, timezone: p.Timezone}
	}
	s := newSession()
	err := s.run(in, binary, root, p, deadline, true)
	if err != errMissingInitialFrame || ctx.Err() != nil || !time.Now().Before(deadline) {
		return err
	}
	// run has already closed the old process and its temporary files.
	// Keep the same gate lease and viewport without replaying user input.
	next := newSession()
	next.width, next.height, next.visible = s.width, s.height, s.visible
	return next.run(in, binary, root, p, deadline, false)
}

func (s *session) missingInitialFrame() bool {
	return s.lastState == nil && s.enabled == 3 && s.nextTab == 1 && s.active != nil &&
		s.active.frame == "" && !s.active.ready && s.active.URL == ""
}

func (s *session) run(in <-chan input, binary, root string, p cage.BrowserProxy, deadline time.Time, first bool) error {
	proc, err := start(binary, root, p)
	if err != nil {
		return err
	}
	defer proc.close()
	s.proc = proc
	dir, err := s.files.init(proc.scratch)
	if err != nil {
		return err
	}
	defer s.files.close()
	// Install proxy authentication before accepting UI navigation. No protocol
	// message or proxy secret ever goes back to the WebSocket.
	s.call(nil, "Browser.enable", fields{"attachToDefaultContext": true})
	s.call(nil, "Browser.setBrowserProxy", fields{"type": "http", "host": "127.0.0.1", "port": p.Port, "username": "proxy", "password": p.Token, "bypass": []string{}})
	s.call(nil, "Browser.setDownloadOptions", fields{"downloadOptions": fields{"behavior": "saveToDisk", "downloadsDir": dir}})
	// The first launch can also include platform code checks or translation.
	startup := time.NewTimer(time.Until(deadline))
	var initialFrame <-chan time.Time
	defer startup.Stop()
	defer s.cast.stopTimer()
	for s.err == nil {
		// Mouse focus and text insertion are asynchronous operations in Gecko.
		// Wait for the previous input reply so a fast paste cannot reach the old field.
		inputs := in
		if s.inputPending != 0 {
			inputs = nil
		}
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-initialFrame:
			if s.missingInitialFrame() {
				return errMissingInitialFrame
			}
			continue
		case <-startup.C:
			return errors.New("browser startup timed out")
		case <-s.cast.wakeup():
			s.ack()
			continue
		case msg := <-inputs:
			s.handleInput(msg)
			if s.inputPending != 0 || msg.Type == "ack" {
				continue
			}
		case ev, ok := <-proc.messages:
			if !ok {
				return io.EOF
			}
			// The image and input paths do not change the tab model.
			if ev.ID > 0 && ev.ID == s.inputPending {
				s.inputPending = 0
				continue
			}
			s.handleEvent(ev)
			if ev.Method == "Page.screencastFrame" || strings.HasPrefix(ev.Method, "Network.") {
				continue
			}
		}
		// On Windows the launcher can acknowledge all setup calls and attach a
		// target without ever attaching its main frame. Reloading or opening a
		// new tab in that process also stalls. Allow one fresh launch only in
		// this state, before the first page becomes interactive.
		if first && initialFrame == nil && s.missingInitialFrame() {
			initialFrame = time.After(5 * time.Second)
		}
		if s.usable() {
			if s.lastState == nil {
				initialFrame = nil
				startup.Stop()
			}
			s.syncCast()
			s.publish()
		}
	}
	return s.err
}

func (s *session) usable() bool {
	return s.enabled == 3 && s.active != nil && s.active.ready && s.active.frame != ""
}

func (s *session) call(t *tab, method string, params fields) int {
	if s.err != nil {
		return 0
	}
	s.serial++
	if params == nil {
		params = fields{}
	}
	req := fields{"id": s.serial, "method": method, "params": params}
	if t != nil {
		req["sessionId"] = t.session
	}
	b, err := json.Marshal(req)
	if err == nil {
		err = s.proc.send(s.ctx, b)
	}
	s.err = err
	return s.serial
}

func (s *session) write(kind int, b []byte) {
	if s.err != nil {
		return
	}
	_ = s.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	s.err = s.ws.WriteMessage(kind, b)
}
func (s *session) publish() {
	model := fields{"type": "state", "active": s.active.ID, "tabs": s.tabs, "language": s.language, "timezone": s.timezone, "downloads": s.downloads}
	if c := s.chooser; c != nil && c.ID != "" && c.tab == s.active {
		model["upload"] = c
	}
	state, _ := json.Marshal(model)
	if bytes.Equal(state, s.lastState) {
		return
	}
	s.lastState = state
	s.write(websocket.TextMessage, state)
}

func (s *session) notice(code string) {
	b, _ := json.Marshal(fields{"type": "notice", "code": code})
	s.write(websocket.TextMessage, b)
}

func (s *session) handleEvent(ev event) {
	if ev.ID > 0 {
		if ev.ID <= 3 {
			if len(ev.Error) != 0 {
				s.err = errors.New("browser setup rejected")
				return
			}
			s.enabled++
		} else if ev.ID == s.cast.pending {
			s.completeCast(ev)
		} else if s.chooser != nil && s.chooser.query == ev.ID {
			s.chooserReady(ev.Result.Result.Value)
		} else if ev.ID == s.fileRequest {
			s.fileRequest = 0
			if len(ev.Error) > 0 {
				s.notice("file")
			}
		} else {
			for _, t := range s.tabs {
				if t.selectionRequest == ev.ID {
					s.selection(t, ev.Result.Result.Value)
					break
				}
				if t.navigateRequest == ev.ID {
					t.navigateRequest = 0
					if len(ev.Error) > 0 && t.requested != "" {
						t.abort(true)
					}
					break
				}
				if t.titleRequest == ev.ID {
					t.titleRequest = 0
					if len(ev.Error) == 0 && len(ev.Result.Result.Value) <= 1024 {
						t.Title = ev.Result.Result.Value
					}
					break
				}
			}
		}
		return
	}
	p := &ev.Params
	switch ev.Method {
	case "Browser.attachedToTarget":
		s.nextTab++
		t := &tab{ID: s.nextTab, session: p.SessionID, contexts: make(map[string]string)}
		if len(s.tabs) >= 24 {
			s.call(t, "Page.close", nil)
			s.notice("limit")
			return
		}
		s.tabs = append(s.tabs, t)
		s.active = t
		s.call(t, "Page.setInterceptFileChooserDialog", fields{"enabled": true})
		return
	case "Browser.detachedFromTarget":
		for i, t := range s.tabs {
			if t.session != p.SessionID {
				continue
			}
			if c := s.chooser; c != nil && c.tab == t {
				s.finishChooser(false)
			}
			s.tabs = append(s.tabs[:i], s.tabs[i+1:]...)
			if s.active == t {
				if len(s.tabs) == 0 {
					s.err = io.EOF
					return
				}
				s.active = s.tabs[min(i, len(s.tabs)-1)]
			}
			return
		}
	case "Browser.downloadCreated", "Browser.downloadFinished":
		s.download(ev)
		return
	}
	if ev.SessionID == "" {
		return
	}
	for _, t := range s.tabs {
		if t.session != ev.SessionID {
			continue
		}
		switch ev.Method {
		case "Page.ready":
			t.ready = true
		case "Page.frameAttached":
			if p.ParentFrameID == "" {
				t.frame = p.FrameID
			}
		case "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared":
			if c := s.chooser; c != nil && c.tab == t && (p.ExecutionContextID == "" || c.execution == p.ExecutionContextID) {
				s.finishChooser(false)
			}
			if p.ExecutionContextID == "" {
				clear(t.contexts)
			} else {
				delete(t.contexts, p.ExecutionContextID)
			}
		case "Runtime.executionContextCreated":
			t.contexts[p.ExecutionContextID] = p.AuxData.FrameID
			if p.AuxData.FrameID == t.frame && p.AuxData.Name == "" {
				t.execution = p.ExecutionContextID
			}
		case "Page.navigationStarted":
			if p.FrameID == t.frame {
				t.Loading = true
				t.navigation = p.NavigationID
			}
		case "Page.navigationAborted":
			if p.FrameID == t.frame && p.NavigationID == t.navigation {
				t.abort(p.ErrorText != "NS_BINDING_ABORTED")
			}
		case "Page.navigationCommitted", "Page.sameDocumentNavigation":
			if p.FrameID != t.frame {
				return
			}
			t.Failed = false
			t.requested = ""
			t.navigateRequest = 0
			if ev.Method == "Page.navigationCommitted" {
				t.Title = ""
				t.titleRequest = 0
			} else {
				t.Loading = false
			}
			switch {
			case p.URL == "about:blank":
				t.URL = ""
			case webURL(p.URL):
				t.URL = p.URL
			default:
				t.URL = ""
				t.Failed = true
				t.Loading = false
			}
		case "Page.eventFired":
			if p.FrameID != t.frame {
				return
			}
			if p.Name == "load" {
				t.Loading = false
			}
			if t.URL != "" && t.execution != "" {
				t.titleRequest = s.call(t, "Runtime.evaluate", fields{"executionContextId": t.execution, "expression": "document.title.slice(0, 160)", "returnByValue": true})
			}
		case "Page.dialogOpened":
			s.inputPending = 0
			t.Dialog = &dialog{Kind: p.Type, Message: p.Message, Default: p.DefaultValue, id: p.DialogID}
		case "Page.dialogClosed":
			t.Dialog = nil
		case "Page.fileChooserOpened":
			s.openChooser(t, p.ExecutionContextID, p.Element.ObjectID)
		case "Page.screencastFrame":
			s.frame(t, p.Data)
		}
		return
	}
}

// Keep the committed address visible until the document changes. If the
// request fails before commit, the error view must retry the submitted URL.
func (t *tab) abort(failed bool) {
	t.Loading = false
	t.Failed = failed
	if failed && t.requested != "" {
		t.Title = ""
		t.URL = t.requested
	}
	t.requested = ""
	t.navigateRequest = 0
}

func webURL(raw string) bool {
	if len(raw) > 16<<10 || strings.ContainsAny(raw, "\\\r\n\t") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}
