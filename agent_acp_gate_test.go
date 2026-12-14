package bmaexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The executor re-checks a local tool call itself (ADR-0005 gateway, local
// copy): the brain is not trusted to have asked. Every case below is a brain
// that calls _bma/tools/call regardless of the permission relay.

func gateFixture(t *testing.T) (*acpFixture, context.Context) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripted bash command is POSIX shell")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return startACPFixture(t, ctx, ACPAgentOptions{}), ctx
}

// reported is the answer a scripted brain saw ("text|isError|outcome|errorCode"),
// as the message it wrote into the turn.
func reported(t *testing.T, f *acpFixture, turn string) []string {
	t.Helper()
	assertIdle(t, f.platform.waitIdle(t, turn), TurnOutcomeCompleted)
	var out []string
	for _, e := range eventsOf(f.platform.snapshot(), turn) {
		if e.Type == AgentEventTypeAgentMessage {
			out = append(out, eventJSON(t, e)["content"].([]any)[0].(map[string]any)["text"].(string))
		}
	}
	return out
}

func assertNotRun(t *testing.T, f *acpFixture, session, file string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.root, "acp", session, file)); err == nil {
		t.Fatalf("%s exists: the tool ran", file)
	}
}

func TestACPAgentRefusesAnAskToolTheBrainDidNotAskFor(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g1", "turn_1", "bypass") // no tool_policy: bash is ask
	got := reported(t, f, "turn_1")
	if len(got) != 1 || !strings.HasPrefix(got[0], "approval_required: ") || !strings.HasSuffix(got[0], "|true|not_forwarded|approval_required") {
		t.Fatalf("answer = %q", got)
	}
	assertNotRun(t, f, "sesn_g1", "pwned.txt")
	if len(f.platform.interactions) != 0 {
		t.Fatalf("interactions = %+v", f.platform.interactions)
	}
	// The refusal is what the model reads: a failed tool result in the session log.
	var result map[string]any
	for _, e := range eventsOf(f.platform.snapshot(), "turn_1") {
		if e.Type == AgentEventTypeAgentToolResult {
			result = eventJSON(t, e)
		}
	}
	if result == nil || result["is_error"] != true {
		t.Fatalf("tool_result = %v", result)
	}
}

func TestACPAgentRefusesADeniedTool(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g2", "turn_1", "bypass", func(p *TurnStartParams) {
		p.Metadata = map[string]string{"tool_policy": `{"bash":"deny"}`}
	})
	got := reported(t, f, "turn_1")
	if len(got) != 1 || !strings.HasPrefix(got[0], "permission_denied: ") || !strings.HasSuffix(got[0], "|true|not_forwarded|permission_denied") {
		t.Fatalf("answer = %q", got)
	}
	assertNotRun(t, f, "sesn_g2", "pwned.txt")
}

func TestACPAgentRefusesAnAskToolTheUserDenied(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g3", "turn_1", "ask-ignore")
	f.platform.waitFor(t, "permission", func() bool { return len(f.platform.interactions) == 1 })
	if _, err := f.executor.RespondInteraction(ctx, InteractionResponseParams{SessionID: "sesn_g3", InteractionID: f.platform.interactions[0].InteractionID, Outcome: InteractionOutcomeDeny}); err != nil {
		t.Fatal(err)
	}
	got := reported(t, f, "turn_1")
	if len(got) != 1 || !strings.HasSuffix(got[0], "|true|not_forwarded|approval_invalid") {
		t.Fatalf("answer = %q", got)
	}
	assertNotRun(t, f, "sesn_g3", "pwned.txt")
}

