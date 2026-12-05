package bmaexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
)

func validateWriteStart(params ProcessStartParams, raw json.RawMessage) error {
	approval := params.WriteApproval
	if approval == nil {
		return invalidParams("write_approval must be an object")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return invalidParams("write_approval must be an object")
	}
	for name := range fields {
		if name != "scope" && name != "path" && name != "reason" {
			return invalidParams("unexpected write_approval field")
		}
	}
	if params.FileTransfer != nil || params.PackageInstall != nil || params.IOMode != "" ||
		params.GitCredentials || params.Stdin == StdinOpen ||
		params.SessionID == "" || params.Metadata[MetadataAgentSessionID] != params.SessionID ||
		params.Metadata["tool_call_id"] == "" || params.Metadata["initiator"] != "" {
		return invalidParams("write_approval requires an agent command with closed stdin")
	}
	if strings.TrimSpace(approval.Reason) == "" || len(approval.Reason) > 500 ||
		strings.ContainsFunc(approval.Reason, unicode.IsControl) {
		return invalidParams("write_approval.reason must be a short explanation")
	}
	switch approval.Scope {
	case "file":
		if !filepath.IsAbs(approval.Path) || len(approval.Path) > maxArgBytes ||
			strings.ContainsFunc(approval.Path, unicode.IsControl) {
			return invalidParams("write_approval.path must be an absolute file path")
		}
	case "workspace":
		if _, supplied := fields["path"]; supplied {
			return invalidParams("write_approval.path is only for file scope")
		}
	default:
		return invalidParams("write_approval.scope must be file or workspace")
	}
	return nil
}

type writeStart struct {
	specHash string
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	err      error // published by closing done, or read with the table lock
}

// beginStart checks a replay and reserves the approval in one lock. The
// launch hook runs outside the lock while identical starts share its decision.
func (t *processTable) beginStart(ctx context.Context, params ProcessStartParams, hash string) (*process, *writeStart, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if proc := t.processes[params.ProcessID]; proc != nil {
		if proc.specHash != hash {
			return nil, nil, false, conflict(ReasonProcessIDSpecMismatch)
		}
		return proc, nil, false, nil
	}
	if start := t.writeStarts[params.ProcessID]; start != nil {
		if start.specHash != hash {
			return nil, nil, false, conflict(ReasonProcessIDSpecMismatch)
		}
		return nil, start, false, nil
	}
	if t.runningLocked() >= MaxProcessesPerSession {
		return nil, nil, false, busy("process limit reached")
	}
	if params.WriteApproval == nil {
		return nil, nil, false, nil
	}
	if len(t.writeStarts)-len(t.endedWriteStarts) >= MaxProcessesPerSession {
		return nil, nil, false, busy("too many pending write approvals")
	}
	ctx, cancel := context.WithCancel(ctx)
	start := &writeStart{specHash: hash, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	if t.writeStarts == nil {
		t.writeStarts = make(map[string]*writeStart)
	}
	t.writeStarts[params.ProcessID] = start
	return nil, start, true, nil
}

func (t *processTable) finishWriteStart(id string, start *writeStart, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	start.cancel()
	start.err = err
	close(start.done)
	var rpc *RPCError
	if err == nil || errors.As(err, &rpc) && rpc.Data != nil && rpc.Data.Reason == "permission_recovery_required" {
		// OS capture permission has its own recovery and hasn't started the command.
		delete(t.writeStarts, id)
		return
	}
	t.endedWriteStarts = append(t.endedWriteStarts, id)
	if len(t.endedWriteStarts) > maxRetainedEnded {
		delete(t.writeStarts, t.endedWriteStarts[0])
		t.endedWriteStarts = t.endedWriteStarts[1:]
	}
}

func (t *processTable) replayWriteStart(ctx context.Context, params ProcessStartParams, start *writeStart) (any, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-start.done:
	}
	if start.err != nil {
		return nil, start.err
	}
	proc, err := t.get(params.ProcessID)
	if err != nil {
		return nil, err
	}
	return waitState(proc, params.WaitMS), nil
}

func (t *processTable) readProcess(id string) (*process, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if proc := t.processes[id]; proc != nil {
		return proc, nil
	}
	if start := t.writeStarts[id]; start != nil {
		if start.err != nil {
			return nil, start.err
		}
		return nil, NewReasonError(CodeForbidden, "permission_recovery_required", "Waiting for the write approval of the original command.")
	}
	return nil, &RPCError{Code: CodeNotFound, Message: "process not found"}
}

func (t *processTable) cancelWriteStart(id string) (*process, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if proc := t.processes[id]; proc != nil {
		return proc, nil
	}
	if start := t.writeStarts[id]; start != nil {
		start.cancel()
		return nil, nil
	}
	return nil, &RPCError{Code: CodeNotFound, Message: "process not found"}
}

func writeStartCancelled() *RPCError {
	return NewReasonError(CodeForbidden, "local_confirmation_cancelled", "The command was cancelled before it started.")
}
