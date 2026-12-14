//go:build !windows

package bmaexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The exported local route (ADR-0029 S3b): its options, and the parts of its
// gate the conformance suite does not drive (the suite's rigs never present an
// approval id with the call).

func newLocalRoute(t *testing.T, mutate func(*LocalToolRouteOptions)) (*LocalToolRoute, LocalToolRouteOptions) {
	t.Helper()
	root := t.TempDir()
	core, err := NewCore(CoreOptions{WorkRoot: root})
	noErr(t, err)
	t.Cleanup(core.Close)
	workspace := filepath.Join(root, "ws")
	noErr(t, os.MkdirAll(workspace, 0o755))
	opts := LocalToolRouteOptions{Core: core, StateDir: t.TempDir(), SessionID: rigSession, TurnID: rigTurn, Workspace: workspace,
		ToolPolicy: map[string]string{"bash": "ask"}}
	if mutate != nil {
		mutate(&opts)
	}
	route, err := NewLocalToolRoute(opts)
	if mutate == nil {
		noErr(t, err)
	}
	if err != nil {
		return nil, opts
	}
	return route, opts
}

func TestNewLocalToolRouteChecksItsOptions(t *testing.T) {
	for name, mutate := range map[string]func(*LocalToolRouteOptions){
		"core":      func(o *LocalToolRouteOptions) { o.Core = nil },
		"state dir": func(o *LocalToolRouteOptions) { o.StateDir = "" },
		"session":   func(o *LocalToolRouteOptions) { o.SessionID = "" },
		"turn":      func(o *LocalToolRouteOptions) { o.TurnID = "" },
		"workspace": func(o *LocalToolRouteOptions) { o.Workspace = "" },
		"relative":  func(o *LocalToolRouteOptions) { o.Workspace = "ws" },
		"missing":   func(o *LocalToolRouteOptions) { o.Workspace = filepath.Join(o.Workspace, "nope") },
		"mode":      func(o *LocalToolRouteOptions) { o.PermissionMode = "yolo" },
		"policy":    func(o *LocalToolRouteOptions) { o.ToolPolicy = map[string]string{"bash": "maybe"} },
	} {
		if route, _ := newLocalRoute(t, func(o *LocalToolRouteOptions) { mutate(o) }); route != nil {
			t.Fatalf("%s: NewLocalToolRoute accepted the options", name)
		}
	}
}

func TestLocalToolRouteCallNeedsAnIDAndName(t *testing.T) {
	route, _ := newLocalRoute(t, nil)
	for _, call := range []RouteCall{{Name: "bash"}, {ID: "c1"}} {
		wantRefused(t, route.Call(context.Background(), call), "invalid_tool_input")
	}
}

// RecordApproval takes only the platform's allow or deny, for the interaction asked.
func TestLocalToolRouteRecordApproval(t *testing.T) {
	route, opts := newLocalRoute(t, nil)
	id := ApprovalID(rigSession, rigTurn, "c1")
	run := bashInput("touch ok.txt")
	request := InteractionRequestParams{InteractionID: id, ToolName: "bash", ToolInput: run}
	if err := route.RecordApproval("c1", request, InteractionResponseParams{InteractionID: "appr_other", Outcome: InteractionOutcomeAllow}); err == nil {
		t.Fatal("an answer to another interaction was recorded")
	}
	// Expired and canceled answers leave the call without an approval.
	noErr(t, route.RecordApproval("c1", request, InteractionResponseParams{InteractionID: id, Outcome: InteractionOutcomeExpired}))
	wantRefused(t, route.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: run}), "approval_required")

	noErr(t, route.RecordApproval("c1", request, InteractionResponseParams{InteractionID: id, Outcome: InteractionOutcomeAllow}))
	changed := request
	changed.ToolInput = bashInput("touch wrong.txt")
	if err := route.RecordApproval("c1", changed, InteractionResponseParams{InteractionID: id, Outcome: InteractionOutcomeAllow}); err == nil {
		t.Fatal("a repeated approval replaced the input which the user approved")
	}
	wantRefused(t, route.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: changed.ToolInput}), "approval_invalid")
	// The approval id the brain presents must be the one the user answered.
	wantRefused(t, route.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: run, ApprovalID: "appr_forged"}), "approval_invalid")
	wantExecuted(t, route.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: run, ApprovalID: id}))
	if !fileExists(opts.Workspace, "ok.txt") {
		t.Fatal("the approved call did not run in the workspace")
	}
}