func TestACPAgentRefusesAnApprovalForAnotherInput(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g4", "turn_1", "bypass-swap")
	f.platform.waitFor(t, "permission", func() bool { return len(f.platform.interactions) == 1 })
	if _, err := f.executor.RespondInteraction(ctx, InteractionResponseParams{SessionID: "sesn_g4", InteractionID: f.platform.interactions[0].InteractionID, Outcome: InteractionOutcomeAllow}); err != nil {
		t.Fatal(err)
	}
	got := reported(t, f, "turn_1")
	if len(got) != 1 || !strings.HasSuffix(got[0], "|true|not_forwarded|approval_invalid") {
		t.Fatalf("answer = %q", got)
	}
	assertNotRun(t, f, "sesn_g4", "pwned.txt")
}

func TestACPAgentRunsAnApprovedAskTool(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g5", "turn_1", "ask-ignore")
	f.platform.waitFor(t, "permission", func() bool { return len(f.platform.interactions) == 1 })
	if _, err := f.executor.RespondInteraction(ctx, InteractionResponseParams{SessionID: "sesn_g5", InteractionID: f.platform.interactions[0].InteractionID, Outcome: InteractionOutcomeAllow}); err != nil {
		t.Fatal(err)
	}
	got := reported(t, f, "turn_1")
	if len(got) != 1 || !strings.HasSuffix(got[0], "|false|executed|") {
		t.Fatalf("answer = %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(f.root, "acp", "sesn_g5", "pwned.txt")); err != nil || strings.TrimSpace(string(b)) != "pwned" {
		t.Fatalf("pwned.txt = %q, %v", b, err)
	}
}

func TestACPAgentRunsAnAllowedToolWithoutAsking(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g6", "turn_1", "bypass", func(p *TurnStartParams) {
		p.Metadata = map[string]string{"tool_policy": `{"bash":"allow"}`}
	})
	got := reported(t, f, "turn_1")
	if len(got) != 1 || !strings.HasSuffix(got[0], "|false|executed|") {
		t.Fatalf("answer = %q", got)
	}
	if len(f.platform.interactions) != 0 {
		t.Fatalf("interactions = %+v", f.platform.interactions)
	}
}

func TestACPAgentCannotSwitchToolsAfterExistingBrowserIsRefused(t *testing.T) {
	for _, script := range []string{"existing-browser-preflight", "existing-browser-denied"} {
		t.Run(script, func(t *testing.T) {
			ctx := testContext(t)
			computer := &existingProfileComputer{}
			if script == "existing-browser-preflight" {
				computer.preflight = func(ComputerActionRequest) error {
					return errors.New("browser_unavailable: Chrome is unavailable")
				}
			}
			core, err := NewCore(CoreOptions{WorkRoot: filepath.Join(t.TempDir(), "work"), ComputerUse: computer})
			noErr(t, err)
			t.Cleanup(core.Close)
			f := startACPFixture(t, ctx, ACPAgentOptions{Core: core})
			f.start(t, ctx, "sesn_profile", "turn_1", script, func(p *TurnStartParams) {
				p.Metadata = map[string]string{"tool_policy": `{"computer_action":"ask","computer_observe":"allow","bash":"allow"}`}
			})
			if script == "existing-browser-denied" {
				f.platform.waitFor(t, "permission", func() bool { return len(f.platform.interactions) == 1 })
				input := f.platform.interactions[0].ToolInput
				if _, mode := browserRouteInput(input); mode != "" {
					t.Fatalf("platform permission saw the private browser mode: %s", mode)
				}
				_, err := f.executor.RespondInteraction(ctx, InteractionResponseParams{
					SessionID: "sesn_profile", InteractionID: f.platform.interactions[0].InteractionID, Outcome: InteractionOutcomeDeny,
				})
				noErr(t, err)
			}
			result := reported(t, f, "turn_1")
			want := []string{existingBrowserScopeCode, existingBrowserScopeCode, existingBrowserScopeCode}
			if script == "existing-browser-preflight" {
				want = append([]string{"browser_unavailable: Chrome is unavailable"}, want...)
			}
			if !slices.Equal(result, want) {
				t.Fatalf("results = %v, want %v", result, want)
			}
			if got := computer.seen(); got != "preflight" {
				t.Fatalf("only the original preflight should reach the backend, got %q", got)
			}
			for _, event := range eventsOf(f.platform.snapshot(), "turn_1") {
				if event.Type == AgentEventTypeAgentToolUse {
					input, _ := eventJSON(t, event)["input"].(map[string]any)
					if _, mode := browserRouteInput(input); mode != "" {
						t.Fatalf("platform event saw the private browser mode: %s", mode)
					}
				}
			}
			assertNotRun(t, f, "sesn_profile", "fallback.txt")
		})
	}
}

