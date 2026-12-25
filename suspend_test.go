package bmaexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// suspendServer registers every control channel and then neither answers nor
// closes it, as the platform end of a connection looks to a host that was
// suspended (a paused sandbox, a sleeping laptop): nothing tells the executor
// that the connection is dead. With closeFirst the first channel closes right
// after registering instead.
type suspendServer struct {
	closeFirst atomic.Bool
	registered chan time.Time
	frames     chan *frameLog
}

func startSuspendServer(t *testing.T) (*suspendServer, *httptest.Server) {
	t.Helper()
	s := &suspendServer{registered: make(chan time.Time, 8), frames: make(chan *frameLog, 8)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/environments/env_test/token", "/v1/machines/mch_test/token":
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
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			session := &testSession{ws: ws, log: newFrameLog()}
			go session.readLoop(ctx)
			if err := registerSession(ctx, session, 60000); err != nil {
				return
			}
			s.frames <- session.log
			s.registered <- time.Now()
			if s.closeFirst.CompareAndSwap(true, false) {
				_ = ws.Close(websocket.StatusServiceRestart, "node replaced")
				return
			}
			<-ctx.Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return s, server
}

// skewableWallClock lets a test move the wall clock ahead of the monotonic
// one, which is what a host sees after a suspend.
func skewableWallClock(client *Client) *atomic.Int64 {
	var skew atomic.Int64
	client.wallNow = func() time.Time { return time.Now().Round(0).Add(time.Duration(skew.Load())) }
	return &skew
}

// bmadBackoff is the reconnect backoff machine executors run with (bmad: 1s
// doubling to 5s); the heartbeat interval (60s here) and RequestTimeout (30s,
// the default) are what would otherwise bound noticing the dead connection.
func bmadBackoff(o *Options) {
	o.ReconnectBaseDelay = time.Second
	o.ReconnectMaxDelay = 5 * time.Second
	o.RequestTimeout = DefaultRequestTimeout
}

// After a suspend the client drops its connection and registers again at once,
// without waiting for a heartbeat to time out or for a reconnect backoff.
func TestClientReconnectsAtOnceWhenTheHostResumes(t *testing.T) {
	s, server := startSuspendServer(t)
	client := newTestClient(t, server.URL, bmadBackoff)
	skew := skewableWallClock(client)
	startTestClient(t, client)
	<-s.registered

	// Nothing happens without a suspend: the dead connection stays.
	select {
	case <-s.registered:
		t.Fatal("client reconnected without a suspend")
	case <-time.After(2 * suspendCheckInterval):
	}

	resumed := time.Now()
	skew.Store(int64(10 * time.Minute))
	select {
	case at := <-s.registered:
		if took := at.Sub(resumed); took > suspendCheckInterval+time.Second {
			t.Fatalf("registered again %s after the resume, want within one check and a connect", took)
		}
	case <-client.Done():
		t.Fatalf("client ended: %v", client.Err())
	case <-time.After(10 * time.Second):
		t.Fatal("client kept the connection it had before the suspend")
	}
}

// A client waiting out a reconnect backoff when the host suspends tries again
// as soon as it resumes instead of sleeping out the rest of the backoff.
func TestClientRetriesAtOnceWhenTheHostResumesDuringABackoff(t *testing.T) {
	s, server := startSuspendServer(t)
	s.closeFirst.Store(true)
	client := newTestClient(t, server.URL, func(o *Options) {
		o.ReconnectBaseDelay = 20 * time.Second // the first retry waits 10–20s
		o.ReconnectMaxDelay = 20 * time.Second
	})
	skew := skewableWallClock(client)
	startTestClient(t, client)
	<-s.registered
	deadline := time.Now().Add(2 * time.Second)
	for client.State() != ConnectionStateDisconnected {
		if time.Now().After(deadline) {
			t.Fatalf("state = %s, want disconnected after the close", client.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(suspendCheckInterval) // the client has read the clocks once

	resumed := time.Now()
	skew.Store(int64(time.Hour))
	select {
	case at := <-s.registered:
		if took := at.Sub(resumed); took > suspendCheckInterval+time.Second {
			t.Fatalf("registered again %s after the resume, want within one check and a connect", took)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("client slept out its backoff after the resume")
	}
}

// After a resume the network is often not back yet: failed attempts are
// retried quickly instead of on the doubling backoff, and the executor is told.
func TestClientRetriesQuicklyWhileTheNetworkReturnsAfterAResume(t *testing.T) {
	s, server := startSuspendServer(t)
	var offline atomic.Bool
	var failed atomic.Int32
	resumes := make(chan struct{}, 4)
	client := newTestClient(t, server.URL, func(o *Options) {
		o.ReconnectBaseDelay = 20 * time.Second
		o.ReconnectMaxDelay = 20 * time.Second
		o.OnHostResumed = func() { resumes <- struct{}{} }
		dial := WebSocketDialer(http.DefaultClient)
		o.Dial = func(ctx context.Context, token ExecutorTokenResponse, protocol string, target ChannelTarget) (Conn, error) {
			if offline.Load() {
				failed.Add(1)
				return nil, errors.New("network is down")
			}
			return dial(ctx, token, protocol, target)
		}
	})
	skew := skewableWallClock(client)
	startTestClient(t, client)
	<-s.registered
	time.Sleep(suspendCheckInterval) // the client has read the clocks once

	offline.Store(true)
	skew.Store(int64(10 * time.Minute))
	select {
	case <-resumes:
	case <-time.After(5 * time.Second):
		t.Fatal("OnHostResumed was not called")
	}
	deadline := time.Now().Add(5 * time.Second)
	for failed.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d attempts in 5s after the resume, want at least 3", failed.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	offline.Store(false)
	select {
	case <-s.registered:
	case <-time.After(3 * time.Second):
		t.Fatal("client did not register soon after the network returned")
	}
}

// A reconnect attempt the host was suspended with hangs on a dead connection:
// the resume ends it and tries again.
func TestClientEndsAHungAttemptWhenTheHostResumes(t *testing.T) {
	s, server := startSuspendServer(t)
	s.closeFirst.Store(true)
	hung := make(chan struct{}, 1)
	var dials atomic.Int32
	client := newTestClient(t, server.URL, func(o *Options) {
		o.ReconnectBaseDelay = 10 * time.Millisecond
		dial := WebSocketDialer(http.DefaultClient)
		o.Dial = func(ctx context.Context, token ExecutorTokenResponse, protocol string, target ChannelTarget) (Conn, error) {
			if dials.Add(1) == 2 {
				hung <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return dial(ctx, token, protocol, target)
		}
	})
	skew := skewableWallClock(client)
	startTestClient(t, client)
	<-s.registered
	<-hung
	time.Sleep(suspendCheckInterval) // the client has read the clocks once

	skew.Store(int64(time.Hour))
	select {
	case <-s.registered:
	case <-time.After(3 * time.Second):
		t.Fatal("client stayed in the attempt it was suspended with")
	}
}

// A failed immediate dial must not turn a dark wake into a tight retry loop.
func TestResumeRetryBudget(t *testing.T) {
	_, server := startSuspendServer(t)
	c := newTestClient(t, server.URL, func(o *Options) { o.Random = func() float64 { return 0 } })
	c.resumedAt = time.Now()
	elapsed := time.Duration(0)
	for attempt := 1; attempt <= 6; attempt++ {
		elapsed += c.reconnectDelay(attempt)
	}
	if elapsed < 30*time.Second {
		t.Fatalf("seventh attempt after %v, want at least 30s", elapsed)
	}
}

func TestResumeOfflineRecovery(t *testing.T) {
	s, server := startSuspendServer(t)
	var up atomic.Bool
	var dials atomic.Int32
	client := newTestClient(t, server.URL, func(o *Options) {
		dial := WebSocketDialer(http.DefaultClient)
		o.Dial = func(ctx context.Context, token ExecutorTokenResponse, protocol string, target ChannelTarget) (Conn, error) {
			dials.Add(1)
			return dial(ctx, token, protocol, target)
		}
	})
	client.SetNetworkProbe(up.Load)
	startTestClient(t, client)
	<-s.registered
	client.resumed(time.Minute)
	for range 3 {
		client.resumed(time.Minute)
	}
	time.Sleep(1100 * time.Millisecond)
	if dials.Load() != 1 {
		t.Fatal("offline wake dialed")
	}
	up.Store(true)
	select {
	case <-s.registered:
	case <-time.After(2 * time.Second):
		t.Fatal("route recovered during backoff")
	}
	if dials.Load() != 2 {
		t.Fatal("duplicate dials")
	}
}

func TestDevicePermissionsUseSameConnection(t *testing.T) {
	s, server := startSuspendServer(t)
	c := newTestClient(t, server.URL, func(o *Options) {
		o.EnvironmentID, o.MachineID = "", "mch_test"
		o.Capabilities.ComputerUse = true
		o.Capabilities.BrowserUse = true
		o.Capabilities.Display = json.RawMessage(`{"screen_live":true}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c.ServeAgent(nil, AgentCapability{})
	if err := c.UpdateDevicePermissions(ctx, true, true); err == nil {
		t.Fatal("missing handlers accepted")
	}
	handler := func(context.Context, ToolCallParams, func(string)) (ToolResultParams, error) {
		return ToolResultParams{}, nil
	}
	for _, name := range []string{ToolNameComputerObserve, ToolNameComputerAction, ToolNameRead, ToolNameWrite} {
		c.setToolHandler(name, handler)
	}
	if err := c.UpdateDevicePermissions(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	if caps := c.registeredCapabilities(); caps.ComputerUse || caps.BrowserUse || caps.Files.Enabled || caps.RemoteBrain != nil {
		t.Fatal("dormant tools advertised")
	}
	startTestClient(t, c)
	<-s.registered
	frames := <-s.frames
	conn := c.currentConn()
	for _, on := range []bool{true, false} {
		if err := c.UpdateDevicePermissions(ctx, on, on); err != nil {
			t.Fatal(err)
		}
		frame, err := frames.await(ctx, func(f rpcInbound) bool { return f.Method == MethodExecutorCapabilitiesUpdate })
		if err != nil {
			t.Fatal(err)
		}
		var update ExecutorCapabilitiesUpdateParams
		if err := json.Unmarshal(frame.Params, &update); err != nil {
			t.Fatal(err)
		}
		a := update.Capabilities
		if a.ComputerUse != on || a.BrowserUse != on || a.Files.Enabled != on || (a.RemoteBrain != nil && a.RemoteBrain.Enabled) != on || a.Agent == nil || !a.Agent.Enabled || len(a.Display) == 0 || a.MaxControlFrameBytes == 0 || c.currentConn() != conn || c.registeredCapabilities().ComputerUse != on {
			t.Fatalf("update lost state: %+v", a)
		}
	}
}

func TestResumePathNotificationExpeditesOnlyOneRetry(t *testing.T) {
	for _, offline := range []bool{true, false} {
		_, server := startSuspendServer(t)
		c := newTestClient(t, server.URL, nil)
		c.SetNetworkProbe(func() bool { return true })
		c.resumedAt = time.Now()
		c.networkDown = offline
		fired := make(chan struct{}, 1)
		c.reconnectTimer = time.AfterFunc(time.Minute, func() { fired <- struct{}{} })
		c.NotifyNetworkChange()
		select {
		case <-fired:
		case <-time.After(time.Second):
			t.Fatal("path update did not wake existing timer")
		}
		c.reconnectTimer = time.AfterFunc(time.Minute, func() { fired <- struct{}{} })
		for range 10 {
			c.NotifyNetworkChange()
		}
		if !c.reconnectTimer.Stop() {
			t.Fatal("duplicate path updates consumed the next delay")
		}
	}
}

func TestConnectionTimingAndLivePathChange(t *testing.T) {
	s, server := startSuspendServer(t)
	c := newTestClient(t, server.URL, nil)
	c.SetNetworkProbe(func() bool { return true })
	stages := make(chan string, 16)
	c.SetConnectionTiming(func(stage string, elapsed time.Duration, err error) {
		if err != nil || elapsed < 0 {
			t.Errorf("unexpected timing %s %v %v", stage, elapsed, err)
		}
		stages <- stage
	})
	startTestClient(t, c)
	<-s.registered
	conn := c.currentConn()
	for range 5 {
		c.NotifyNetworkChange()
	}
	for _, stage := range []string{"token", "websocket", "register"} {
		select {
		case actual := <-stages:
			if actual != stage {
				t.Fatalf("got %q want %q", actual, stage)
			}
		default:
			t.Fatalf("missing stage %q", stage)
		}
	}
	if conn == nil || c.currentConn() != conn {
		t.Fatal("path change disrupted healthy connection")
	}
}

func TestResumeNetworkWait(t *testing.T) {
	for _, notify := range []bool{true, false} {
		s, server := startSuspendServer(t)
		client := newTestClient(t, server.URL, nil)
		client.SetNetworkProbe(func() bool { return true })
		client.SetResumeNetworkWait(150*time.Millisecond, time.Second)
		startTestClient(t, client)
		<-s.registered
		start := time.Now()
		client.resumed(time.Minute)
		if notify {
			client.NotifyNetworkChange()
			client.NotifyNetworkChange()
		}
		select {
		case at := <-s.registered:
			elapsed := at.Sub(start)
			if notify && (elapsed < 150*time.Millisecond || elapsed >= time.Second) {
				t.Fatalf("path update registered after %v", elapsed)
			}
			if !notify && elapsed < time.Second {
				t.Fatalf("fallback registered early after %v", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("resume waited indefinitely")
		}
	}
}
