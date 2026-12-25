package hostbrowser

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func fixture(t *testing.T) *session {
	t.Helper()
	current := &tab{ID: 1, session: "private", ready: true, frame: "frame", URL: "https://example.org"}
	return &session{ctx: t.Context(), proc: &process{writes: make(chan []byte, 16)}, tabs: []*tab{current}, active: current, visible: true, width: 1280, height: 800, enabled: 3, serial: 3}
}

func commandSent(t *testing.T, s *session, want string) int {
	t.Helper()
	select {
	case b := <-s.proc.writes:
		var call event
		if err := json.Unmarshal(bytes.TrimSuffix(b, []byte{0}), &call); err != nil || call.Method != want {
			t.Fatalf("expected %s got %s %v", want, call.Method, err)
		}
		return call.ID
	default:
		t.Fatalf("missing %s", want)
	}
	return 0
}

func TestScreenPausesAndRestartsAtLatestViewport(t *testing.T) {
	s := fixture(t)
	s.syncCast()
	commandSent(t, s, "Page.bringToFront")
	resize := commandSent(t, s, "Page.setViewportSize")
	s.handleEvent(event{ID: resize})
	s.syncCast()
	start := commandSent(t, s, "Page.startScreencast")
	s.handleInput(input{Type: "view", Visible: false})
	s.syncCast()
	if len(s.proc.writes) > 0 {
		t.Fatal("stopped a capture before it was created")
	}
	s.handleEvent(event{ID: start})
	s.syncCast()
	stop := commandSent(t, s, "Page.stopScreencast")
	s.handleEvent(event{ID: stop})
	s.syncCast()
	if len(s.proc.writes) > 0 || s.cast.streaming {
		t.Fatal("a hidden browser kept capturing")
	}
	s.handleInput(input{Type: "view", Visible: true, Width: 720, Height: 400})
	s.syncCast()
	resize = commandSent(t, s, "Page.setViewportSize")
	s.handleEvent(event{ID: resize})
	s.syncCast()
	commandSent(t, s, "Page.startScreencast")
	if s.cast.width != 720 || s.cast.height != 400 {
		t.Fatal("old size restored")
	}
}

func TestIdleDisplayYieldsAndInputWakesImmediately(t *testing.T) {
	s := fixture(t)
	data := []byte("same")
	s.cast = screencast{streaming: true, tab: s.active, previous: data}
	defer s.cast.stopTimer()
	for i := 0; i < 6; i++ {
		s.frame(s.active, data)
		if len(s.proc.writes) > 0 {
			t.Fatal("busy loop on duplicate frame")
		}
		if i < 5 {
			s.ack()
			commandSent(t, s, "Page.screencastFrameAck")
		}
	}
	if s.cast.delay < 400*time.Millisecond {
		t.Fatal("did not slow down while idle")
	}
	s.handleInput(input{Type: "mousedown", X: 24, Y: 35})
	commandSent(t, s, "Page.screencastFrameAck")
	commandSent(t, s, "Page.dispatchMouseEvent")
	if s.cast.idle != nil || s.cast.delay != 0 {
		t.Fatal("did not wake for input")
	}
}

func TestBrowserAddressCannotBeLocalFileOrInternalScheme(t *testing.T) {
	for _, u := range []string{"file:///tmp/data", "about:config", "javascript:1", "https://a:b@example.org", "data:text/plain,hi", "https://example.org\\@example.com/"} {
		if webURL(u) {
			t.Errorf("accepted %s", u)
		}
	}
	for _, u := range []string{"https://example.org/p?q=1#here", "http://demo.invalid/"} {
		if !webURL(u) {
			t.Errorf("rejected %s", u)
		}
	}
}

func TestRetryFirstNavigationUsesFailedAddress(t *testing.T) {
	s := fixture(t)
	s.active.URL = ""
	const target = "https://demo.invalid/"
	s.handleInput(input{Type: "navigate", URL: target})
	commandSent(t, s, "Page.navigate")
	ev := event{SessionID: s.active.session, Method: "Page.navigationStarted"}
	ev.Params.FrameID = s.active.frame
	ev.Params.NavigationID = "nav"
	s.handleEvent(ev)
	ev.Method = "Page.navigationAborted"
	ev.Params.ErrorText = "NS_ERROR_UNKNOWN_HOST"
	s.handleEvent(ev)
	if !s.active.Failed || s.active.URL != target {
		t.Errorf("lost failed address: %+v", s.active)
	}
	s.handleInput(input{Type: "reload"})
	commandSent(t, s, "Page.navigate")
}