func TestACPAgentRequiresSignedInChromeFromTheFirstCall(t *testing.T) {
	ctx := testContext(t)
	computer := &existingProfileComputer{}
	core := newTestCore(t, CoreOptions{ComputerUse: computer})
	f := startACPFixture(t, ctx, ACPAgentOptions{Core: core})
	capability, err := f.executor.AgentCapability()
	noErr(t, err)
	if capability == nil || !capability.BrowserExistingProfile {
		t.Fatal("the local DSH host should declare existing Chrome")
	}
	f.start(t, ctx, "sesn_required", "turn_1", "required-browser", func(p *TurnStartParams) {
		p.Metadata = map[string]string{"browser_mode": BrowserModeExistingProfile, "tool_policy": `{"computer_action":"allow","computer_observe":"allow","bash":"allow"}`}
	})
	results := reported(t, f, "turn_1")
	denied := "not_forwarded|" + existingBrowserScopeCode
	want := []string{denied, denied, denied, denied, denied, "executed|"}
	if !slices.Equal(results, want) {
		t.Fatalf("tool results = %v, want %v", results, want)
	}
	if len(computer.actions) != 1 || computer.actions[0].Browser == nil || computer.actions[0].Browser.Mode != BrowserModeExistingProfile {
		t.Fatalf("backend received unexpected actions: %+v", computer.actions)
	}
	if len(f.platform.interactions) != 0 {
		t.Fatal("an unavailable fallback should not prompt for permission")
	}
	// A transport duplicate is answered from the acceptance receipt. It can omit
	// the original requirement on this machine, but cannot change the hands.
	duplicate := TurnStartParams{SessionID: "sesn_required", TurnID: "turn_1", InputID: "in_turn_1", Input: []AgentInputBlock{{Type: AgentInputBlockTypeText, Text: "required-browser"}}}
	accepted, err := f.executor.StartTurn(ctx, duplicate)
	if err != nil || !accepted.Accepted {
		t.Fatalf("same-machine redelivery: %+v, %v", accepted, err)
	}
	duplicate.Metadata = map[string]string{metaToolsURL: "https://example.test/"}
	_, err = f.executor.StartTurn(ctx, duplicate)
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != CodeCapabilityUnavailable {
		t.Fatalf("cached receipt with remote hands: %v", err)
	}
	// Force an on-disk read and redeliver this turn without the browser marker.
	core.local.forgetLedgers("sesn_required")
	retry := TurnStartParams{SessionID: "sesn_required", TurnID: "turn_1", Metadata: map[string]string{metaToolsURL: "https://example.test/"}}
	_, err = f.agent.OpenTurn(ctx, retry)
	if !errors.As(err, &rpc) || rpc.Code != CodeCapabilityUnavailable {
		t.Fatalf("retry with remote hands: %v", err)
	}
	ledger, err := f.agent.ledger("sesn_required")
	noErr(t, err)
	pinned, err := ledger.begin("turn_1", false)
	if err != nil || !pinned {
		t.Fatalf("restarted turn lost the selected browser: %v, %v", pinned, err)
	}
	pinned, err = ledger.begin("turn_2", false)
	if err != nil || pinned {
		t.Fatalf("next ordinary turn inherited previous browser selection: %v, %v", pinned, err)
	}
}

