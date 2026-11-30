package bmaexecutor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// This opt-in integration consumes the definitions exported by the BMA server
// worktree, then passes them through the installed DSH adapter and its remote
// host-tool route. It uses a scripted model and MCP endpoint, with no product
// account, external model request or user browser involved.
func TestACPAgentRemoteBrowserContract(t *testing.T) {
	path := os.Getenv("BMA_BROWSER_HOST_TOOLS_FILE")
	if path == "" {
		t.Skip("BMA_BROWSER_HOST_TOOLS_FILE is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var definitions []HostTool
	if err := json.Unmarshal(raw, &definitions); err != nil {
		t.Fatal(err)
	}
	if len(definitions) != 2 {
		t.Fatal("expected BMA's two capability-gated computer host tools")
	}
	model := newScriptedToolModel(t)
	model.name = ToolNameComputerAction
	model.args = `{"action":"browser","description":"Inspect the task tab","browser":{"method":"observe","target_id":"remote-target","tab_id":"remote-tab","include_screenshot":true}}`
	var mu sync.Mutex
	var got map[string]any
	var authorization string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "serverInfo": map[string]any{"name": "browser-contract", "version": "1"}}
		if req.Method == "tools/call" {
			mu.Lock()
			got, authorization = req.Params, r.Header.Get("Authorization")
			mu.Unlock()
			result = map[string]any{"isError": false, "content": []map[string]any{
				{"type": "text", "text": "task tab current state; page ref p2:1"},
				{"type": "image", "mimeType": "image/png", "data": hostToolPNG},
			}, "structuredContent": map[string]any{"outcome": "executed", "replayed": false}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer endpoint.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := startACPFixture(t, ctx, ACPAgentOptions{Command: bmaDshAcpCommand(t), PlatformTools: true,
		Upstream: ACPModelUpstream{BaseURL: model.server.URL + "/v1", Model: "scripted"}})
	f.start(t, ctx, "sesn_remote_browser", "turn_1", "inspect the task page", func(p *TurnStartParams) {
		p.Metadata = map[string]string{"tools_mcp_url": endpoint.URL, "tools_mcp_token": "test-browser-token"}
		p.Config.HostTools = definitions
	})
	f.platform.waitFor(t, "browser approval", func() bool { return len(f.platform.interactions) == 1 })
	approval := f.platform.interactions[0]
	if approval.ToolName != ToolNameComputerAction {
		t.Fatalf("wrong approval tool %q", approval.ToolName)
	}
	if _, err := f.executor.RespondInteraction(ctx, InteractionResponseParams{SessionID: "sesn_remote_browser", InteractionID: approval.InteractionID, Outcome: InteractionOutcomeAllow}); err != nil {
		t.Fatal(err)
	}
	assertIdle(t, f.platform.waitIdle(t, "turn_1"), TurnOutcomeCompleted)
	mu.Lock()
	defer mu.Unlock()
	if got["name"] != ToolNameComputerAction || authorization != "Bearer test-browser-token" {
		t.Fatal("browser call did not use its remote MCP route")
	}
	args, _ := got["arguments"].(map[string]any)
	browser, _ := args["browser"].(map[string]any)
	meta, _ := got["_meta"].(map[string]any)
	if args["action"] != "browser" || browser["method"] != "observe" || browser["target_id"] != "remote-target" || meta[metaApproval] != approval.InteractionID {
		t.Fatalf("typed browser call or approval lost: %v", got)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	schema := string(model.schemas[ToolNameComputerAction])
	if model.images != 1 || !strings.Contains(schema, `"browser"`) || !strings.Contains(schema, `"method"`) || !strings.Contains(schema, `"pointer_action"`) {
		t.Fatalf("remote model did not receive complete BMA browser schema or image: image count=%d schema=%s", model.images, schema)
	}
	for _, event := range eventsOf(f.platform.snapshot(), "turn_1") {
		body := eventJSON(t, event)
		raw, _ := json.Marshal(body)
		if body["type"] == AgentEventTypeAgentToolResult && strings.Contains(string(raw), hostToolPNG) {
			t.Fatal("remote image leaked into persistent tool event")
		}
	}
}
