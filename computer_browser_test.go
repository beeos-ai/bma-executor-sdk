package bmaexecutor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type browserComputer struct{ recordingComputer }

func (*browserComputer) BrowserAvailable() bool { return true }

type existingProfileComputer struct{ browserComputer }

func (*existingProfileComputer) BrowserExistingProfileAvailable() bool { return true }

type browserImageComputer struct{ browserComputer }

func (c *browserImageComputer) Action(context.Context, ComputerActionRequest) ([]ContentBlock, error) {
	return []ContentBlock{{Type: ContentBlockTypeText, Text: "Saturday selected; current ref p2:1"}, {Type: ContentBlockTypeImage, MimeType: "image/png", Data: hostToolPNG}}, nil
}

func TestBrowserScreenshotRespectsModelCapability(t *testing.T) {
	backend := &browserImageComputer{}
	session, _ := computerSession(t, CoreOptions{ComputerUse: backend, ComputerVision: func(context.Context, ComputerVisionQuery) ComputerVisionAnswer {
		return ComputerVisionAnswer{Vision: ComputerVisionTextOnly}
	}})
	result := callComputer(t, session, ToolNameComputerAction, map[string]any{"action": "browser", "browser": map[string]any{"method": "observe", "target_id": "t", "tab_id": "p"}})
	if result.IsError || !strings.Contains(textOf(result), "p2:1") {
		t.Fatalf("page state lost: %+v", result)
	}
	for _, block := range result.Content {
		if block.Type == ContentBlockTypeImage {
			t.Fatal("page screenshot was sent to text-only model")
		}
	}
}

func TestBrowserInputAndCallIdentity(t *testing.T) {
	computer := &browserComputer{}
	session, _ := computerSession(t, CoreOptions{ComputerUse: computer})
	input := map[string]any{"action": "browser", "browser": map[string]any{
		"method": "click", "target_id": "target-task", "tab_id": "tab-task", "ref": "p1:2",
	}}
	result, err := session.CallTool(testContext(t), ToolCallParams{Tool: ToolNameComputerAction, ToolCallID: "browser-click-1", Input: mustJSON(t, input)})
	if err != nil || result.IsError {
		t.Fatalf("browser call: %+v %v", result, err)
	}
	if len(computer.actions) != 1 || computer.actions[0].ToolCallID != "browser-click-1" || computer.actions[0].Browser.Ref != "p1:2" || computer.actions[0].SessionID != "sess_cu" {
		t.Fatalf("browser identity lost: %+v", computer.actions)
	}
	for _, browser := range []map[string]any{
		{"method": "evaluate", "text": "stealCookies()"},
		{"method": "prepare", "pid": 11},
		{"method": "bind", "pid": 11, "window_id": -1},
		{"method": "click", "target_id": "target-task", "tab_id": "tab-task"},
		{"method": "navigate", "target_id": "target-task", "tab_id": "tab-task", "url": "javascript:alert(1)"},
		{"method": "navigate", "target_id": "target-task", "tab_id": "tab-task", "url": "file:///etc/passwd"},
		{"method": "select", "target_id": "target-task", "tab_id": "tab-task", "ref": "p1:2", "label": "Sunday", "value": "saturday"},
	} {
		input["browser"] = browser
		result := callComputer(t, session, ToolNameComputerAction, input)
		if !result.IsError {
			t.Fatalf("unsafe browser input admitted: %v", browser)
		}
	}
	if len(computer.actions) != 1 {
		t.Fatal("rejected input reached the backend")
	}
	result = callComputer(t, session, ToolNameComputerAction, map[string]any{"action": "batch", "actions": []any{map[string]any{"action": "browser", "browser": map[string]any{"method": "prepare"}}}})
	if !result.IsError || len(computer.actions) != 1 {
		t.Fatal("browser operation entered a native screenshot batch")
	}
}

func TestBrowserSchemaOnlyOnAdmittedBackends(t *testing.T) {
	for _, tc := range []struct {
		backend ComputerUseBackend
		want    bool
	}{{&browserComputer{}, true}, {&recordingComputer{}, false}} {
		a := &BrainHost{opts: ACPAgentOptions{Core: &Core{opts: CoreOptions{ComputerUse: tc.backend}}}, caps: BrainCapabilities{HostTools: true}}
		tools, err := a.turnTools(AgentTurnConfig{}, false)
		if err != nil {
			t.Fatal(err)
		}
		var action BrainTool
		for _, tool := range tools {
			if tool.Name == ToolNameComputerAction {
				action = tool
			}
		}
		raw, _ := json.Marshal(action.Parameters)
		if strings.Contains(string(raw), `"browser":`) != tc.want || strings.Contains(action.Description, "typed browser object") != tc.want {
			t.Fatalf("browser schema offered=%v, want %v: %s", !tc.want, tc.want, raw)
		}
	}
}

