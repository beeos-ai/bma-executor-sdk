package bmaexecutor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

const DesktopControlMethod = "screen.control"

type DesktopControlCommand struct {
	SessionID   string `json:"session_id"`
	Action      string `json:"action"`
	MachineID   string `json:"machine_id"`
	Epoch       uint64 `json:"epoch"`
	LeaseID     string `json:"lease_id"`
	Identity    string `json:"identity,omitempty"`
	InputKey    string `json:"input_key,omitempty"`
	ExpiresAtMS int64  `json:"expires_at_ms,omitempty"`
	// TTLMS is the lease from when the command arrives (contract 2.900.0);
	// it is timed on the monotonic clock and wins over ExpiresAtMS, which
	// then only names the grant signed input packets carry.
	TTLMS int64 `json:"ttl_ms,omitempty"`
}
type DesktopInputMessage struct {
	Epoch    uint64            `json:"epoch"`
	LeaseID  string            `json:"lease_id"`
	Identity string            `json:"identity"`
	Sequence uint64            `json:"seq"`
	Event    DesktopInputEvent `json:"event"`
	Packet   json.RawMessage   `json:"packet,omitempty"`
	Width    float64           `json:"width,omitempty"`
	Height   float64           `json:"height,omitempty"`
}

func (c *Client) ServeDesktopControl(g *DesktopControlGate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g == nil || g.native == nil || c.options.MachineID == "" || c.state != ConnectionStateDisconnected {
		return errors.New("desktop_control_requires_machine_host")
	}
	var display map[string]any
	_ = json.Unmarshal(c.options.Capabilities.Display, &display)
	if display == nil {
		display = map[string]any{}
	}
	display["screen_control"] = true
	c.options.Capabilities.Display, _ = json.Marshal(display)
	c.requestHandlers[DesktopControlMethod] = decodeThen(func(ctx context.Context, p DesktopControlCommand) (map[string]bool, error) {
		if p.MachineID != c.options.MachineID {
			return nil, &RPCError{Code: CodeInvalidParams, Message: "invalid_control_binding"}
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var err error
		switch p.Action {
		case "grant", "renew":
			key, e := base64.RawURLEncoding.DecodeString(p.InputKey)
			if e != nil || len(key) != 32 {
				return nil, ErrDesktopControl
			}
			err = g.grantUntil(ctx, p.Epoch, p.LeaseID, p.Identity, desktopControlLeaseEnd(p, time.Now()), p.ExpiresAtMS, key, p.SessionID)
		case "release", "handback":
			err = g.Release(ctx, p.Epoch, p.LeaseID, p.Action == "handback")
		default:
			err = ErrDesktopControl
		}
		if err != nil {
			c.log(LogWarn, desktopControlDiagnostic(p.Action, err), nil)
			return nil, desktopControlRPCError(err)
		}
		return map[string]bool{"accepted": true}, nil
	})
	return nil
}

// desktopControlLeaseEnd is where the lease of a grant or renew that arrived
// at now ends on this executor: TTLMS after now on the monotonic clock, so a
// machine clock that drifted cannot refuse it; without TTLMS (an older
// platform) ExpiresAtMS on the wall clock.
func desktopControlLeaseEnd(p DesktopControlCommand, now time.Time) time.Time {
	if p.TTLMS > 0 {
		return now.Add(time.Duration(p.TTLMS) * time.Millisecond)
	}
	return time.UnixMilli(p.ExpiresAtMS)
}

// desktopControlRPCError keeps the refusal's wire message and adds the
// rejecting branch as data.reason (contract 2.900.0), so the platform sees why
// (deadline_too_long, controller_busy, stale_epoch...). The result is still
// the rejection for errors.Is / errors.As.
func desktopControlRPCError(err error) error {
	var rejected *desktopControlRejection
	if !errors.As(err, &rejected) {
		return err
	}
	return desktopControlRefusal{cause: err,
		rpc: &RPCError{Code: CodeInternalError, Message: err.Error(), Data: &JSONRPCErrorData{Reason: rejected.reason}}}
}

// desktopControlRefusal is a rejection answered as rpc.
type desktopControlRefusal struct {
	cause error
	rpc   *RPCError
}

func (e desktopControlRefusal) Error() string   { return e.cause.Error() }
func (e desktopControlRefusal) Unwrap() []error { return []error{e.rpc, e.cause} }