func TestLocalToolRouteWindowExportRequiresSpecificApproval(t *testing.T) {
	route, _ := newLocalRoute(t, func(o *LocalToolRouteOptions) {
		o.ToolPolicy[ToolNameComputerAction] = "allow"
	})
	call := RouteCall{ID: "export", Name: ToolNameComputerAction, Input: map[string]any{
		"action": ComputerActionExportWindowPNG, "pid": 18, "window_id": 42, "output_name": "calc.png",
	}}
	_, refusal := route.gate(call)
	wantRefused(t, refusal, "approval_required")
	id := ApprovalID(rigSession, rigTurn, call.ID)
	request := InteractionRequestParams{InteractionID: id, ToolName: call.Name, ToolInput: call.Input}
	noErr(t, route.RecordApproval(call.ID, request, InteractionResponseParams{InteractionID: id, Outcome: InteractionOutcomeAllow}))
	if _, refusal := route.gate(call); refusal != nil {
		t.Fatalf("approved export refused %v", refusal)
	}
	call.Input["output_name"] = "changed.png"
	_, refusal = route.gate(call)
	wantRefused(t, refusal, "approval_invalid")
}

func TestLocalToolRouteWindowExportTypedInput(t *testing.T) {
	type customAction string
	rig := newWindowExportRig(t, true)
	rig.syncAndObserve(t)
	route, _ := newLocalRoute(t, func(o *LocalToolRouteOptions) {
		o.Core = rig.core
		o.SessionID = rig.session.ID()
		o.ToolPolicy[ToolNameComputerAction] = "allow"
		o.ToolPolicy[ToolNameComputerObserve] = "allow"
	})
	defer route.CloseSession()
	ctx := t.Context()
	target := map[string]any{"pid": 18, "window_id": 42}
	wantExecuted(t, route.Call(ctx, RouteCall{ID: "look", Name: ToolNameComputerObserve, Input: target}))
	for _, action := range []any{customAction(ComputerActionExportWindowPNG), json.RawMessage(`"export_window_png"`)} {
		input := map[string]any{"action": action, "pid": 18, "window_id": 42, "output_name": "typed.png"}
		call := RouteCall{ID: "typed", Name: ToolNameComputerAction, Input: input}
		wantRefused(t, route.Call(ctx, call), "approval_required")
	}
	if len(rig.daemon.uploaded()) != 0 {
		t.Fatal("unapproved export reached the file daemon")
	}
	input := map[string]any{"action": json.RawMessage(`"export_window_png"`), "pid": 18, "window_id": 42, "output_name": "typed.png"}
	call := RouteCall{ID: "typed", Name: ToolNameComputerAction, Input: input}
	id := ApprovalID(route.sessionID, route.turnID, call.ID)
	request := InteractionRequestParams{InteractionID: id, ToolName: call.Name, ToolInput: input}
	noErr(t, route.RecordApproval(call.ID, request, InteractionResponseParams{InteractionID: id, Outcome: InteractionOutcomeAllow}))
	hash, refusal := route.gate(call)
	if hash == "" || refusal != nil {
		t.Fatalf("missing approval for typed input: %v", refusal)
	}
	// Check what reaches Core even if a hook changes the map after approval.
	input["output_name"] = "changed.png"
	text, failed, _ := route.runComputer(ctx, call.ID, call.Name, input, hash)
	if !failed || !strings.Contains(text, "approval_required") || rig.confirm.confirmed.Load() != 0 {
		t.Fatalf("changed input after approval: %s", text)
	}
	input["output_name"] = "typed.png"
	wantExecuted(t, route.Call(ctx, call))
	if len(rig.daemon.uploaded()) != 1 {
		t.Fatal("approved export was not uploaded")
	}
}