func TestBrowserRegistrationIsExplicitAndBackwardCompatible(t *testing.T) {
	for _, tc := range []struct {
		backend ComputerUseBackend
		optIn   bool
		want    bool
	}{{&browserComputer{}, false, false}, {&browserComputer{}, true, true}, {&recordingComputer{}, true, false}, {nil, true, false}} {
		core := &Core{opts: CoreOptions{ComputerUse: tc.backend, AdvertiseBrowserUse: tc.optIn}}
		caps := core.Capabilities()
		if caps.BrowserUse != tc.want {
			t.Fatalf("optIn=%v backend=%T browser_use=%v, want %v", tc.optIn, tc.backend, caps.BrowserUse, tc.want)
		}
		raw, _ := json.Marshal(caps)
		if !tc.want && strings.Contains(string(raw), `"browser_use"`) {
			t.Fatal("old platform registration was changed without opting in")
		}
	}
}

func TestExistingProfileModeRequiresLocalDSHAndAdmittedBackend(t *testing.T) {
	const localSession = "local_browser"
	prepare := map[string]any{"method": "prepare", "mode": BrowserModeExistingProfile, "url": "https://example.com/login"}
	input := func(browser map[string]any) map[string]any {
		return map[string]any{"action": ComputerActionBrowser, "browser": browser}
	}
	backend := &existingProfileComputer{}
	session, core := computerSession(t, CoreOptions{ComputerUse: backend})
	if result := callComputer(t, session, ToolNameComputerAction, input(prepare)); !result.IsError || !strings.Contains(textOf(result), existingBrowserUnavailableCode) {
		t.Fatalf("executor channel accepted the private prepare mode: %+v", result)
	}
	borrowed := context.WithValue(t.Context(), localExistingBrowserKey{}, "another-session")
	if _, err := core.prepareComputer(borrowed, coreKey{acpBrain, localSession}, ToolNameComputerAction, mustJSON(t, input(prepare))); err == nil {
		t.Fatal("another session's selection was accepted by the local executor")
	}
	newRoute := func(core *Core) *LocalToolRoute {
		route, err := NewLocalToolRoute(LocalToolRouteOptions{Core: core, StateDir: t.TempDir(), Workspace: t.TempDir(), SessionID: localSession, TurnID: "turn_1",
			ToolPolicy: map[string]string{ToolNameComputerAction: "allow"}})
		if err != nil {
			t.Fatal(err)
		}
		return route
	}
	route := newRoute(core)
	call := func(id string, browser map[string]any) *RouteResult {
		return route.Call(t.Context(), RouteCall{ID: id, Name: ToolNameComputerAction, Input: input(browser)})
	}
	if result := call("generic", prepare); !result.IsError || result.Code != existingBrowserUnavailableCode {
		t.Fatalf("generic local tool route accepted the private mode: %+v", result)
	}
	legacy := &browserComputer{}
	legacyRoute := newRoute(newTestCore(t, CoreOptions{ComputerUse: legacy}))
	legacyRoute.allowExistingProfile = true
	if result := legacyRoute.Call(t.Context(), RouteCall{ID: "unsupported", Name: ToolNameComputerAction, Input: input(prepare)}); !result.IsError || result.Code != existingBrowserUnavailableCode || len(legacy.actions) != 0 {
		t.Fatalf("existing profile reached an unsupported backend: %+v", result)
	}
	route.allowExistingProfile = true // The host sets this only for the local DSH adapter.
	if result := call("admitted", prepare); result.IsError || len(backend.actions) != 1 || backend.actions[0].Browser.Mode != BrowserModeExistingProfile {
		t.Fatalf("existing profile mode did not reach the admitted local backend: %+v", result)
	}
	for i, invalid := range []map[string]any{
		{"method": "prepare", "mode": BrowserModeExistingProfile},
		{"method": "prepare", "mode": BrowserModeExistingProfile, "url": "https://user:secret@example.com/"},
		{"method": "prepare", "mode": BrowserModeExistingProfile, "url": "https://example.com/", "pid": 42, "window_id": 88},
		{"method": "prepare", "mode": "isolated_named"},
		{"method": "bind", "mode": BrowserModeExistingProfile, "pid": 42, "window_id": 88},
	} {
		if result := call(strconv.Itoa(i), invalid); !result.IsError {
			t.Fatalf("invalid browser mode request was accepted: %v", invalid)
		}
	}
	if len(backend.actions) != 1 {
		t.Fatalf("invalid browser mode reached the backend: %+v", backend.actions)
	}
}