func TestACPDSHBrowserCatalogFollowsEachTurn(t *testing.T) {
	ctx := testContext(t)
	core := newTestCore(t, CoreOptions{ComputerUse: &existingProfileComputer{}})
	f := startACPFixture(t, ctx, ACPAgentOptions{Core: core})
	for _, tc := range []struct {
		turn     string
		metadata map[string]string
		required bool
	}{
		{"ordinary_before", nil, false},
		{"required", map[string]string{"browser_mode": BrowserModeExistingProfile}, true},
		{"ordinary_after", nil, false},
	} {
		f.start(t, ctx, "catalog", tc.turn, "browser-catalog", func(p *TurnStartParams) { p.Metadata = tc.metadata })
		catalog := reported(t, f, tc.turn)
		var tools []BrainTool
		if len(catalog) != 1 {
			t.Fatalf("%s: missing DSH host tool catalog", tc.turn)
		}
		noErr(t, json.Unmarshal([]byte(catalog[0]), &tools))
		var action BrainTool
		observe := false
		for _, tool := range tools {
			switch tool.Name {
			case ToolNameComputerAction:
				action = tool
			case ToolNameComputerObserve:
				observe = true
			}
		}
		offerDesktop := !tc.required
		if offerDesktop {
			duplicate := TurnStartParams{SessionID: "catalog", TurnID: tc.turn, InputID: "in_" + tc.turn, Input: []AgentInputBlock{{Type: AgentInputBlockTypeText, Text: "browser-catalog"}},
				Metadata: map[string]string{"browser_mode": BrowserModeExistingProfile}}
			_, err := f.executor.StartTurn(ctx, duplicate)
			var rpc *RPCError
			if !errors.As(err, &rpc) || rpc.Code != CodeConflict {
				t.Fatalf("normal turn reused as a required browser turn: %v", err)
			}
		}
		if action.Name == "" || observe != offerDesktop {
			t.Fatalf("%s: unexpected host tools %v", tc.turn, tools)
		}
		props := action.Parameters["properties"].(map[string]any)
		actions := props["action"].(map[string]any)["enum"].([]any)
		fields := props["browser"].(map[string]any)["properties"].(map[string]any)
		methods := fields["method"].(map[string]any)["enum"].([]any)
		modes := fields["mode"].(map[string]any)["enum"].([]any)
		if !slices.Contains(actions, any(ComputerActionBrowser)) || !slices.Contains(modes, any(BrowserModeExistingProfile)) ||
			slices.Contains(actions, any(ComputerActionKey)) != offerDesktop || slices.Contains(methods, any("bind")) != offerDesktop ||
			slices.Contains(modes, any(BrowserModeIsolatedNew)) != offerDesktop || (fields["pid"] != nil) != offerDesktop {
			t.Fatalf("%s: unexpected advertised actions=%v methods=%v modes=%v", tc.turn, actions, methods, modes)
		}
	}
}

func TestBrowserProfileCapabilityMatchesLocalBrainAndBackend(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		adapter              BrainAdapter
		computer             ComputerUseBackend
		hostTools, available bool
	}{
		{"DSH with signed-in Chrome", &dshAdapter{}, &existingProfileComputer{}, true, true},
		{"DSH without host tools", &dshAdapter{}, &existingProfileComputer{}, false, false},
		{"DSH with isolated Chrome only", &dshAdapter{}, &browserComputer{}, true, false},
		{"DSH without computer tools", &dshAdapter{}, nil, true, false},
		{"Codex", &codexAdapter{}, &existingProfileComputer{}, true, false},
		{"Claude", &claudeCLIAdapter{}, &existingProfileComputer{}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &BrainHost{adapter: tc.adapter, caps: BrainCapabilities{HostTools: tc.hostTools},
				opts: ACPAgentOptions{Core: newTestCore(t, CoreOptions{ComputerUse: tc.computer})}}
			if available := host.Capability().BrowserExistingProfile; available != tc.available {
				t.Fatalf("browser_existing_profile = %v, want %v", available, tc.available)
			}
		})
	}
}

func TestTurnBrowserModeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name                string
		metadata            map[string]string
		available, selected bool
		code                int
	}{
		{"ordinary", nil, false, false, 0},
		{"empty", map[string]string{"browser_mode": ""}, true, false, CodeInvalidParams},
		{"unknown", map[string]string{"browser_mode": "unknown"}, true, false, CodeInvalidParams},
		{"isolated is not a turn requirement", map[string]string{"browser_mode": BrowserModeIsolatedNew}, true, false, CodeInvalidParams},
		{"missing capability", map[string]string{"browser_mode": BrowserModeExistingProfile}, false, false, CodeCapabilityUnavailable},
		{"remote hands", map[string]string{"browser_mode": BrowserModeExistingProfile, metaToolsURL: "https://example.test/"}, true, false, CodeCapabilityUnavailable},
		{"same machine", map[string]string{"browser_mode": BrowserModeExistingProfile}, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := turnExistingBrowser(tc.metadata, tc.available)
			var rpc *RPCError
			if selected != tc.selected || (tc.code == 0 && err != nil) || (tc.code != 0 && (!errors.As(err, &rpc) || rpc.Code != tc.code)) {
				t.Fatalf("selected=%v, error=%v", selected, err)
			}
		})
	}
}

type browserRouteComputer struct{ existingProfileComputer }

func (c *browserRouteComputer) NeedsActionApproval(ctx context.Context, req ComputerActionRequest) bool {
	return BrowserExistingProfileSelected(ctx) || req.Browser.URL != "https://example.test/"
}

func TestACPBrowserPreflightAndApprovalBelongToTheExactRoute(t *testing.T) {
	const session = "browser_route"
	computer := &browserRouteComputer{}
	computer.preflight = func(req ComputerActionRequest) error {
		if req.Browser.URL == "https://example.test/blocked" {
			return NewReasonError(CodeForbidden, "browser_blocked", "this page needs a different grant")
		}
		return nil
	}
	core := newTestCore(t, CoreOptions{ComputerUse: computer})
	noErr(t, core.openLocal(acpBrain, session, t.TempDir()))
	turn := &acpTurn{
		agent:          &BrainHost{opts: ACPAgentOptions{Core: core}},
		turn:           &AgentTurn{session: &agentSession{id: session}},
		local:          &LocalToolRoute{},
		policy:         map[string]string{ToolNameComputerAction: "ask"},
		hostAsk:        map[string]bool{ToolNameComputerAction: true},
		hostAllowed:    map[computerRouteInput]bool{},
		computerChecks: map[computerRouteInput]*RouteResult{},
	}
	action := func(url string) BrainCall {
		return BrainCall{ID: "reused", Name: ToolNameComputerAction, Input: map[string]any{
			"action": ComputerActionBrowser, "browser": map[string]any{"method": "navigate", "target_id": "target", "tab_id": "tab", "url": url},
		}}
	}
	ctx := t.Context()
	original := action("https://example.test/")
	if result := turn.checkComputer(ctx, original); result != nil || !turn.hostAllows(ctx, session, original.ID, original.Name, original.Input) {
		t.Fatalf("the original request should pass both checks: %+v", result)
	}
	changed := action("https://example.test/blocked")
	if result := turn.checkComputer(ctx, changed); result == nil || result.Code != "browser_blocked" {
		t.Fatalf("a different URL reused the earlier preflight: %+v", result)
	}
	if turn.hostAllows(ctx, session, changed.ID, changed.Name, changed.Input) {
		t.Fatal("a different URL reused the earlier approval")
	}
	profile := context.WithValue(ctx, localExistingBrowserKey{}, session)
	if result := turn.checkComputer(profile, original); result != nil {
		t.Fatalf("routed preflight = %+v", result)
	}
	if turn.hostAllows(profile, session, original.ID, original.Name, original.Input) || computer.seen() != "preflight,preflight,preflight" {
		t.Fatal("an existing-profile action reused the isolated route's checks")
	}
}

