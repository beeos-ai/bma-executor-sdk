//go:build !windows

package bmaexecutor

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestProcessWriteApprovalDeduplicatesBeforeCommandStart(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")
	entered, allow := make(chan LaunchRequest, 2), make(chan struct{})
	var visits atomic.Int64
	h := newProcessHarness(t, CoreOptions{}, ProcessOptions{
		BashWriteApproval: true,
		Launch: func(ctx context.Context, req LaunchRequest) (LaunchSpec, error) {
			visits.Add(1)
			entered <- req
			select {
			case <-ctx.Done():
				return LaunchSpec{}, ctx.Err()
			case <-allow:
				return LaunchSpec{}, nil
			}
		},
	})
	params := approvedStart(h.session, marker)
	results := make(chan error, 2)
	go func() { _, err := h.start(t, params); results <- err }()
	submitted := <-entered
	if submitted.WriteApproval == nil || *submitted.WriteApproval != *params.WriteApproval {
		t.Fatalf("missing or changed write request: %+v", submitted.WriteApproval)
	}
	_, err := h.read(t, ProcessReadParams{ProcessID: params.ProcessID})
	if rpc := requireCode(t, err, CodeForbidden); rpc.Data.Reason != "permission_recovery_required" {
		t.Fatalf("pending read = %v", rpc)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command ran before approval: %v", err)
	}

	go func() { _, err := h.start(t, params); results <- err }()
	changed := params
	changed.WriteApproval = &BashWriteApproval{Scope: "workspace", Reason: "Use a wider write range."}
	_, err = h.start(t, changed)
	if rpc := requireCode(t, err, CodeConflict); rpc.Data.Reason != ReasonProcessIDSpecMismatch {
		t.Fatalf("changed approval = %v", rpc)
	}
	changed.WriteApproval = nil
	_, err = h.start(t, changed)
	requireCode(t, err, CodeConflict)

	close(allow)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	h.mustStart(t, params)
	if content, err := os.ReadFile(marker); err != nil || string(content) != "once\n" {
		t.Fatalf("command executions = %q (%v)", content, err)
	}
	if n := visits.Load(); n != 1 {
		t.Fatalf("approval visits = %d, want 1", n)
	}
}

func TestProcessWriteApprovalStopAndDenialAreTerminal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"denied", ReasonLocalConfirmationDenied},
		{"cancelled", "local_confirmation_cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "marker")
			pending, deny := make(chan struct{}, 2), make(chan struct{})
			h := newProcessHarness(t, CoreOptions{}, ProcessOptions{
				BashWriteApproval: true,
				Launch: func(ctx context.Context, _ LaunchRequest) (LaunchSpec, error) {
					pending <- struct{}{}
					select {
					case <-ctx.Done():
						return LaunchSpec{}, ctx.Err()
					case <-deny:
						return LaunchSpec{}, NewReasonError(CodeForbidden, ReasonLocalConfirmationDenied, "Denied.")
					}
				},
			})
			params := approvedStart(h.session, marker)
			done := make(chan error, 1)
			go func() { _, err := h.start(t, params); done <- err }()
			<-pending
			if tc.name == "denied" {
				close(deny)
			} else if err := h.executor.Call(testContext(t), MethodProcessTerminate,
				ProcessSignalParams{SessionID: h.session, ProcessID: params.ProcessID}, nil); err != nil {
				t.Fatal(err)
			}
			checkTerminal := func(err error) {
				t.Helper()
				if rpc := requireCode(t, err, CodeForbidden); rpc.Data == nil || rpc.Data.Reason != tc.reason {
					t.Fatalf("terminal refusal = %+v, want %s", rpc, tc.reason)
				}
			}
			checkTerminal(<-done)
			_, err := h.read(t, ProcessReadParams{ProcessID: params.ProcessID})
			checkTerminal(err)
			_, err = h.start(t, params)
			checkTerminal(err)
			if len(pending) != 0 {
				t.Fatal("terminal decision created another request")
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the command ran: %v", err)
			}
		})
	}
}

func TestUnsupportedProcessWriteApprovalFailsClosed(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")
	h := newProcessHarness(t, CoreOptions{}, ProcessOptions{BashWriteApproval: true})
	_, err := h.start(t, approvedStart(h.session, marker))
	if rpc := requireCode(t, err, CodeCapabilityUnavailable); rpc.Data.Capability != "process.write_approval" {
		t.Fatalf("unexpected capability refusal: %+v", rpc)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unsupported approval launched the command: %v", err)
	}
}

func approvedStart(session, marker string) ProcessStartParams {
	return ProcessStartParams{
		ProcessID: "p_approved", Argv: []string{"sh", "-c", "echo once >> \"$1\"", "sh", marker},
		Metadata: map[string]string{MetadataAgentSessionID: session, "tool_call_id": "t_approved"},
		WaitMS:   5000, WriteApproval: &BashWriteApproval{Scope: "file", Path: marker, Reason: "Write one marker."},
	}
}