// A route of a newer turn of the session makes the earlier one stale, and the
// same turn again (a restart) keeps what the turn state knows.
func TestLocalToolRouteTurnsOfASession(t *testing.T) {
	first, opts := newLocalRoute(t, func(o *LocalToolRouteOptions) { o.ToolPolicy = map[string]string{"bash": "allow"} })
	if first == nil {
		t.Fatal("no route")
	}
	wantExecuted(t, first.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: bashInput("true")}))

	same, err := NewLocalToolRoute(opts)
	noErr(t, err)
	if got := same.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: bashInput("true")}); !got.Replayed {
		t.Fatalf("the same turn again = %+v, want the first result replayed", got)
	}
	opts.TurnID = "turn_2"
	_, err = NewLocalToolRoute(opts)
	noErr(t, err)
	wantRefused(t, first.Call(context.Background(), RouteCall{ID: "c2", Name: "bash", Input: bashInput("true")}), "stale_turn")
	wantRefused(t, same.Call(context.Background(), RouteCall{ID: "c2", Name: "bash", Input: bashInput("true")}), "stale_turn")
}

type refusingProfileComputer struct{ existingProfileComputer }

func (c *refusingProfileComputer) Action(ctx context.Context, req ComputerActionRequest) ([]ContentBlock, error) {
	if req.Browser != nil && req.Browser.Method == "prepare" && req.Browser.Mode == BrowserModeExistingProfile {
		if !BrowserExistingProfileSelected(ctx) {
			return nil, errors.New("missing trusted browser route")
		}
		return nil, errors.New("Chrome access declined")
	}
	return c.existingProfileComputer.Action(ctx, req)
}

