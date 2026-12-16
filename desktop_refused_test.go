package bmaexecutor

import (
	"context"
	"errors"
	"testing"
	"time"
)

// refusingNative refuses the events refuse says, confirmed not dispatched.
type refusingNative struct {
	controlNative
	refuse      func(DesktopInputEvent) bool
	releaseFail bool
}

func (n *refusingNative) Apply(ctx context.Context, e DesktopInputEvent) error {
	if n.refuse(e) {
		return &DesktopInputRefusal{Code: "window_needs_local_user"}
	}
	return n.controlNative.Apply(ctx, e)
}

func (n *refusingNative) ReleaseAll(ctx context.Context) error {
	if n.releaseFail {
		return errors.New("release failed")
	}
	return n.controlNative.ReleaseAll(ctx)
}

// A confirmed refusal keeps control and releases what was held before it: a
// Ctrl pressed before the refused event does not stay down. Input continues.
func TestRefusedInputKeepsControlAndReleasesHeldInput(t *testing.T) {
	refuseB := func(e DesktopInputEvent) bool { return e.Type == "key" && e.Keysym == 'b' }
	n := &refusingNative{refuse: refuseB}
	g := NewDesktopControlGate(&controlBackend{}, n)
	defer g.Close()
	ctx := context.Background()
	if err := g.Grant(ctx, 1, "lease", "viewer", time.Now().Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := g.HumanInput(ctx, 1, "lease", "viewer", 1, DesktopInputEvent{Type: "key", Keysym: 0xffe3, Down: true}); err != nil {
		t.Fatal(err)
	}
	before := n.released
	err := g.HumanInput(ctx, 1, "lease", "viewer", 2, DesktopInputEvent{Type: "key", Keysym: 'b', Down: true})
	if !errors.Is(err, ErrDesktopInputRefused) || ScreenInputRefusal(err) != "window_needs_local_user" {
		t.Fatalf("refusal = %v (%q)", err, ScreenInputRefusal(err))
	}
	if n.released != before+1 || n.held {
		t.Fatalf("held input not released: released %d -> %d, held %v", before, n.released, n.held)
	}
	if g.state != "human" {
		t.Fatalf("state = %s, want human: a confirmed refusal keeps control", g.state)
	}
	if err := g.HumanInput(ctx, 1, "lease", "viewer", 3, DesktopInputEvent{Type: "key", Keysym: 'a', Down: true}); err != nil {
		t.Fatalf("input after a refusal = %v", err)
	}
}

// A refusal whose release is not confirmed is as uncertain as any native
// failure: control is blocked.
func TestRefusedInputWithFailedReleaseBlocks(t *testing.T) {
	n := &refusingNative{refuse: func(DesktopInputEvent) bool { return true }}
	g := NewDesktopControlGate(&controlBackend{}, n)
	defer g.Close()
	ctx := context.Background()
	if err := g.Grant(ctx, 1, "lease", "viewer", time.Now().Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	n.releaseFail = true
	err := g.HumanInput(ctx, 1, "lease", "viewer", 1, DesktopInputEvent{Type: "key", Keysym: 'b', Down: true})
	if !errors.Is(err, ErrDesktopInputUnknown) || g.state != "blocked" {
		t.Fatalf("err = %v, state = %s; want unknown and blocked", err, g.state)
	}
}

func TestRefusalCodeIsSanitized(t *testing.T) {
	for code, want := range map[string]string{"window_needs_local_user": "window_needs_local_user", "Bad-Code": "input_refused", "": "input_refused"} {
		if got := ScreenInputRefusal(&DesktopInputRefusal{Code: code}); got != want {
			t.Errorf("%q -> %q, want %q", code, got, want)
		}
	}
}
