//go:build !windows

package bmaexecutor

import (
	"encoding/base64"
	"testing"
)

// The harness reads again after the last nonempty chunk, even at EOF.
// Quiescing in either gap breaks peers that cannot retry a busy read.
func TestProcessQuiesceUntilFinalRead(t *testing.T) {
	h := newProcessHarness(t, CoreOptions{}, ProcessOptions{})
	start := ProcessStartParams{ProcessID: "p_read", Stderr: StderrMerge, WaitMS: 5000,
		Argv: []string{"sh", "-c", "printf abc; exit 7"}}
	state := h.mustStart(t, start)
	if state.State != ProcessExited || state.ExitCode == nil || *state.ExitCode != 7 {
		t.Fatalf("expected completed process with exit 7, got %+v", state)
	}
	// A duplicate start must not take a second hold.
	h.mustStart(t, start)
	read := ProcessReadParams{ProcessID: start.ProcessID, MaxBytes: 2, WaitMS: 1000}
	for _, want := range []string{"ab", "c", ""} {
		if h.client.Quiesce() {
			t.Fatalf("quiesced before reading cursor %d", read.Cursor)
		}
		r, err := h.read(t, read)
		if err != nil || r.Data != base64.StdEncoding.EncodeToString([]byte(want)) || r.Gap || r.State != ProcessExited {
			t.Fatalf("read at %d: %+v err %v", read.Cursor, r, err)
		}
		read.Cursor = r.NextCursor
	}
	waitFor(t, func() bool { return work(h.client) == 0 })
	// Repeated terminal reads cannot release another process's hold.
	start.ProcessID = "p_unread"
	h.mustStart(t, start)
	if _, err := h.read(t, read); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return work(h.client) == 1 })
	stop := SessionStopParams{SessionID: h.session, Reason: "test"}
	if err := h.executor.Call(testContext(t), MethodSessionStop, stop, &SessionStopResult{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return work(h.client) == 0 })
	if !h.client.Quiesce() {
		t.Fatal("stopped session still holds a process")
	}
}
