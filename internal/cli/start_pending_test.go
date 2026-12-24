package cli

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/lima-vm/lima/v2/pkg/store"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/vm/vmtest"
)

func TestStartPendingLeavesHostAgentRunning(t *testing.T) {
	dir := t.TempDir()
	if err := store.RecordHostAgentLaunch(dir, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	b := &vmtest.Fake{FailOn: map[string]error{"start": store.CheckHostAgentLaunch(dir)}}
	err := (&app{}).startVM(t.Context(), b, "working", io.Discard)
	if !errors.Is(err, vm.ErrStartPending) || strings.Contains(b.CallLog(), "stop working") {
		t.Fatalf("pending start: err=%v, calls=%v", err, b.CallLog())
	}
}

func TestProcessAccessFailureDoesNotStopAnExistingEnvironment(t *testing.T) {
	b := &vmtest.Fake{FailOn: map[string]error{"start": vm.ErrProcessAccessDenied}}
	err := (&app{}).startVM(t.Context(), b, "working", io.Discard)
	if !errors.Is(err, vm.ErrProcessAccessDenied) || strings.Contains(b.CallLog(), "stop working") {
		t.Fatalf("process access denied: err=%v, calls=%v", err, b.CallLog())
	}
}