func TestExistingProfileSchemaStaysOnLocalDSH(t *testing.T) {
	backend := NewDesktopControlGate(&existingProfileComputer{}, nil)
	core := &Core{opts: CoreOptions{ComputerUse: backend, AdvertiseBrowserUse: true}}
	raw, _ := json.Marshal(core.Capabilities())
	if !strings.Contains(string(raw), `"browser_use":true`) || strings.Contains(string(raw), `"browser_existing_profile"`) {
		t.Fatalf("existing profile leaked into executor registration: %s", raw)
	}
	standard := localComputerAction(backend, false, false)
	hostTools := []HostTool{{Name: standard.Name, Description: standard.Description, InputSchema: standard.Parameters}}
	for _, tc := range []struct {
		adapter BrainAdapter
		backend ComputerUseBackend
		remote  bool
		want    bool
	}{
		{newDSHAdapter(), backend, false, true},
		{newDSHAdapter(), &browserComputer{}, false, false},
		{newDSHAdapter(), backend, true, false},
		{NewCodexAppServerAdapter(), backend, false, false},
	} {
		core := &Core{opts: CoreOptions{ComputerUse: tc.backend}}
		host := &BrainHost{adapter: tc.adapter, opts: ACPAgentOptions{Core: core}, caps: BrainCapabilities{HostTools: true}}
		config := AgentTurnConfig{}
		if tc.remote {
			config.HostTools = hostTools
		}
		tools, err := host.turnTools(config, tc.remote)
		if err != nil {
			t.Fatal(err)
		}
		var tool BrainTool
		for _, candidate := range tools {
			if candidate.Name == ToolNameComputerAction {
				tool = candidate
			}
		}
		raw, _ := json.Marshal(tool.Parameters)
		if tool.Name == "" || strings.Contains(string(raw), `"existing_profile"`) != tc.want || strings.Contains(tool.Description, "explicitly asks") != tc.want {
			t.Fatalf("unexpected existing profile tool: %s %s", tool.Description, raw)
		}
		if strings.Contains(tool.Description, "this browser mode is unavailable") == tc.want {
			t.Fatalf("unexpected guidance for signed-in Chrome: %s", tool.Description)
		}
	}
}

func TestBrowserDriverRefusesExistingProfileWithoutCallingDriver(t *testing.T) {
	driver, logPath, err := fakeCua(t)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Browser(t.Context(), "task", BrowserRequest{
		Method: "prepare", Mode: BrowserModeExistingProfile, URL: "https://example.com",
	}); err == nil {
		t.Fatal("the generic browser driver accepted the existing profile")
	}
	raw, err := os.ReadFile(logPath)
	if err != nil || !bytes.Equal(raw, initial) {
		t.Fatalf("the generic browser driver made an unexpected call: %q, %v", raw, err)
	}
}

func TestBrowserStructuredRefusalsPreserveMutationUncertainty(t *testing.T) {
	for _, tc := range []struct {
		code     string
		rejected bool
	}{{"browser_ref_stale", true}, {"browser_origin_outside_scope", true}, {"browser_input_incomplete", false}, {"browser_consent_revoked", false}} {
		err := browserDriverRefusal("browser_type", map[string]any{
			"status":  "refused",
			"refusal": map[string]any{"code": tc.code, "message": "personal page details"},
		})
		var driverError *CuaDriverError
		if !errors.As(err, &driverError) || driverError.Code != tc.code || strings.Contains(err.Error(), "personal page details") || errors.Is(err, ErrComputerActionRejected) != tc.rejected {
			t.Fatalf("incorrect structured classification for %s: %v", tc.code, err)
		}
	}
}

