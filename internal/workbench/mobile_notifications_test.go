package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/Lee-xeo/Claude-Cage/internal/mobilelink"
)

type notificationPhone struct {
	s                *Server
	session, project string
	unpair           context.CancelFunc
}

func pairedNotificationPhone(t *testing.T) notificationPhone {
	t.Helper()
	s := testServer(t)
	project := settledTempDir(t)
	s.preferences.Workspace = project
	shared := uuid.NewString()
	if _, err := s.mobileCLI.create(s.profile, project, shared); err != nil {
		t.Fatal(err)
	}
	s.terminals.sessions = map[string]*terminalSession{
		"a1b2c3d4e5f60708": {id: "a1b2c3d4e5f60708", title: "private-title", workspace: project, connectionID: "private-connection", sharedID: shared},
		"b1b2c3d4e5f60708": {id: "b1b2c3d4e5f60708", workspace: project, connectionID: "unshared"},
	}
	room, unpair := context.WithCancel(context.Background())
	t.Cleanup(unpair)
	s.phones.slots = []*phoneSlot{{roomCtx: room, roomProof: "paired"}}
	return notificationPhone{s, shared, project, unpair}
}

func (p notificationPhone) poll(cursor mobilelink.TaskEvents, proof string) *httptest.ResponseRecorder {
	path := "/api/mobile/cli/notifications"
	if cursor.Epoch != "" {
		path += fmt.Sprintf("?after=%d&epoch=%s", cursor.Seq, cursor.Epoch)
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(mobilelink.PhoneRoomHeader, proof)
	req = req.WithContext(context.WithValue(req.Context(), accountEpochKey{}, p.s.account.epoch))
	rec := httptest.NewRecorder()
	p.s.mobileNotificationPoll(rec, req)
	return rec
}

func (p notificationPhone) read(t *testing.T, cursor mobilelink.TaskEvents) mobilelink.TaskEvents {
	t.Helper()
	rec := p.poll(cursor, "paired")
	var reply mobilelink.TaskEvents
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || !mobileID(reply.Epoch) || reply.Events == nil {
		t.Fatalf("invalid notification reply %d %s", rec.Code, rec.Body)
	}
	for _, secret := range []string{"private-connection", "private-title", "workspace", "tool", "prompt", "command", "title", `"id"`} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("unexpected notification field %q in %s", secret, rec.Body)
		}
	}
	return reply
}

func (p notificationPhone) emit(id, kind string) bool {
	return p.s.dispatchGuestNotification(guestChannelEvent{ID: "private-connection:" + id, Connection: "private-connection", Event: kind})
}

func TestMobileNotificationsRequireCurrentPairAndUnlock(t *testing.T) {
	p := pairedNotificationPhone(t)
	for _, proof := range []string{"", "other"} {
		if got := p.poll(mobilelink.TaskEvents{}, proof).Code; got != http.StatusForbidden {
			t.Errorf("invalid phone proof got %d", got)
		}
	}
	cursor := p.read(t, mobilelink.TaskEvents{})
	p.emit("old", "turn_completed")
	p.s.account.lock()
	if got := p.poll(cursor, "paired").Code; got != http.StatusLocked {
		t.Errorf("locked got %d", got)
	}
	p.s.account.setKey(make([]byte, 32))
	if got := p.read(t, cursor); got.Epoch == cursor.Epoch || len(got.Events) != 0 {
		t.Fatalf("replayed after unlock: %+v", got)
	}
}

func TestMobileNotificationsOnlyRouteAndStatus(t *testing.T) {
	p := pairedNotificationPhone(t)
	p.emit("old", "turn_completed")
	cursor := p.read(t, mobilelink.TaskEvents{})
	if len(cursor.Events) != 0 {
		t.Fatal("unexpected notification history")
	}
	if !p.s.dispatchGuestNotification(guestChannelEvent{ID: "desktop", Connection: "unshared", Event: "turn_completed"}) {
		t.Fatal("unshared terminal lost desktop event")
	}
	if !p.emit("1", "turn_completed") || p.emit("1", "turn_completed") || !p.emit("2", "approval_requested") {
		t.Fatal("desktop failed to deduplicate")
	}
	reply := p.read(t, cursor)
	if len(reply.Events) != 2 || reply.Events[0].SessionID != p.session || reply.Events[0].Kind != "turn_completed" || reply.Events[1].Kind != "approval_requested" || reply.Events[1].Seq != reply.Seq {
		t.Fatalf("unexpected events %+v", reply)
	}
	if retry := p.read(t, cursor); retry.Seq != reply.Seq || len(retry.Events) != 2 {
		t.Fatalf("retry lost cursor %+v", retry)
	}
}

