package bmaexecutor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Quiesce takes no new work only when none is in progress, atomically: a
// tool call counts from its request until its result is reported, past its
// ack. Quiesced, a request that would start work is executor_busy before any
// ack (so the harness knows it did not run); tool.cancel is still served;
// Resume takes work again.
func work(c *Client) int { n, _ := c.Activity(); return n }

func TestClientQuiesce(t *testing.T) {
	requireUnix(t)
	ctx := testContext(t)
	core := newTestCore(t, CoreOptions{})
	if err := core.Register(NewProcessCapability(core, ProcessOptions{})); err != nil {
		t.Fatal(err)
	}
	b, client := attachInProcess(t, core, "cloud", nil)
	session := readySession(t, b, SessionAssignParams{SessionID: "sess_quiesce", Lease: Lease{Token: "lease"}})
	waitFor(t, func() bool { return work(client) == 0 })

	// A tool call running past its ack is work: no quiesce.
	started := filepath.Join(core.workspace("cloud", session.ID()), "started")
	done := make(chan ToolResultParams, 1)
	go func() {
		result, _ := session.CallTool(ctx, ToolCallParams{ToolCallID: "call_hold", Tool: ToolNameBash,
			Input: NewToolInput(ToolInput{Command: "touch started; sleep 30"})})
		done <- result
	}()
	waitFor(t, func() bool { _, err := os.Stat(started); return err == nil })
	if work(client) != 1 {
		t.Fatalf("work while a call runs = %d, want 1", work(client))
	}
	if client.Quiesce() {
		t.Fatal("quiesced while a tool call ran")
	}
	// Not quiesced: the harness's cancel ends the call; its result counts
	// until reported.
	if _, err := session.CancelTool(ctx, "call_hold", "test"); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.Outcome != ToolOutcomeCanceled {
		t.Fatalf("held call = %+v", result)
	}
	waitFor(t, func() bool { return work(client) == 0 })
	if _, last := client.Activity(); last.IsZero() {
		t.Fatal("no last work time after a call")
	}

	if !client.Quiesce() {
		t.Fatal("no quiesce with no work")
	}
	wantBusy := func(what string, err error) {
		t.Helper()
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeExecutorBusy {
			t.Fatalf("%s: err = %v, want executor_busy", what, err)
		}
	}
	// A tool call is refused before its ack: it never runs.
	refused := filepath.Join(core.workspace("cloud", session.ID()), "refused")
	_, err := session.CallTool(ctx, ToolCallParams{ToolCallID: "call_refused", Tool: ToolNameBash,
		Input: NewToolInput(ToolInput{Command: "touch refused"})})
	wantBusy("tool.call while quiesced", err)
	// A capability method (process.start) is refused too.
	var state ProcessState
	err = b.executor.Call(ctx, MethodProcessStart, ProcessStartParams{
		SessionID: session.ID(), ProcessID: "p_refused", Argv: []string{"touch", refused},
	}, &state)
	wantBusy("process.start while quiesced", err)
	if _, err := os.Stat(refused); !os.IsNotExist(err) {
		t.Fatalf("a refused call ran: %v", err)
	}
	if got := client.QuiesceRefused(); got != 2 {
		t.Fatalf("refused = %d, want 2", got)
	}
	// tool.cancel is still answered.
	if _, err := session.CancelTool(ctx, "call_unknown", "test"); err != nil {
		t.Fatalf("tool.cancel while quiesced: %v", err)
	}
	// The peer can receive the cancellation reply before dispatch returns.
	waitFor(t, func() bool { return work(client) == 0 })

	// Resume takes work again; a new Quiesce restarts the refusal count.
	client.Resume()
	if result, err := session.CallTool(ctx, ToolCallParams{ToolCallID: "call_after", Tool: ToolNameBash,
		Input: NewToolInput(ToolInput{Command: "true"})}); err != nil || result.IsError {
		t.Fatalf("call after resume = %+v err %v", result, err)
	}
	waitFor(t, func() bool { return work(client) == 0 })
	if !client.Quiesce() || client.QuiesceRefused() != 0 {
		t.Fatalf("second quiesce: refused %d", client.QuiesceRefused())
	}
}