func TestBrowserDriverUsesExactTabAndHostSession(t *testing.T) {
	driver, logPath, err := fakeCua(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, sessionID := range []string{"session-a", "session-b"} {
		blocks, err := driver.Browser(context.Background(), sessionID, BrowserRequest{Method: "observe", TargetID: "target-task", TabID: "tab-task", IncludeScreenshot: true})
		if err != nil || len(blocks) != 2 || blocks[1].Data == "" || !strings.Contains(blocks[0].Text, "target-task") {
			t.Fatalf("exact tab observation: %+v %v", blocks, err)
		}
	}
	_, err = driver.Browser(context.Background(), "session-a", BrowserRequest{Method: "prepare"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(logPath)
	var sessions []string
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "get_browser_state ") {
			continue
		}
		payload := line[strings.Index(line, " ")+1 : strings.LastIndex(line, " telemetry=")]
		var args map[string]any
		if err := json.Unmarshal([]byte(payload), &args); err != nil {
			t.Fatal(err)
		}
		if args["target_id"] != "target-task" || args["tab_id"] != "tab-task" || args["include_screenshot"] != true || args["snapshot_format"] != "semantic_v2" {
			t.Fatalf("wrong target: %v", args)
		}
		sessions = append(sessions, args["session"].(string))
	}
	if len(sessions) != 2 || sessions[0] == sessions[1] || !strings.Contains(string(raw), `"profile":{"mode":"isolated_new"}`) {
		t.Fatalf("driver sessions or isolated profile: %s", raw)
	}
}

func TestBrowserPrepareDiscoversOnlyItsWindowAndBindsWithoutDesktopCapture(t *testing.T) {
	driver, logPath, err := fakeCua(t)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := driver.Browser(context.Background(), "browser-task", BrowserRequest{Method: "prepare"})
	if err != nil {
		t.Fatal(err)
	}
	var prepared struct {
		PID     int `json:"prepared_pid"`
		Windows []struct {
			PID      int `json:"pid"`
			WindowID int `json:"window_id"`
		} `json:"windows"`
	}
	if err := json.Unmarshal([]byte(blocks[0].Text), &prepared); err != nil {
		t.Fatal(err)
	}
	if prepared.PID != 1208 || len(prepared.Windows) != 1 || prepared.Windows[0].PID != 1208 || prepared.Windows[0].WindowID != 983170 {
		t.Fatalf("prepare did not expose only its own native window: %s", blocks[0].Text)
	}
	if _, err := driver.Browser(context.Background(), "browser-task", BrowserRequest{Method: "bind", PID: prepared.PID}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(logPath)
	if !strings.Contains(string(raw), `"window_id":983170`) || strings.Contains(string(raw), "get_desktop_state") {
		t.Fatalf("bind did not choose sole prepared window or captured the desktop: %s", raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = driver.Browser(ctx, "browser-task", BrowserRequest{Method: "bind", PID: 99999})
	if err == nil {
		t.Fatal("a foreign process's window was chosen for missing prepared process")
	}
}

// Exercise the unchanged DSH adapter's host-tool entry point as well as Core:
// the browser action must remain approved, identified and reported as a real
// tool call in the same turn.
func TestACPAgentBrowserHostTool(t *testing.T) {
	command := dshAcpCommand(t)
	model := newScriptedToolModel(t)
	model.name = ToolNameComputerAction
	model.args = `{"action":"browser","description":"Select the Saturday session","browser":{"method":"click","target_id":"task-target","tab_id":"task-tab","ref":"p1:2"}}`
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	computer := &browserComputer{}
	core, err := NewCore(CoreOptions{WorkRoot: filepath.Join(t.TempDir(), "work"), ComputerUse: computer})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(core.Close)
	f := startACPFixture(t, ctx, ACPAgentOptions{Command: command, Core: core, Upstream: ACPModelUpstream{BaseURL: model.server.URL + "/v1", Model: "scripted"}})
	f.start(t, ctx, "sesn_browser", "turn_1", "Select the Saturday session")
	assertIdle(t, f.platform.waitIdle(t, "turn_1"), TurnOutcomeCompleted)
	computer.mu.Lock()
	defer computer.mu.Unlock()
	if len(computer.actions) != 1 || computer.actions[0].ToolCallID != "call_h1" || computer.actions[0].SessionID != "sesn_browser" || computer.actions[0].Browser.Method != "click" {
		t.Fatalf("ACP did not dispatch identified browser action: %+v", computer.actions)
	}
	events := eventsOf(f.platform.snapshot(), "turn_1")
	if got := strings.Join(eventTypes(events), ","); got != "session.status_running,agent.tool_use,agent.tool_result,agent.message,session.status_idle" {
		t.Fatalf("browser events = %s", got)
	}
}

func TestBrowserObservationPreservesControlRecovery(t *testing.T) {
	ctx := context.Background()
	backend := &controlBackend{err: errors.New("tab screenshot unavailable")}
	gate := NewDesktopControlGate(backend, &controlNative{})
	defer gate.Close()
	observation := ComputerActionRequest{SessionID: "task", Action: ComputerActionBrowser, Browser: &BrowserRequest{Method: "observe", TargetID: "t", TabID: "p"}}
	if _, err := gate.Action(ctx, observation); err == nil {
		t.Fatal("expected screenshot failure")
	}
	backend.err = nil
	if _, err := gate.Action(ctx, observation); err != nil {
		t.Fatalf("read-only capture failure blocked future observation: %v", err)
	}
	if err := gate.Grant(ctx, 1, "lease", "user", time.Now().Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Action(ctx, observation); err == nil {
		t.Fatal("browser captured during human takeover")
	}
	if err := gate.Release(ctx, 1, "lease", true); err != nil {
		t.Fatal(err)
	}
	mutation := ComputerActionRequest{SessionID: "task", Action: ComputerActionBrowser, Browser: &BrowserRequest{Method: "click"}}
	if _, err := gate.Action(ctx, mutation); !errors.Is(err, ErrDesktopObservation) {
		t.Fatalf("browser mutation bypassed post-handback observation: %v", err)
	}
	if _, err := gate.Action(ctx, observation); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Action(ctx, mutation); err != nil {
		t.Fatalf("browser did not resume after fresh page observation: %v", err)
	}
}
