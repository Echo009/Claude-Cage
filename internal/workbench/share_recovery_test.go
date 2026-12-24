package workbench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOfferShareRecovery(t *testing.T) {
	missing := guestObservation{PrivateFile: "unreachable", SharedFileStatus: "missing"}
	for _, tt := range []struct {
		name              string
		layout, container bool
		probe             guestObservation
		want              bool
	}{
		{"lost Lima mount", true, false, missing, true},
		{"different layout", false, false, missing, false},
		{"container", true, true, missing, false},
		{"private visible", true, false, guestObservation{PrivateFile: "readable", SharedFileStatus: "missing"}, false},
		{"unconfirmed", true, false, guestObservation{PrivateFile: "unreachable"}, false},
		{"read only", true, false, guestObservation{PrivateFile: "unreachable", SharedFileStatus: "readonly"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := canRepairShare(tt.layout, tt.container, tt.probe); got != tt.want {
				t.Fatalf("can repair = %v", got)
			}
		})
	}
}

func TestRecoveredShareLifecycle(t *testing.T) {
	s := &Server{}
	done := make(chan struct{})
	stopped := false
	share := &projectShare{done: done, detach: func() { stopped = true }}
	if err := s.adoptBaseShare(t.Context(), share, func() bool { return true }); err != nil || s.baseShare != share || len(s.projectShares) != 0 {
		t.Fatalf("adopt: %v", err)
	}
	close(done)
	s.closeProjectShares()
	if s.baseShare != nil || !stopped {
		t.Fatal("base transport leaked on shutdown")
	}
}

func TestRecoveryCancelledDuringReadiness(t *testing.T) {
	s := &Server{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := false
	share := &projectShare{detach: func() { stopped = true }}
	err := s.adoptBaseShare(ctx, share, func() bool { cancel(); return true })
	if err == nil || !stopped || s.baseShare != nil {
		t.Fatalf("cancelled transport retained: %v", err)
	}
}

func TestRecoveryTransportExitsDuringReadiness(t *testing.T) {
	s := &Server{}
	done := make(chan struct{})
	share := &projectShare{done: done}
	err := s.adoptBaseShare(t.Context(), share, func() bool { close(done); return true })
	if err == nil || s.baseShare != nil {
		t.Fatalf("retained disconnected share: %v", err)
	}
}

func TestShareRecoveryDoesNotResumePausedNetwork(t *testing.T) {
	s := testServer(t)
	if err := s.saveNetworkIntentLocked(true); err != nil {
		t.Fatal(err)
	}
	// A previously opened report can still offer repair when Pause wins the race.
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/safety/repair-share", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	s.repairShare(w, r)
	s.mu.Lock()
	paused := s.networkPaused
	s.mu.Unlock()
	if !paused || w.Code < 400 || !strings.Contains(w.Body.String(), "已手动暂停") {
		t.Fatalf("repair overrode Pause: paused=%v HTTP %d", paused, w.Code)
	}
}

func TestShareRecoveryRefusesRequestedPath(t *testing.T) {
	s := testServer(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/safety/repair-share", strings.NewReader(`{"workspace":"other"}`))
	r.Header.Set("Content-Type", "application/json")
	s.repairShare(w, r)
	if w.Code != http.StatusBadRequest || s.jobs.snapshot().ID != "" {
		t.Fatalf("accepted a caller-supplied mount: %d %s", w.Code, w.Body.String())
	}
}
