package desktopclient

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

func TestMigrationExpiresWithConnectionOrTimeout(t *testing.T) {
	for _, reason := range []string{"disconnect", "timeout"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var m migrationSlot
				data := &PreparedMigration{Transfer: []byte("private")}
				m.store(&remotehost.Session{Context: ctx}, data)
				time.Sleep(14 * time.Minute)
				if !m.pending() {
					t.Fatal("migration expired before the confirmation period")
				}
				if reason == "disconnect" {
					cancel()
				} else {
					time.Sleep(time.Minute)
				}
				synctest.Wait()
				if m.pending() || string(data.Transfer) != "\x00\x00\x00\x00\x00\x00\x00" {
					t.Fatal("retained migration data")
				}
			})
		})
	}
}

func TestMigrationNeedsEveryIncludedResult(t *testing.T) {
	summary := MigrationSummary{Browser: true, Code: true, Desktop: true}
	result := MigrationResult{Cookies: "kept", Code: "restored", Desktop: "queued"}
	if !result.complete(summary) {
		t.Fatal("queued first launch should count as imported")
	}
	for _, state := range []string{"failed", "missing", "", "pending"} {
		result.Code = state
		if result.complete(summary) {
			t.Fatalf("lost retry after incomplete login result %q", state)
		}
	}
}
