package bmaexecutor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDSHReloadsOnlyTheSessionChangingWorkingDirectory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, b := t.TempDir(), t.TempDir()
	f := startACPFixture(t, ctx, ACPAgentOptions{AllowedRoots: []string{a, b}, Env: []string{"BMA_ACP_FAKE_STRICT=1"}})
	run := func(session, turn, input, dir string) TurnStartResult {
		t.Helper()
		result := f.start(t, ctx, session, turn, input, func(p *TurnStartParams) { p.Config.Cwd = dir })
		assertIdle(t, f.platform.waitIdle(t, turn), TurnOutcomeCompleted)
		return result
	}
	first := run("sesn_moved", "turn_1", "hello", a)
	run("sesn_other", "turn_2", "hello", a)
	moved := run("sesn_moved", "turn_3", "history", b)
	if !moved.Resumed || moved.ExecutorSessionRef != first.ExecutorSessionRef {
		t.Fatalf("lost the original conversation %s: %+v", first.ExecutorSessionRef, moved)
	}
	if got := messageTexts(t, f.platform.snapshot(), "turn_3"); got != "hello" {
		t.Fatalf("history after switching directories = %q", got)
	}
	run("sesn_moved", "turn_4", "hello", b)
	run("sesn_other", "turn_5", "hello", a)
	for _, verb := range []string{"close", "load"} {
		if got := callsOf(t, f, verb); !slices.Equal(got, []string{dshWireID(first.ExecutorSessionRef)}) {
			t.Fatalf("session/%s calls = %v, want only the moved session once", verb, got)
		}
	}
}

// Check the working directory the real DSH agent gives its model and where a
// relative write actually lands after switching directories.
func TestDSHModelSeesUpdatedWorkingDirectory(t *testing.T) {
	command := bmaDshAcpCommand(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	a, b := t.TempDir(), t.TempDir()
	var mu sync.Mutex
	var systems, inputs []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string
				Content any
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		var system, users string
		for _, m := range body.Messages {
			switch m.Role {
			case "system":
				system += fmt.Sprint(m.Content)
			case "user":
				users += fmt.Sprint(m.Content)
			}
		}
		mu.Lock()
		systems, inputs = append(systems, system), append(inputs, users)
		write := len(systems) == 2
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		delta, finish := map[string]any{"content": "ok"}, "stop"
		if write {
			delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "cwd_write", "type": "function",
				"function": map[string]any{"name": "write", "arguments": `{"file_path":"marker.txt","content":"moved"}`}}}}
			finish = "tool_calls"
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", rawJSON(delta))
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", finish)
	}))
	defer model.Close()
	dir := a
	resolve := func(context.Context, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return filepath.EvalSymlinks(dir)
	}
	f := startACPFixture(t, ctx, ACPAgentOptions{Command: command, ResolveTurnCwd: resolve,
		Upstream: ACPModelUpstream{BaseURL: model.URL + "/v1", Model: "scripted"}})
	first := f.start(t, ctx, "sesn_cwd", "turn_1", "initial input", func(p *TurnStartParams) { p.Config.Cwd = a })
	assertIdle(t, f.platform.waitIdle(t, "turn_1"), TurnOutcomeCompleted)
	// The host grants B even if the next request still specifies A.
	mu.Lock()
	dir = b
	mu.Unlock()
	next := f.start(t, ctx, "sesn_cwd", "turn_2", "second input", func(p *TurnStartParams) {
		p.Config.Cwd, p.Config.PermissionMode = a, "accept_edits"
	})
	assertIdle(t, f.platform.waitIdle(t, "turn_2"), TurnOutcomeCompleted)
	if data, err := os.ReadFile(filepath.Join(b, "marker.txt")); err != nil || string(data) != "moved" {
		t.Fatalf("new directory marker = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(a, "marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected marker in old directory: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(systems) != 3 || !strings.Contains(systems[0], first.Effective.Cwd) ||
		!strings.Contains(systems[1], next.Effective.Cwd) || strings.Contains(systems[1], first.Effective.Cwd) {
		t.Fatalf("want system prompts for %q then %q, got %q", a, b, systems)
	}
	if !strings.Contains(inputs[1], "initial input") || !strings.Contains(inputs[1], "second input") {
		t.Fatalf("missing history after switching directories: %q", inputs[1])
	}
}
