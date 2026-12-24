package cagemobile

import (
	"context"
	"net/http"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/mobilelink"
)

// A separate handle for every monitoring period prevents stopping an old
// worker from cancelling its replacement or the foreground WebView.
type Notifications struct {
	ctx    context.Context
	cancel context.CancelFunc
	client *Client
	cursor mobilelink.NotificationCursor
}

type NotificationListener interface {
	OnTask(kind, sessionID, status string, occurredMS int64)
}

// Android retains the last batch delivered on its main thread. Its cursor is
// independent of any later in-flight read and belongs to this connection only.
type NotificationBatch struct {
	Status int
	client *Client
	cursor mobilelink.NotificationCursor
	events []mobilelink.TaskEvent
}

func (c *Client) Notifications(previous *NotificationBatch) *Notifications {
	ctx, cancel := context.WithCancel(context.Background())
	n := &Notifications{ctx: ctx, cancel: cancel, client: c}
	if previous != nil && previous.client == c {
		n.cursor = previous.cursor
	}
	return n
}

// Poll is called serially on one background worker. Close may run concurrently.
func (n *Notifications) Poll() (*NotificationBatch, error) {
	ctx, cancel := context.WithTimeout(n.ctx, 35*time.Second)
	defer cancel()
	reply, err := n.client.native.Do(ctx, http.MethodGet, n.cursor.Path(), nil)
	if err != nil {
		return nil, err
	}
	events, err := n.cursor.Read(reply)
	if err != nil {
		return nil, err
	}
	return &NotificationBatch{Status: reply.Status, client: n.client, cursor: n.cursor, events: events}, nil
}

// Deliver only the latest state of each session, in sequence order. In
// particular a completed turn must not first ring for an obsolete approval.
func (b *NotificationBatch) Deliver(listener NotificationListener) {
	events := b.events
	b.events = nil
	last := make(map[string]uint64)
	for _, ev := range events {
		last[ev.SessionID] = ev.Seq
	}
	for _, ev := range events {
		if last[ev.SessionID] == ev.Seq {
			listener.OnTask(ev.Kind, ev.SessionID, ev.Status, ev.OccurredMS)
		}
	}
}

func (n *Notifications) Close() { n.cancel() }