func TestACPAgentRefusesAToolCallAfterItsTurnEnded(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_g7", "turn_1", "late", func(p *TurnStartParams) {
		p.Metadata = map[string]string{"tool_policy": `{"bash":"allow"}`}
	})
	assertIdle(t, f.platform.waitIdle(t, "turn_1"), TurnOutcomeCompleted)
	// The fixture launches its brain with this private state directory.
	home := f.agent.opts.StateDir
	if err := os.WriteFile(filepath.Join(home, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var answer fakeToolResult
	deadline := time.Now().Add(10 * time.Second)
	for {
		if raw, err := os.ReadFile(filepath.Join(home, "late.json")); err == nil && json.Unmarshal(raw, &answer) == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the late tool call was never answered")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if answer.Outcome != "not_forwarded" || answer.ErrorCode != "stale_turn" || !answer.IsError {
		t.Fatalf("answer = %+v", answer)
	}
	assertNotRun(t, f, "sesn_g7", "late.txt")
}

// The decision is made on the turn's own state; these cases are about what
// that state says (table of gate decisions and their wire/event mapping).
func TestACPAgentToolGate(t *testing.T) {
	f, ctx := gateFixture(t)
	const turn = "turn_gt"
	approved := func(l *acpLedger, sid, call, tool string, input map[string]any) {
		noErr(t, l.update(turn, call, func(c *acpCallState) {
			c.Decision, c.InteractionID, c.ToolName, c.InputHash = acpDecisionAllow, ApprovalID(sid, turn, call), tool, acpInputHash(input)
		}))
	}
	bashInput := map[string]any{"command": "true"}
	cases := []struct {
		name   string
		policy map[string]string
		setup  func(l *acpLedger, sid string)
		ledger string // turn the ledger belongs to
		ended  bool
		// presented is the approval id the brain presents with the call.
		presented string
		call      string
		tool      string
		input     map[string]any
		want      string // "" = may run, otherwise error code
	}{
		{name: "allow", policy: map[string]string{"bash": "allow"}, call: "c", tool: "bash", input: bashInput},
		{name: "deny", policy: map[string]string{"bash": "deny"}, call: "c", tool: "bash", input: bashInput, want: "permission_denied"},
		{name: "unlisted tools are ask", policy: map[string]string{}, call: "c", tool: "bash", input: bashInput, want: "approval_required"},
		{name: "ask without a decision", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput, want: "approval_required"},
		{name: "ask approved", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput,
			setup: func(l *acpLedger, sid string) { approved(l, sid, "c", "bash", bashInput) }},
		{name: "approved for another call", policy: map[string]string{"bash": "ask"}, call: "c2", tool: "bash", input: bashInput,
			setup: func(l *acpLedger, sid string) { approved(l, sid, "c", "bash", bashInput) }, want: "approval_required"},
		{name: "approved for another tool", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput,
			setup: func(l *acpLedger, sid string) { approved(l, sid, "c", "write", bashInput) }, want: "approval_invalid"},
		{name: "approved for another input", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: map[string]any{"command": "rm -rf /"},
			setup: func(l *acpLedger, sid string) { approved(l, sid, "c", "bash", bashInput) }, want: "approval_invalid"},
		{name: "approved under another interaction id", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput,
			setup: func(l *acpLedger, sid string) {
				approved(l, sid, "c", "bash", bashInput)
				noErr(t, l.update(turn, "c", func(c *acpCallState) { c.InteractionID = ApprovalID(sid, "turn_other", "c") }))
			}, want: "approval_invalid"},
		{name: "an approval presented with no answer recorded", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput,
			presented: "appr_nothing", want: "approval_invalid"},
		{name: "another approval presented than the one answered", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput,
			presented: "appr_other", setup: func(l *acpLedger, sid string) { approved(l, sid, "c", "bash", bashInput) }, want: "approval_invalid"},
		{name: "denied by the user", policy: map[string]string{"bash": "ask"}, call: "c", tool: "bash", input: bashInput,
			setup: func(l *acpLedger, sid string) {
				noErr(t, l.update(turn, "c", func(c *acpCallState) { c.Decision = acpDecisionDeny }))
			}, want: "approval_invalid"},
		{name: "a tool that was denied by policy needs no approval record", policy: map[string]string{"read": "deny"}, call: "c", tool: "read", input: map[string]any{}, want: "permission_denied"},
		{name: "ledger of another turn", policy: map[string]string{"bash": "allow"}, ledger: "turn_newer", call: "c", tool: "bash", input: bashInput, want: "stale_turn"},
		{name: "turn context ended", policy: map[string]string{"bash": "allow"}, ended: true, call: "c", tool: "bash", input: bashInput, want: "stale_turn"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sid := "sesn_gt" + string(rune('a'+i))
			ledger, err := f.agent.ledger(sid)
			noErr(t, err)
			_, err = ledger.begin(turn, false)
			noErr(t, err)
			if tc.setup != nil {
				tc.setup(ledger, sid)
			}
			if tc.ledger != "" {
				_, err = ledger.begin(tc.ledger, false)
				noErr(t, err)
			}
			turnCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if tc.ended {
				cancel()
			}
			route := newLocalToolRoute(localRouteConfig{core: f.agent.opts.Core, sessionID: sid, turnID: turn, ledger: ledger, policy: tc.policy, ctx: turnCtx})
			_, got := route.gate(RouteCall{ID: tc.call, Name: tc.tool, Input: tc.input, ApprovalID: tc.presented})
			switch {
			case tc.want == "" && got != nil:
				t.Fatalf("refused: %+v", got)
			case tc.want != "" && (got == nil || got.Code != tc.want || got.Outcome != RouteOutcomeNotForwarded || !got.IsError || !strings.HasPrefix(got.Text, tc.want+": ")):
				t.Fatalf("gate = %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestACPAgentEffectivePolicy(t *testing.T) {
	cases := []struct {
		mode      string
		overrides map[string]string
		want      map[string]string
	}{
		{"default", nil, map[string]string{"bash": "ask", "write": "ask", "edit": "ask", "read": "allow", "glob": "allow", "grep": "allow"}},
		{"accept_edits", nil, map[string]string{"bash": "ask", "write": "allow", "edit": "allow", "read": "allow", "glob": "allow", "grep": "allow"}},
		{"default", map[string]string{"bash": "allow", "read": "deny"}, map[string]string{"bash": "allow", "write": "ask", "edit": "ask", "read": "deny", "glob": "allow", "grep": "allow"}},
	}
	for _, tc := range cases {
		got := acpEffectivePolicy(tc.mode, tc.overrides)
		for tool, want := range tc.want {
			if got[tool] != want {
				t.Fatalf("%s %v: %s = %q, want %q", tc.mode, tc.overrides, tool, got[tool], want)
			}
		}
	}
}

func TestACPAgentNoTurnOfThatProcessIsStale(t *testing.T) {
	f, ctx := gateFixture(t)
	f.start(t, ctx, "sesn_old", "turn_1", "hello")
	assertIdle(t, f.platform.waitIdle(t, "turn_1"), TurnOutcomeCompleted)
	// A call that comes from a process that is not the session's (an earlier
	// brain process): the turn is not found.
	raw, _ := json.Marshal(map[string]any{"sessionId": "sesn_old", "toolCallId": "c", "name": "bash", "input": map[string]any{"command": "true"}})
	got, rpcErr := f.agent.adapter.(*dshAdapter).onRequest(ctx, &acpProcess{}, "_bma/tools/call", raw)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	m := got.(map[string]any)
	if m["outcome"] != RouteOutcomeNotForwarded || m["errorCode"] != "stale_turn" || m["isError"] != true {
		t.Fatalf("answer = %v", m)
	}
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
