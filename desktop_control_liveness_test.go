package bmaexecutor

import (
	"context"
	"errors"
	"testing"
	"time"
)

func rejectionReason(err error) string {
	var rejected *desktopControlRejection
	if errors.As(err, &rejected) {
		return rejected.reason
	}
	return ""
}

func gateState(g *DesktopControlGate) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state
}

type heartbeatNative struct {
	controlNative
	pulses int
	err    error
}

func (n *heartbeatNative) InputHeartbeat(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded heartbeat")
	}
	n.pulses++
	return n.err
}

func TestControlForwardsOnlyCurrentMediaHeartbeats(t *testing.T) {
	n := &heartbeatNative{}
	g := NewDesktopControlGate(nil, n)
	defer g.Close()
	ctx := context.Background()
	grant := func() {
		t.Helper()
		if err := g.Grant(ctx, 1, "l", "v", time.Now().Add(20*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	if err := g.HumanInput(ctx, 1, "l", "v", 1, DesktopInputEvent{Type: "key", Keysym: 0xffe3, Down: true}); err != nil {
		t.Fatal(err)
	}
	grant() // A platform renewal cannot keep the worker holding the key.
	if err := g.Heartbeat(1, "l", "someone_else"); !errors.Is(err, ErrDesktopControl) || n.pulses != 0 {
		t.Fatalf("invalid pulse: %v, forwarded %d", err, n.pulses)
	}
	if err := g.Heartbeat(1, "l", "v"); err != nil || n.pulses != 1 {
		t.Fatalf("heartbeat: %v, forwarded %d", err, n.pulses)
	}
	if err := g.HumanInput(ctx, 1, "l", "v", 2, DesktopInputEvent{Type: "heartbeat"}); err != nil || n.pulses != 2 || !n.held {
		t.Fatalf("human input heartbeat: %v, forwarded %d, held %v", err, n.pulses, n.held)
	}
	n.err = errors.New("worker unavailable")
	if err := g.Heartbeat(1, "l", "v"); !errors.Is(err, n.err) {
		t.Fatalf("worker error not propagated: %v", err)
	}
	if err := g.Release(ctx, 1, "l", false); err != nil {
		t.Fatal(err)
	}
	if err := g.Heartbeat(1, "l", "v"); !errors.Is(err, ErrDesktopControl) || n.pulses != 3 {
		t.Fatalf("late heartbeat: %v, forwarded %d", err, n.pulses)
	}
}

// A controller whose media channel is still joining (no input, no heartbeat
// yet) keeps the lease longer than a few seconds: a flaky network joins in
// 5-10 s.
func TestControlLivenessCoversSlowMediaJoin(t *testing.T) {
	g := NewDesktopControlGate(&controlBackend{}, &controlNative{})
	defer g.Close()
	if err := g.Grant(context.Background(), 1, "l", "v", time.Now().Add(28*time.Second)); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	left := time.Until(g.heartbeat)
	g.mu.Unlock()
	if left < 14*time.Second {
		t.Fatalf("controller liveness after grant is %v, want about 15 s", left)
	}
}

// A platform renew proves the controller is alive: it keeps a lease whose
// media channel has been silent, instead of the gate dropping it under the
// renewed platform lease.
func TestControlRenewKeepsSilentControllerLive(t *testing.T) {
	ctx := context.Background()
	g := NewDesktopControlGate(&controlBackend{}, &controlNative{})
	defer g.Close()
	key := make([]byte, 32)
	if err := g.grant(ctx, 1, "l", "v", time.Now().Add(28*time.Second), key, "media"); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.heartbeat = time.Now().Add(100 * time.Millisecond)
	g.armLocked()
	g.mu.Unlock()
	if err := g.grant(ctx, 1, "l", "v", time.Now().Add(28*time.Second), key, "media"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if state := gateState(g); state != "human" {
		t.Fatalf("renewed lease of a silent controller ended: state %s", state)
	}
	if err := g.HumanInput(ctx, 1, "l", "v", 1, DesktopInputEvent{Type: "heartbeat"}); err != nil {
		t.Fatalf("controller back after renew: %v", err)
	}
}

// A renew after the gate already dropped the lease stays refused as
// current_lease_mismatch: the platform answers it definitively.
func TestControlRenewAfterLapseIsCurrentLeaseMismatch(t *testing.T) {
	ctx := context.Background()
	g := NewDesktopControlGate(&controlBackend{}, &controlNative{})
	defer g.Close()
	key := make([]byte, 32)
	if err := g.grant(ctx, 1, "l", "v", time.Now().Add(28*time.Second), key, "media"); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.heartbeat = time.Now().Add(-time.Millisecond)
	g.armLocked()
	g.mu.Unlock()
	for deadline := time.Now().Add(time.Second); gateState(g) != "released"; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("lapsed lease not released")
		}
	}
	err := g.grant(ctx, 1, "l", "v", time.Now().Add(28*time.Second), key, "media")
	if reason := rejectionReason(err); reason != "current_lease_mismatch" {
		t.Fatalf("renew after lapse: %v (reason %q)", err, reason)
	}
}

// Held keys are released when the media channel goes quiet, but the lease
// stays: the controller's input is admitted again when it comes back.
func TestControlIdleChannelReleasesHeldInputButKeepsLease(t *testing.T) {
	ctx := context.Background()
	n := &controlNative{}
	g := NewDesktopControlGate(&controlBackend{}, n)
	defer g.Close()
	if err := g.Grant(ctx, 1, "l", "v", time.Now().Add(28*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := g.HumanInput(ctx, 1, "l", "v", 1, DesktopInputEvent{Type: "key", Keysym: 0xffe1, Down: true}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		n.mu.Lock()
		held := n.held
		n.mu.Unlock()
		if !held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("held key survived a silent media channel")
		}
	}
	if state := gateState(g); state != "human" {
		t.Fatalf("idle channel ended the lease: state %s", state)
	}
	if err := g.HumanInput(ctx, 1, "l", "v", 2, DesktopInputEvent{Type: "key", Keysym: 0xffe1, Down: false}); err != nil {
		t.Fatalf("controller input after idle release: %v", err)
	}
}

// A handback of a lease the gate released without handback is refused with
// the same reason as a renew of it.
func TestControlLateHandbackIsCurrentLeaseMismatch(t *testing.T) {
	ctx := context.Background()
	g := NewDesktopControlGate(&controlBackend{}, &controlNative{})
	defer g.Close()
	if err := g.Grant(ctx, 1, "l", "v", time.Now().Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, 1, "l", false); err != nil {
		t.Fatal(err)
	}
	err := g.Release(ctx, 1, "l", true)
	if !errors.Is(err, ErrDesktopControl) || rejectionReason(err) != "current_lease_mismatch" {
		t.Fatalf("late handback: %v (reason %q)", err, rejectionReason(err))
	}
}
