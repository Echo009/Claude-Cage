package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMutateClaudeAccountsReleasesGlobalOpLockWhileWaitingForUsage(t *testing.T) {
	s := testServer(t)
	id := strings.Repeat("a", 24)
	if err := s.saveClaudeAccounts(claudeAccountList{
		Accounts: []claudeAccount{{
			ID:           id,
			Label:        "工作",
			Email:        "work@example.org",
			Organization: "org",
			Enabled:      true,
			Status:       "ready",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	probeDone := make(chan struct{})
	hash := claudeIdentityHash("work@example.org", "org")
	s.claudeAccounts.mu.Lock()
	s.claudeAccounts.usageActive = map[string]*claudeUsageCall{
		hash: {done: probeDone},
	}
	s.claudeAccounts.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, s.origin+"/api/claude-accounts", strings.NewReader(`{"action":"update","id":"`+id+`","proxy_node_id":""}`)).WithContext(ctx)
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
	req.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: trustedViewProof(s.token)})

	rec := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		s.handler().ServeHTTP(rec, req)
	}()

	// Allow the handler to reach the wait on probeDone, then confirm s.op is free.
	time.Sleep(80 * time.Millisecond)
	if !s.op.TryLock() {
		s.claudeAccounts.mu.Lock()
		delete(s.claudeAccounts.usageActive, hash)
		close(probeDone)
		s.claudeAccounts.mu.Unlock()
		<-finished
		t.Fatal("mutateClaudeAccounts held s.op while waiting for in-flight usage lookup")
	}
	s.op.Unlock()

	s.claudeAccounts.mu.Lock()
	delete(s.claudeAccounts.usageActive, hash)
	close(probeDone)
	s.claudeAccounts.mu.Unlock()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("mutateClaudeAccounts did not finish after usage lookup completed")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var view claudePanel
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("invalid reply JSON: %v", err)
	}
}
