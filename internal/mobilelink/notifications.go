package mobilelink

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
)

const NotificationPath = "/api/mobile/cli/notifications"

// Notification events deliberately carry no display text from the host.
type TaskEvent struct {
	Workspace  string `json:"-"` // Host-side grant check only.
	Seq        uint64 `json:"seq"`
	Kind       string `json:"kind"`
	SessionID  string `json:"session_id"`
	Status     string `json:"status,omitempty"`
	OccurredMS int64  `json:"occurred_ms,omitempty"`
}

type TaskEvents struct {
	Epoch  string      `json:"epoch"`
	SentMS int64       `json:"sent_ms,omitempty"`
	Seq    uint64      `json:"seq"`
	Events []TaskEvent `json:"events"`
}

// Each connection has an independent cursor. A new stream starts at the
// current position, including after the account is locked and unlocked.
type NotificationCursor struct {
	epoch      string
	seq        uint64
	offsetMS   int64
	calibrated bool
}

func (c NotificationCursor) Path() string {
	if c.epoch == "" {
		return NotificationPath
	}
	return NotificationPath + "?after=" + strconv.FormatUint(c.seq, 10) + "&epoch=" + c.epoch
}

func (c *NotificationCursor) Read(reply *Reply) ([]TaskEvent, error) {
	if reply.Status != http.StatusOK {
		if reply.Status == http.StatusLocked || reply.Status == http.StatusForbidden || reply.Status == http.StatusUnauthorized {
			*c = NotificationCursor{}
		}
		return nil, nil
	}
	var batch TaskEvents
	if json.Unmarshal(reply.Body, &batch) != nil || !epochID.MatchString(batch.Epoch) || batch.Events == nil {
		return nil, errors.New("invalid notification response")
	}
	fresh := batch.Epoch != c.epoch
	if fresh {
		*c = NotificationCursor{epoch: batch.Epoch, seq: batch.Seq}
	}
	// A delayed response overestimates the phone/desktop clock difference.
	// Use the shortest observed delivery delay within this stream. The
	// desktop stamps replies after long polling, including the initial sync.
	if batch.SentMS > 0 {
		offset := time.Now().UnixMilli() - batch.SentMS
		if !c.calibrated || offset < c.offsetMS {
			c.offsetMS, c.calibrated = offset, true
		}
	}
	if fresh {
		return nil, nil
	}
	out := batch.Events[:0]
	for _, ev := range batch.Events {
		if ev.Seq <= c.seq || ev.Seq > batch.Seq || !epochID.MatchString(ev.SessionID) {
			continue
		}
		if ev.Kind != "turn_completed" && ev.Kind != "approval_requested" {
			continue
		}
		if c.calibrated && ev.OccurredMS > 0 && ev.OccurredMS <= batch.SentMS {
			ev.OccurredMS += c.offsetMS
		} else {
			ev.OccurredMS = 0 // Older desktops use visibility at delivery.
		}
		c.seq = ev.Seq
		out = append(out, ev)
	}
	c.seq = max(c.seq, batch.Seq)
	return out, nil
}
