package workbench

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Lee-xeo/Claude-Cage/internal/mobilelink"
)

const mobileNotificationCapacity = 128

type mobileNotificationHub struct {
	mu      sync.Mutex
	account context.Context
	epoch   string
	seq     uint64
	events  []mobilelink.TaskEvent
	changed chan struct{}
}

// Desktop events have already passed notificationHub's duplicate check.
// A mobile turn publishes once on admission of an approval or end of the turn.
func (h *mobileNotificationHub) publish(ev mobilelink.TaskEvent) {
	if !mobileID(ev.SessionID) || ev.Workspace == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.account == nil || h.account.Err() != nil {
		return
	}
	h.seq++
	ev.Seq = h.seq
	ev.OccurredMS = time.Now().UnixMilli()
	if len(h.events) == mobileNotificationCapacity {
		h.events = h.events[1:]
	}
	h.events = append(h.events, ev)
	if h.changed != nil {
		close(h.changed)
		h.changed = nil
	}
}

// Read and subscribe under one lock so an event cannot get lost between them.
// A new installation, restart or unlock establishes a cursor without replay.
func (h *mobileNotificationHub) read(account context.Context, epoch string, after uint64) (mobilelink.TaskEvents, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if account.Err() != nil {
		return mobilelink.TaskEvents{}, nil
	}
	if h.account != account {
		h.account, h.epoch, h.seq, h.events, h.changed = account, uuid.NewString(), 0, nil, nil
	}
	reply := mobilelink.TaskEvents{Epoch: h.epoch, Seq: h.seq, Events: []mobilelink.TaskEvent{}}
	if epoch != h.epoch || after > h.seq {
		return reply, nil
	}
	if after == h.seq {
		if h.changed == nil {
			h.changed = make(chan struct{})
		}
		return reply, h.changed
	}
	for _, ev := range h.events {
		if ev.Seq > after {
			reply.Events = append(reply.Events, ev)
		}
	}
	return reply, nil
}

func (s *Server) visibleMobileNotification(ev mobilelink.TaskEvent) bool {
	m := &s.mobileCLI
	m.mu.Lock()
	record, err := m.record(s.profile, ev.SessionID)
	visible := err == nil && !record.Deleted && !record.Archived && !record.Deleting && !record.Purged &&
		record.Workspace == ev.Workspace
	m.mu.Unlock()
	if !visible {
		return false
	}
	_, err = s.projectWorkspace(ev.Workspace)
	return err == nil
}

func (s *Server) mobileNotificationPoll(w http.ResponseWriter, r *http.Request) {
	room := s.pairedPhoneRoom(r)
	if room == nil {
		http.Error(w, "手机配对已失效", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	s.account.mu.Lock()
	authorized := s.mobileAuthorized(ctx)
	account := s.account.epoch
	s.account.mu.Unlock()
	if !authorized {
		http.Error(w, errMobileLocked.Error(), http.StatusLocked)
		return
	}
	q := r.URL.Query()
	epoch := q.Get("epoch")
	var after uint64
	if raw := q.Get("after"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || (epoch != "" && !mobileID(epoch)) {
			http.Error(w, "通知游标无效", http.StatusBadRequest)
			return
		}
		after = n
	} else {
		epoch = ""
	}
	reply, changed := s.mobileNotifications.read(account, epoch, after)
	if changed != nil {
		select {
		case <-changed:
			reply, _ = s.mobileNotifications.read(account, epoch, after)
		case <-account.Done():
		case <-room.Done():
		case <-ctx.Done():
			return
		case <-s.lifetimeContext().Done():
			return
		case <-time.After(25 * time.Second):
		}
	}
	// Keep advancing the cursor even if every event has since lost access.
	reply.Events = slices.DeleteFunc(reply.Events, func(ev mobilelink.TaskEvent) bool {
		return !s.visibleMobileNotification(ev)
	})
	if account.Err() != nil {
		http.Error(w, errMobileLocked.Error(), http.StatusLocked)
		return
	}
	if room.Err() != nil || s.pairedPhoneRoom(r) != room {
		http.Error(w, "手机配对已失效", http.StatusForbidden)
		return
	}
	if ctx.Err() == nil {
		reply.SentMS = time.Now().UnixMilli()
		jsonReply(w, reply)
	}
}
