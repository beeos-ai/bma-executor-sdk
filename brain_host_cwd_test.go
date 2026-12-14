package bmaexecutor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTurnCwdRequiresOneSupportedAuthority(t *testing.T) {
	command, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := ACPAgentOptions{
		Command: []string{command}, StateDir: t.TempDir(), Core: &Core{},
		ResolveTurnCwd: func(context.Context, string) (string, error) { return "", errors.New("unexpected resolution") },
		AllowedRoots:   []string{t.TempDir()},
	}
	if _, err := NewACPAgent(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("ambiguous root authority: %v", err)
	}
	opts.AllowedRoots = nil
	for _, opts.Profile = range []string{ACPProfileClaudeCode, ACPProfileCodex} {
		if _, err := NewACPAgent(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "does not support ResolveTurnCwd") {
			t.Fatalf("profile %q: %v", opts.Profile, err)
		}
	}
}

// The callback is authoritative even when the platform requests another
// valid workspace or leaves cwd empty. No successful decision is cached.
func TestTurnCwdFollowsSessionGrant(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var revoked atomic.Bool
	resolve := func(_ context.Context, id string) (string, error) {
		if id != "sesn_allowed" || revoked.Load() {
			return "", NewReasonError(CodeForbidden, ReasonSessionRejected, "access denied")
		}
		return dir, nil
	}
	ctx := t.Context()
	f := startACPFixture(t, ctx, ACPAgentOptions{ResolveTurnCwd: resolve})
	res := f.start(t, ctx, "sesn_allowed", "turn_1", "hello", func(p *TurnStartParams) {
		p.Config.Cwd = f.root
		p.Config.PermissionMode = "accept_edits"
	})
	assertIdle(t, f.platform.waitIdle(t, "turn_1"), TurnOutcomeCompleted)
	if res.Effective.Cwd != dir || res.Effective.PermissionMode != "accept_edits" {
		t.Fatalf("effective configuration = %+v", res.Effective)
	}
	refused := func(id, turn string, config *AgentTurnConfig, md map[string]string) {
		t.Helper()
		_, err := f.executor.StartTurn(ctx, TurnStartParams{SessionID: id, TurnID: turn, InputID: "in_" + turn, Config: config,
			Input: []AgentInputBlock{{Type: AgentInputBlockTypeText, Text: "hello"}}, Metadata: md})
		var rpc *RPCError
		if !errors.As(err, &rpc) || rpc.Code != CodeForbidden || rpc.Data == nil || rpc.Data.Reason != ReasonSessionRejected {
			t.Fatalf("%s: %v", turn, err)
		}
	}
	refused("sesn_other", "turn_2", &AgentTurnConfig{Cwd: dir}, nil)
	revoked.Store(true)
	refused("sesn_allowed", "turn_3", nil, nil)
	refused("sesn_allowed", "turn_4", nil, map[string]string{metaToolsURL: "https://tools.invalid"})
}

func TestTurnCannotJoinOpeningWithDifferentGrant(t *testing.T) {
	ctx := t.Context()
	a, b := t.TempDir(), t.TempDir()
	dir := a
	f := startACPFixture(t, ctx, ACPAgentOptions{ResolveTurnCwd: func(context.Context, string) (string, error) {
		return filepath.EvalSymlinks(dir)
	}})
	p := TurnStartParams{SessionID: "sesn_opening", TurnID: "turn_b"}
	f.start(t, ctx, p.SessionID, "turn_a", "hello", func(p *TurnStartParams) { p.Config.PermissionMode = "accept_edits" })
	assertIdle(t, f.platform.waitIdle(t, "turn_a"), TurnOutcomeCompleted)
	// Model a canceled turn whose adapter.Open is still running.
	s := f.agent.session(p.SessionID)
	f.agent.mu.Lock()
	s.opening = &acpOpening{done: make(chan struct{})}
	f.agent.mu.Unlock()
	defer func() {
		f.agent.mu.Lock()
		close(s.opening.done)
		s.opening = nil
		f.agent.mu.Unlock()
	}()
	for _, tc := range []struct{ path, mode string }{{b, "accept_edits"}, {a, "default"}} {
		dir = tc.path
		p.Config = &AgentTurnConfig{PermissionMode: tc.mode}
		_, err := f.agent.OpenTurn(ctx, p)
		var rpc *RPCError
		if !errors.As(err, &rpc) || rpc.Code != CodeResourceUnavailable || rpc.Data == nil || rpc.Data.Reason != "retry_later" {
			t.Fatalf("opening with different grant: %v", err)
		}
	}
}

func TestTurnCwdRejectsInvalidGrantPaths(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(path string) {
		t.Helper()
		a := &BrainHost{opts: ACPAgentOptions{ResolveTurnCwd: func(context.Context, string) (string, error) {
			return path, nil
		}}}
		got, err := a.turnCwd(t.Context(), "sesn_x", base, false)
		var rpc *RPCError
		if got != "" || !errors.As(err, &rpc) || rpc.Data == nil || rpc.Data.Reason != ReasonWorkspaceUnavailable ||
			strings.Contains(err.Error(), base) {
			t.Fatalf("grant %q: cwd %q, err %v", path, got, err)
		}
	}
	for _, path := range []string{"", ".", file, filepath.Join(base, "gone")} {
		check(path)
	}
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(base, "link")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Skip(err)
		}
		check(link)
	})
}
