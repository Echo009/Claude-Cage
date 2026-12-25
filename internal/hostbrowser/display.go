package hostbrowser

import (
	"bytes"
	"errors"
	"time"

	"github.com/gorilla/websocket"
)

// A single capture per window. Stop, resize and start are asynchronous
// browser operations. Wait for each reply and recheck the latest selection
// so fast resizes or tab switches never leave a hidden capture running.
type screencast struct {
	tab                 *tab
	width, height       int
	pending             int
	streaming, awaiting bool
	previous            []byte
	idle                *time.Timer
	delay               time.Duration
}

func (c *screencast) stopTimer() {
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
}
func (c *screencast) wakeup() <-chan time.Time {
	if c.idle != nil {
		return c.idle.C
	}
	return nil
}
func (s *session) syncCast() {
	c, t := &s.cast, s.active
	if c.pending != 0 {
		return
	}
	change := c.tab != t || c.width != s.width || c.height != s.height
	needed := s.visible && s.width != 0 && t.URL != "" && !t.Failed
	if c.streaming && (!needed || change) {
		c.stopTimer()
		c.delay = 0
		c.streaming, c.awaiting, c.previous = false, false, nil
		c.pending = s.call(c.tab, "Page.stopScreencast", nil)
		return
	}
	if !s.visible || s.width == 0 {
		return
	}
	if change {
		if c.tab != t {
			s.call(t, "Page.bringToFront", nil)
		}
		c.tab, c.width, c.height = t, s.width, s.height
		c.pending = s.call(t, "Page.setViewportSize", fields{"viewportSize": fields{"width": s.width, "height": s.height}})
		return
	}
	if !c.streaming && needed {
		c.streaming = true
		c.pending = s.call(t, "Page.startScreencast", fields{"width": s.width, "height": s.height, "quality": 85})
	}
}

func (s *session) completeCast(ev event) {
	c := &s.cast
	c.pending = 0
	if len(ev.Error) > 0 && c.tab == s.active && c.streaming {
		s.err = errors.New("browser capture rejected")
	}
}
func (s *session) ack() {
	c := &s.cast
	c.stopTimer()
	if c.streaming && c.awaiting {
		c.awaiting = false
		s.call(c.tab, "Page.screencastFrameAck", nil)
	}
}
func (s *session) frame(t *tab, data []byte) {
	c := &s.cast
	if !c.streaming || c.tab != t || s.active != t {
		return
	}
	c.awaiting = true
	// Firefox holds one frame until the client has painted. Idle pages send
	// no duplicate images and wait longer between samples. Input wakes them.
	if len(data) == 0 || bytes.Equal(c.previous, data) {
		c.stopTimer()
		c.delay = min(500*time.Millisecond, max(50*time.Millisecond, c.delay*2))
		c.idle = time.NewTimer(c.delay)
		return
	}
	c.delay = 0
	c.previous = data
	s.write(websocket.BinaryMessage, data)
}

func (s *session) navigate(t *tab, target string) {
	t.requested = target
	t.Loading = true
	t.navigateRequest = s.call(t, "Page.navigate", fields{"frameId": t.frame, "url": target})
}

func (s *session) handleInput(msg input) {
	if msg.Type == "view" {
		s.visible = msg.Visible
		if s.visible {
			s.width = min(2560, max(320, msg.Width))
			s.height = min(1600, max(180, msg.Height))
		}
		return
	}
	if !s.usable() {
		return
	}
	t := s.active
	if msg.Type == "ack" {
		if msg.Tab == t.ID && s.cast.idle == nil {
			s.ack()
		}
		return
	}
	if msg.Type == "upload" {
		if c := s.chooser; c != nil && c.ID != "" && msg.ID == c.ID && c.tab == t {
			s.finishChooser(msg.Accept)
		}
		return
	}
	if !s.visible {
		return
	}
	s.cast.delay = 0
	if s.cast.idle != nil {
		s.ack()
	}
	switch msg.Type {
	case "activate", "close":
		for _, item := range s.tabs {
			if item.ID != msg.Tab {
				continue
			}
			if msg.Type == "activate" {
				s.active = item
			} else if len(s.tabs) > 1 {
				s.call(item, "Page.close", fields{"runBeforeUnload": true})
			} else {
				s.call(item, "Page.navigate", fields{"frameId": item.frame, "url": "about:blank"})
			}
			return
		}
		return
	case "new":
		s.call(nil, "Browser.newPage", nil)
		return
	}
	if msg.Tab != 0 && msg.Tab != t.ID {
		return
	}
	switch msg.Type {
	case "navigate":
		if !webURL(msg.URL) {
			s.notice("address")
			return
		}
		s.navigate(t, msg.URL)
	case "reload":
		if t.Failed && t.URL != "" {
			s.navigate(t, t.URL)
		} else {
			s.call(t, "Page.reload", nil)
		}
	case "back":
		s.call(t, "Page.goBack", fields{"frameId": t.frame})
	case "forward":
		s.call(t, "Page.goForward", fields{"frameId": t.frame})
	case "dialog":
		if t.Dialog != nil {
			s.call(t, "Page.handleDialog", fields{"dialogId": t.Dialog.id, "accept": msg.Accept, "promptText": msg.Text})
		}
	case "copy", "cut":
		s.editSelection(t, msg)
	case "text":
		if msg.Text != "" && len(msg.Text) <= 2<<20 {
			s.inputPending = s.call(t, "Page.insertText", fields{"text": msg.Text})
		}
	case "keydown", "keyup":
		if len(msg.Key) > 128 || len(msg.Code) > 64 {
			return
		}
		p := fields{"type": msg.Type, "key": msg.Key, "code": msg.Code, "keyCode": msg.KeyCode, "repeat": msg.Repeat, "location": msg.Location}
		if msg.Type == "keydown" && msg.Text != "" {
			p["text"] = msg.Text
		}
		s.inputPending = s.call(t, "Page.dispatchKeyEvent", p)
	case "mousedown", "mousemove", "mouseup", "wheel":
		p := fields{"x": max(0, min(msg.X, float64(s.width-1))), "y": max(0, min(msg.Y, float64(s.height-1))), "modifiers": msg.Modifiers & 15}
		if msg.Type == "wheel" {
			p["deltaX"], p["deltaY"], p["deltaZ"] = msg.DeltaX, msg.DeltaY, 0
			s.inputPending = s.call(t, "Page.dispatchWheelEvent", p)
		} else {
			p["type"], p["buttons"], p["button"], p["clickCount"] = msg.Type, msg.Buttons&31, msg.Button, msg.ClickCount
			s.inputPending = s.call(t, "Page.dispatchMouseEvent", p)
		}
	}
}
