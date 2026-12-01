package bmaexecutor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A machine whose clock drifted keeps human control: with ttl_ms the gate
// times the lease on its monotonic clock and checks signed input against the
// grant's platform-clock expiry, never the machine's wall clock. The same
// grant sent as expires_at_ms alone is refused deadline_too_long on a clock
// 5 s behind (the defect ttl_ms removes).
func TestScreenControlLeaseSurvivesClockSkew(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		skew time.Duration // machine clock minus platform clock
	}{{"behind", -5 * time.Second}, {"ahead", 5 * time.Second}, {"in sync", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			// The platform's clock reads machine now - skew; its lease is 28 s.
			expires := time.Now().Add(-tc.skew).Add(28 * time.Second).UnixMilli()
			command := DesktopControlCommand{Action: "grant", Epoch: 1, LeaseID: "lease", Identity: "viewer",
				ExpiresAtMS: expires, TTLMS: 28000}

			if tc.skew < 0 {
				legacy := NewDesktopControlGate(&controlBackend{}, &controlNative{})
				defer legacy.Close()
				err := legacy.grant(t.Context(), 1, "lease", "viewer", time.UnixMilli(expires), public, "capture")
				var rejected *desktopControlRejection
				if !errors.As(err, &rejected) || rejected.reason != "deadline_too_long" {
					t.Fatalf("expires_at_ms alone on a clock 5 s behind: %v, want deadline_too_long", err)
				}
			}

			gate := NewDesktopControlGate(&controlBackend{}, &controlNative{})
			defer gate.Close()
			if err := gate.grantUntil(t.Context(), 1, "lease", "viewer", desktopControlLeaseEnd(command, time.Now()),
				command.ExpiresAtMS, public, "capture"); err != nil {
				t.Fatalf("ttl_ms grant: %v", err)
			}
			if err := gate.SignedInput(t.Context(), "viewer", deadlineInputPacket(t, public, private, expires, 1), 1920, 1080); err != nil {
				t.Fatalf("signed input of the grant: %v", err)
			}
			later := deadlineInputPacket(t, public, private, expires+1, 2)
			if err := gate.SignedInput(t.Context(), "viewer", later, 1920, 1080); err == nil {
				t.Fatal("expiry beyond the granted one accepted")
			}
			expired := deadlineInputPacket(t, public, private, expires-28001, 3)
			if err := gate.SignedInput(t.Context(), "viewer", expired, 1920, 1080); err == nil {
				t.Fatal("expiry already past on the platform's clock accepted")
			}
		})
	}
}

// ttl_ms keeps the gate's bound: more than 30 s is refused deadline_too_long.
func TestScreenControlTTLBound(t *testing.T) {
	gate := NewDesktopControlGate(&controlBackend{}, &controlNative{})
	defer gate.Close()
	command := DesktopControlCommand{ExpiresAtMS: time.Now().Add(31 * time.Second).UnixMilli(), TTLMS: 31000}
	err := gate.grantUntil(t.Context(), 1, "lease", "viewer", desktopControlLeaseEnd(command, time.Now()),
		command.ExpiresAtMS, make([]byte, ed25519.PublicKeySize), "capture")
	var rejected *desktopControlRejection
	if !errors.As(err, &rejected) || rejected.reason != "deadline_too_long" {
		t.Fatalf("ttl_ms 31000: %v, want deadline_too_long", err)
	}
}

// A refusal keeps its wire message and names the rejecting branch in
// data.reason; other errors pass unchanged.
func TestDesktopControlRPCErrorCarriesReason(t *testing.T) {
	err := desktopControlRPCError(rejectDesktopControl(ErrDesktopControl, "controller_busy", time.Now(), time.Now()))
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != CodeInternalError || rpc.Message != "desktop_control_not_current" ||
		rpc.Data == nil || rpc.Data.Reason != "controller_busy" || !errors.Is(err, ErrDesktopControl) {
		t.Fatalf("refusal = %#v", err)
	}
	err = desktopControlRPCError(rejectDesktopControl(ErrDesktopInputUnknown, "native_release_failed", time.Now(), time.Now()))
	if !errors.As(err, &rpc) || rpc.Message != "desktop_input_outcome_unknown" || rpc.Data.Reason != "native_release_failed" {
		t.Fatalf("unknown outcome = %#v", err)
	}
	if err := desktopControlRPCError(ErrDesktopControl); !errors.Is(err, ErrDesktopControl) {
		t.Fatalf("plain error = %v", err)
	}
}

// screen.live: with ttl_ms the publisher's lease ends ttl_ms after arrival,
// whatever expires_at_ms says on a skewed clock; without it, expires_at_ms.
func TestScreenLiveDeadline(t *testing.T) {
	now := time.Now()
	c := ScreenLiveCommand{ExpiresAtMS: now.Add(90 * time.Second).UnixMilli(), TTLMS: 30000}
	if got := c.Deadline(now); !got.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("ttl deadline = %s after now", got.Sub(now))
	}
	c.TTLMS = 0
	if got := c.Deadline(now); got.UnixMilli() != c.ExpiresAtMS {
		t.Fatalf("legacy deadline = %d, want %d", got.UnixMilli(), c.ExpiresAtMS)
	}
}

// Every heartbeat carries the executor's wall clock (sent_at_ms), so the
// platform can watch the machine's clock skew.
func TestHeartbeatCarriesWallClock(t *testing.T) {
	heartbeat := make(chan ExecutorHeartbeatParams, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/environments/env_test/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ExecutorTokenResponse{
				ExecutorID: "exec_test", Token: "jwt_test", ExpiresIn: 300,
				WSURL: "ws://" + r.Host + "/v1/environments/env_test/channel",
			})
		case "/v1/environments/env_test/channel":
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{ProtocolV11}})
			if err != nil {
				return
			}
			defer ws.CloseNow()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s := &testSession{ws: ws, log: newFrameLog()}
			go s.readLoop(ctx)
			if err := registerSession(ctx, s, 20); err != nil {
				return
			}
			frame, err := s.awaitRequest(ctx, "executor.heartbeat")
			if err != nil {
				return
			}
			var p ExecutorHeartbeatParams
			if json.Unmarshal(frame.Params, &p) == nil {
				select {
				case heartbeat <- p:
				default: // a later connection's heartbeat
				}
			}
			<-ctx.Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server.URL, fastReconnect)
	startTestClient(t, client)
	select {
	case p := <-heartbeat:
		if d := time.Since(time.UnixMilli(p.SentAtMS)); d < 0 || d > 5*time.Second {
			t.Fatalf("sent_at_ms %d is %s from now", p.SentAtMS, d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no heartbeat")
	}
}
