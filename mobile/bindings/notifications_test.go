package cagemobile

import (
	"net/http"
	"slices"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/mobilelink"
)

type notificationLog []string

func (log *notificationLog) OnTask(kind, session, status string, when int64) {
	*log = append(*log, session+"/"+kind+"/"+status)
}

func TestResumeNotificationsFromLastDeliveredBatch(t *testing.T) {
	client := &Client{}
	n := client.Notifications(nil)
	defer n.Close()
	reply := func(body string) *mobilelink.Reply {
		return &mobilelink.Reply{Status: http.StatusOK, Body: []byte(body)}
	}
	const epoch = "11111111-1111-4111-8111-111111111111"
	_, err := n.cursor.Read(reply(`{"epoch":"` + epoch + `","seq":0,"events":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	const first = "22222222-2222-4222-8222-222222222222"
	const second = "33333333-3333-4333-8333-333333333333"
	events, err := n.cursor.Read(reply(`{"epoch":"` + epoch + `","seq":3,"events":[
		{"session_id":"` + first + `","seq":1,"kind":"approval_requested"},
		{"session_id":"` + second + `","seq":2,"kind":"approval_requested"},
		{"session_id":"` + first + `","seq":3,"kind":"turn_completed","status":"completed"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	batch := &NotificationBatch{client: client, cursor: n.cursor, events: events}
	var log notificationLog
	batch.Deliver(&log)
	batch.Deliver(&log)
	if !slices.Equal(log, []string{second + "/approval_requested/", first + "/turn_completed/completed"}) {
		t.Fatalf("repeated or obsolete notifications: %v", log)
	}
	// The service stopped after the next read but before Android accepted it.
	_, _ = n.cursor.Read(reply(`{"epoch":"` + epoch + `","seq":4,"events":[]}`))
	resumed := client.Notifications(batch)
	defer resumed.Close()
	if got := resumed.cursor.Path(); got != mobilelink.NotificationPath+"?after=3&epoch="+epoch {
		t.Fatalf("resume lost undelivered events: %s", got)
	}
	replaced := (&Client{}).Notifications(batch)
	defer replaced.Close()
	if got := replaced.cursor.Path(); got != mobilelink.NotificationPath {
		t.Fatalf("reused progress from another connection: %s", got)
	}
}