func TestMobileNotificationsRecheckSessionBeforeDelivery(t *testing.T) {
	for _, reason := range []string{"archived", "deleting", "deleted", "revoked", "moved"} {
		t.Run(reason, func(t *testing.T) {
			p := pairedNotificationPhone(t)
			cursor := p.read(t, mobilelink.TaskEvents{})
			p.emit("1", "turn_completed")
			record, err := p.s.mobileCLI.record(p.s.profile, p.session)
			if err != nil {
				t.Fatal(err)
			}
			switch reason {
			case "archived":
				record.Archived = true
			case "deleting":
				record.Deleting = true
			case "deleted":
				record.Deleted, record.Purged = true, true
			case "revoked":
				p.s.preferences.Workspace = ""
			case "moved":
				record.Workspace = settledTempDir(t)
			}
			if err := writePrivate(mobileRecordPath(p.s.profile, p.session), record); err != nil {
				t.Fatal(err)
			}
			if reply := p.read(t, cursor); len(reply.Events) != 0 || reply.Seq <= cursor.Seq {
				t.Fatalf("inaccessible event should be skipped %+v", reply)
			}
		})
	}
}

func TestMobileNotificationsWaitingPhones(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{{"event", 200}, {"timeout", 200}, {"lock", 423}, {"unpair", 403}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := pairedNotificationPhone(t)
				cursor := p.read(t, mobilelink.TaskEvents{})
				start := time.Now()
				done := make(chan *httptest.ResponseRecorder, 2)
				for range 2 {
					go func() { done <- p.poll(cursor, "paired") }()
				}
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("idle poll did not wait")
				}
				switch tc.name {
				case "event":
					p.emit("wake", "turn_completed")
				case "lock":
					p.s.account.lock()
				case "unpair":
					p.unpair()
				case "timeout":
					time.Sleep(25 * time.Second)
				}
				for range 2 {
					rec := <-done
					if rec.Code != tc.status || (tc.name == "event") != strings.Contains(rec.Body.String(), p.session) {
						t.Fatalf("unexpected response %d %s", rec.Code, rec.Body)
					}
				}
				if tc.name != "timeout" && time.Since(start) > 0 {
					t.Fatal("waited for timeout after state change")
				}
			})
		})
	}
}

func TestMobileNotificationClientResyncAndRetry(t *testing.T) {
	p := pairedNotificationPhone(t)
	var phone mobilelink.NotificationCursor
	read := func(cursor mobilelink.TaskEvents) (mobilelink.TaskEvents, *mobilelink.Reply) {
		t.Helper()
		rec := p.poll(cursor, "paired")
		var batch mobilelink.TaskEvents
		if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil {
			t.Fatal(err)
		}
		return batch, &mobilelink.Reply{Status: rec.Code, Body: rec.Body.Bytes()}
	}
	cursor, reply := read(mobilelink.TaskEvents{})
	if events, err := phone.Read(reply); err != nil || len(events) != 0 {
		t.Fatalf("unexpected initial sync: %v %v", events, err)
	}
	for i := range mobileNotificationCapacity + 3 {
		p.emit(fmt.Sprint(i), "turn_completed")
	}
	next, reply := read(cursor)
	events, err := phone.Read(reply)
	if err != nil || len(events) != mobileNotificationCapacity || events[0].Seq != 4 || events[len(events)-1].Seq != next.Seq {
		t.Fatalf("missed recent events: %d %v", len(events), err)
	}
	if events, err = phone.Read(reply); err != nil || len(events) != 0 {
		t.Fatalf("replayed on retry %v %v", events, err)
	}
	_, _ = phone.Read(&mobilelink.Reply{Status: http.StatusLocked})
	if phone.Path() != mobilelink.NotificationPath {
		t.Fatal("retained cursor on account lock")
	}
}

func TestMobileNotificationRetainsCompletionTimeOnDelayedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := pairedNotificationPhone(t)
		var phone mobilelink.NotificationCursor
		read := func(cursor mobilelink.TaskEvents, delay time.Duration) (mobilelink.TaskEvents, []mobilelink.TaskEvent) {
			t.Helper()
			batch := p.read(t, cursor)
			// Desktop and phone clocks differ by an hour. The delivery
			// delay is in addition to the time offline before this read.
			const skew = int64(time.Hour / time.Millisecond)
			batch.SentMS += skew
			for i := range batch.Events {
				batch.Events[i].OccurredMS += skew
			}
			body, err := json.Marshal(batch)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(delay)
			events, err := phone.Read(&mobilelink.Reply{Status: http.StatusOK, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			return batch, events
		}
		cursor, _ := read(mobilelink.TaskEvents{}, 0)
		time.Sleep(time.Minute)
		when := time.Now().UnixMilli()
		p.emit("done", "turn_completed")
		time.Sleep(2 * time.Minute)
		_, events := read(cursor, 3*time.Minute)
		if len(events) != 1 || events[0].OccurredMS != when {
			t.Fatalf("expected the original completion at %d, got %+v", when, events)
		}
	})
}