func TestLocalToolRouteKeepsExistingBrowserAfterRefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	preflightStarted, resumePreflight := make(chan struct{}), make(chan struct{})
	computer := &refusingProfileComputer{}
	computer.preflight = func(req ComputerActionRequest) error {
		if req.Action == ComputerActionKey {
			close(preflightStarted)
			select {
			case <-resumePreflight:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	route, opts := newLocalRoute(t, func(o *LocalToolRouteOptions) {
		o.Core.opts.ComputerUse = computer
		o.ToolPolicy = map[string]string{ToolNameBash: "allow", ToolNameComputerAction: "allow", ToolNameComputerObserve: "allow"}
	})
	route.allowExistingProfile = true
	prepare := func(id, mode string) RouteCall {
		return RouteCall{ID: id, Name: ToolNameComputerAction, Input: map[string]any{
			"action": ComputerActionBrowser, "browser": map[string]any{"method": "prepare", "mode": mode, "url": "https://example.test/"},
		}}
	}
	wantExecuted(t, route.Call(ctx, prepare("isolated-before", BrowserModeIsolatedNew)))
	pending := make(chan *RouteResult, 1)
	go func() {
		pending <- route.Call(ctx, RouteCall{ID: "pending-native", Name: ToolNameComputerAction, Input: map[string]any{"action": "key", "text": "Return"}})
	}()
	select {
	case <-preflightStarted:
	case <-ctx.Done():
		t.Fatal("native preflight never started")
	}
	if got := route.Call(ctx, prepare("declined", BrowserModeExistingProfile)); !got.IsError || got.Text != "Chrome access declined" {
		t.Fatalf("existing Chrome denial = %+v", got)
	}
	close(resumePreflight)
	select {
	case got := <-pending:
		wantRefused(t, got, existingBrowserScopeCode)
	case <-ctx.Done():
		t.Fatal("pending native action did not settle")
	}

	fallback := []RouteCall{
		{ID: "shell", Name: ToolNameBash, Input: bashInput("touch fallback.txt")},
		{ID: "capture", Name: ToolNameComputerObserve},
		{ID: "native", Name: ToolNameComputerAction, Input: map[string]any{"action": "key", "text": "Return"}},
		{ID: "bind", Name: ToolNameComputerAction, Input: map[string]any{"action": ComputerActionBrowser, "browser": map[string]any{"method": "bind", "pid": 11}}},
		prepare("isolated-after", BrowserModeIsolatedNew),
	}
	for _, c := range fallback {
		wantRefused(t, route.Call(ctx, c), existingBrowserScopeCode)
	}
	if fileExists(opts.Workspace, "fallback.txt") {
		t.Fatal("shell fallback ran on this machine")
	}
	if got := route.Call(ctx, prepare("declined-again", BrowserModeExistingProfile)); !got.IsError || got.Text != "Chrome access declined" {
		t.Fatalf("existing Chrome retry = %+v", got)
	}
	// Reread the saved ledger as if the same turn was recovered.
	opts.Core.local.forgetLedgers(opts.SessionID)
	recovered, err := NewLocalToolRoute(opts)
	noErr(t, err)
	wantRefused(t, recovered.Call(ctx, RouteCall{ID: "foreign-view", Name: ToolNameComputerAction, Input: map[string]any{
		"action": ComputerActionBrowser, "browser": map[string]any{"method": "observe", "target_id": "target", "tab_id": "tab"},
	}}), existingBrowserUnavailableCode)
	recovered.allowExistingProfile = true
	wantRefused(t, recovered.Call(ctx, fallback[0]), existingBrowserScopeCode)

	opts.TurnID = "turn_next"
	next, err := NewLocalToolRoute(opts)
	noErr(t, err)
	next.allowExistingProfile = true
	wantExecuted(t, next.Call(ctx, prepare("isolated-next", BrowserModeIsolatedNew)))
	wantExecuted(t, next.Call(ctx, RouteCall{ID: "next-shell", Name: ToolNameBash, Input: bashInput("touch next.txt")}))
	if !fileExists(opts.Workspace, "next.txt") {
		t.Fatal("a new turn inherited the previous browser selection")
	}
}

type waitingBrowserComputer struct {
	existingProfileComputer
	started   chan struct{}
	release   chan struct{}
	waitedURL string
}

func (c *waitingBrowserComputer) Action(ctx context.Context, req ComputerActionRequest) ([]ContentBlock, error) {
	result, err := c.existingProfileComputer.Action(ctx, req)
	if req.Browser.URL == c.waitedURL {
		c.started <- struct{}{}
		select {
		case <-c.release:
			result[0].Text = "original browser result"
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return result, err
}

func profilePrepare(url string) RouteCall {
	return RouteCall{ID: "prepare", Name: ToolNameComputerAction, Input: map[string]any{
		"action": ComputerActionBrowser, "browser": map[string]any{"method": "prepare", "mode": BrowserModeExistingProfile, "url": url},
	}}
}

func TestLocalToolRouteRunsConcurrentBrowserCallOnlyOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	computer := &waitingBrowserComputer{started: make(chan struct{}, 2), release: make(chan struct{}), waitedURL: "https://example.test/"}
	preflight, proceed := make(chan struct{}, 2), make(chan struct{})
	computer.preflight = func(ComputerActionRequest) error {
		preflight <- struct{}{}
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	route, _ := newLocalRoute(t, func(o *LocalToolRouteOptions) {
		o.Core.opts.ComputerUse = computer
		o.ToolPolicy = map[string]string{ToolNameComputerAction: "allow"}
	})
	route.allowExistingProfile = true
	call := profilePrepare(computer.waitedURL)
	results := make(chan *RouteResult, 2)
	for range 2 {
		go func() { results <- route.Call(ctx, call) }()
	}
	for range 2 {
		select {
		case <-preflight:
		case <-ctx.Done():
			t.Fatal("both deliveries did not reach preflight")
		}
	}
	close(proceed)
	select {
	case duplicate := <-results:
		if duplicate.Outcome != RouteOutcomeUnknown || !duplicate.IsError {
			t.Fatalf("duplicate while the original was in flight = %+v", duplicate)
		}
	case <-ctx.Done():
		t.Fatal("concurrent duplicate did not return while the original was in flight")
	}
	close(computer.release)
	wantExecuted(t, <-results)
	if replay := route.Call(ctx, call); !replay.Replayed || replay.Text != "original browser result" || len(computer.actions) != 1 {
		t.Fatalf("duplicate changed the original browser call: %+v, executed %d times", replay, len(computer.actions))
	}
	wantRefused(t, route.Call(ctx, profilePrepare("https://different.test/")), "invalid_tool_input")
}

func TestLocalToolRouteLateBrowserApprovalAndResultCannotReplaceNewTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	computer := &waitingBrowserComputer{started: make(chan struct{}, 2), release: make(chan struct{}), waitedURL: "https://previous.test/"}
	first, opts := newLocalRoute(t, func(o *LocalToolRouteOptions) {
		o.Core.opts.ComputerUse = computer
		o.ToolPolicy = map[string]string{ToolNameComputerAction: "ask"}
	})
	first.allowExistingProfile = true
	approve := func(r *LocalToolRoute, call RouteCall, outcome string) error {
		id := ApprovalID(r.sessionID, r.turnID, call.ID)
		return r.RecordApproval(call.ID, InteractionRequestParams{InteractionID: id, ToolName: call.Name, ToolInput: call.Input},
			InteractionResponseParams{InteractionID: id, Outcome: outcome})
	}
	prior := profilePrepare(computer.waitedURL)
	noErr(t, approve(first, prior, InteractionOutcomeAllow))
	oldResult := make(chan *RouteResult, 1)
	go func() { oldResult <- first.Call(ctx, prior) }()
	select {
	case <-computer.started:
	case <-ctx.Done():
		t.Fatal("first turn did not start its browser action")
	}
	opts.TurnID = "turn_next"
	next, err := NewLocalToolRoute(opts)
	noErr(t, err)
	next.allowExistingProfile = true
	current := profilePrepare("https://current.test/")
	noErr(t, approve(next, current, InteractionOutcomeAllow))
	if err := approve(first, prior, InteractionOutcomeDeny); !errors.Is(err, errACPStaleTurn) {
		t.Fatalf("late approval error = %v, want stale turn", err)
	}
	wantExecuted(t, next.Call(ctx, current))
	close(computer.release)
	if result := <-oldResult; result.Outcome != RouteOutcomeUnknown || !result.IsError {
		t.Fatalf("late browser result = %+v, want uncertain outcome", result)
	}
	wantRefused(t, first.Call(ctx, prior), "stale_turn")
	if replay := next.Call(ctx, current); !replay.Replayed || replay.Text != "clicked" {
		t.Fatalf("late result replaced the newer turn's answer: %+v", replay)
	}
}

// CloseSession releases the session's turn state; a canceled Context makes calls stale.
func TestLocalToolRouteCloseSessionAndContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	route, opts := newLocalRoute(t, func(o *LocalToolRouteOptions) {
		o.ToolPolicy = map[string]string{"bash": "allow"}
		o.Context = ctx
	})
	wantExecuted(t, route.Call(context.Background(), RouteCall{ID: "c1", Name: "bash", Input: bashInput("true")}))
	cancel()
	got := route.Call(context.Background(), RouteCall{ID: "c2", Name: "bash", Input: bashInput("true")})
	wantRefused(t, got, "stale_turn")

	route.CloseSession()
	if entries, _ := os.ReadDir(filepath.Join(opts.StateDir, "executor-turns")); len(entries) != 0 {
		t.Fatalf("turn state left behind: %v", entries)
	}
	if opts.Core.session(coreKey{acpBrain, rigSession}) != nil {
		t.Fatal("the Core session is still open")
	}
}
