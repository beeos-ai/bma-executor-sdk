package bmaexecutor

// The DSH adapter: bma-dsh-acp, the shared DSH adapter of BMA as an ACP agent
// (ADR-0027), driven over ACP v1 on stdio.
//
//	BrainHost / BrainSink                 DSH adapter                       bma-dsh-acp (ACP)
//	Open                                  open/load the session             session/new | session/load (_meta.bma, customTools)
//	BrainOpen.History                     a new conversation's past         session/new _meta.bma.history (initialize _meta.bma.historyRebuild)
//	                                      permission mode                   session/set_mode
//	Prompt                                prompt                            session/prompt (_meta.bma.inputId, toolPolicy, reasoningEffort,
//	                                                                        hostTools, inputSkills)
//	Steer                                 input into the running prompt     _bma/session/steer (initialize _meta.bma.steering)
//	Delta                                 <-                                agent_message_chunk / agent_thought_chunk (messageId)
//	Message                               <-                                _bma/message (durable text of a messageId)
//	ToolUse                               <-                                tool_call (_meta.bma.name, permission)
//	Permission                            <->                               session/request_permission
//	Call                                  <->                               _bma/tools/call
//	ToolResult                            <-                                tool_call_update completed | failed
//	ctx canceled                          ->                                session/cancel; kill after CancelGrace
//
// One agent process serves every session (about 2 MiB each on top of about
// 90 MiB, see its README). When it does not answer a cancel within
// CancelGrace its process group is killed, which ends the other running turns
// too; the next turn starts a new process and loads its conversation.
//
// Model requests go to a loopback proxy with a per-session placeholder key
// (agent_acp_proxy.go); the proxy forwards only during a running prompt,
// refuses a request whose tools are not the allowed tools, and adds the
// turn's real credential.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// acpSteer is bma-dsh-acp's request that joins an input to the running prompt.
const acpSteer = "_bma/session/steer"

// newDSHAdapter is the adapter of bma-dsh-acp.
func newDSHAdapter() *dshAdapter {
	return &dshAdapter{convs: map[string]*dshConv{}}
}

// localBrowserProfile marks the adapter with the local Chrome tool extension.
func (*dshAdapter) localBrowserProfile() {}

// DSH reloads a conversation when its working directory changes.
func (*dshAdapter) supportsTurnCwd() {}

type dshAdapter struct {
	env   BrainEnv
	proxy *acpModelProxy

	mu     sync.Mutex
	proc   *acpProcess
	convs  map[string]*dshConv // by wire id (dshWireID of the handle: the id the agent knows)
	closed bool
}

type dshConv struct {
	a           *dshAdapter
	id          string // the conversation's id on the wire: its handle (dshWireID)
	ref         string // the conversation's handle (executor_session_ref)
	sessionID   string // the platform session
	placeholder string
	proc        *acpProcess
	mode        string
	cwd         string // bound by session/new or session/load
	// tools are the turn's tools besides the six (BrainOpen.Tools); the
	// custom tools among them are bound when the session opens.
	tools  []BrainTool
	prompt *dshPrompt
}

// dshPrompt is the input the conversation is running.
type dshPrompt struct {
	ctx   context.Context
	sink  BrainSink
	route BrainModelRoute
	// tools are the tools its model requests may carry.
	tools map[string]bool
}

// dshCustomTools are the custom tools among tools, as session _meta.bma.customTools.
func dshCustomTools(tools []BrainTool) []BrainTool {
	return slices.DeleteFunc(slices.Clone(tools), func(t BrainTool) bool { return !t.Custom })
}

// dshHostTools are the host tools among tools, as prompt _meta.bma.hostTools.
func dshHostTools(tools []BrainTool) []BrainTool {
	return slices.DeleteFunc(slices.Clone(tools), func(t BrainTool) bool { return t.Custom })
}

func (a *dshAdapter) log(level LogLevel, message string, err error) {
	if a.env.Log != nil {
		a.env.Log(level, message, err)
	}
}

func (a *dshAdapter) Start(ctx context.Context, env BrainEnv) (BrainCapabilities, error) {
	if env.Upstream.BaseURL == "" && !env.PlatformModel {
		return BrainCapabilities{}, errors.New("bmaexecutor: ACPAgentOptions.Upstream.BaseURL is required unless PlatformModel is set")
	}
	a.env = env
	proxy, err := startACPModelProxy(a)
	if err != nil {
		return BrainCapabilities{}, err
	}
	a.proxy = proxy
	proc, err := a.ensureProcess(ctx)
	if err != nil {
		proxy.close()
		return BrainCapabilities{}, err
	}
	init := proc.init
	id := env.HarnessID
	if id == "" {
		id = "dsh"
	}
	return BrainCapabilities{
		Harness: AgentHarnessCapability{
			ID: id, Version: init.AgentInfo.Version + "+dsh" + init.Meta.Bma.DSH, Protocol: "acp/1",
			AgentName: init.AgentInfo.Name, AgentVersion: init.AgentInfo.Version,
			Streaming: init.Meta.Bma.Streaming, PermissionRelay: init.Meta.Bma.PermissionRelay,
			SessionLoad: init.AgentCapabilities.LoadSession, ImageInputs: init.AgentCapabilities.PromptCapabilities.Image,
		},
		ModelCredentials: BrainModelPlatform,
		ModelChoice:      true,
		ThinkingLevels:   init.Meta.Bma.ReasoningEfforts,
		ImageInputs:      init.AgentCapabilities.PromptCapabilities.Image,
		HostTools:        true,
		CustomTools:      true,
		InputSkills:      true,
		Steering:         init.Meta.Bma.Steering,
		HistoryRebuild:   init.Meta.Bma.HistoryRebuild,
	}, nil
}

func (a *dshAdapter) Close() error {
	a.mu.Lock()
	a.closed = true
	proc := a.proc
	a.mu.Unlock()
	if proc != nil {
		proc.kill(a.env.KillGrace)
	}
	if a.proxy != nil {
		a.proxy.close()
	}
	return nil
}

// ensureProcess returns the running agent process, starting (and checking) a new one when needed.
func (a *dshAdapter) ensureProcess(ctx context.Context) (*acpProcess, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, errors.New("agent is closed")
	}
	if a.proc != nil && a.proc.alive() {
		proc := a.proc
		a.mu.Unlock()
		return proc, nil
	}
	a.mu.Unlock()
	proc, err := startACPProcess(ctx, acpLaunch{env: a.env, extraEnv: []string{"BMA_DSH_ACP_HOME=" + a.env.StateDir}}, a)
	if err != nil {
		return nil, err
	}
	if violation := acpCatalogViolation(proc.init.Meta.Bma.Tools); violation != "" {
		proc.kill(a.env.KillGrace)
		return nil, errors.New(violation)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.proc != nil && a.proc.alive() { // lost a start race
		go proc.kill(a.env.KillGrace)
		return a.proc, nil
	}
	a.proc = proc
	return proc, nil
}

func (a *dshAdapter) Open(ctx context.Context, req BrainOpen) (BrainSession, error) {
	proc, err := a.ensureProcess(ctx)
	if err != nil {
		return nil, &AgentError{Code: AgentErrorCodeAgentUnavailable, Message: "agent unavailable: " + err.Error()}
	}
	ref := cmp.Or(req.Ref, req.New)
	if !ownsRef(req.SessionID, ref) {
		return nil, &AgentError{Code: AgentErrorCodeAgentError, Message: "the local conversation " + ref + " is not this session's (" + req.SessionID + ")"}
	}
	c, _ := req.Current.(*dshConv)
	reuse := c != nil && c.proc == proc && c.Ready()
	if reuse && (c.cwd != req.Cwd || !sameBrainTools(dshCustomTools(c.tools), dshCustomTools(req.Tools))) {
		// DSH binds the working directory, system prompt and custom tools at
		// open. Reload just this conversation with its durable history.
		if err := c.Suspend(ctx); err != nil {
			return nil, acpOpenError(proc, "agent session/close", err)
		}
		req.Ref, ref = c.ref, c.ref
		reuse = false
	}
	if !reuse {
		c = &dshConv{a: a, id: dshWireID(ref), ref: ref, sessionID: req.SessionID, placeholder: c.placeholderOrNew()}
		meta := map[string]any{"sessionId": dshWireID(ref), "systemPrompt": req.SystemPrompt, "model": a.modelMeta(c, req.Model, req.Metadata)}
		if custom := dshCustomTools(req.Tools); len(custom) > 0 {
			meta["customTools"] = custom
		}
		var res acpSessionResponse
		if req.Ref != "" {
			err = proc.call(ctx, "session/load", map[string]any{"sessionId": dshWireID(req.Ref), "cwd": req.Cwd, "mcpServers": []any{}, "_meta": map[string]any{acpMetaKey: meta}}, &res)
			var acpErr *acpError
			if errors.As(err, &acpErr) && acpErr.Code == CodeNotFound {
				return nil, fmt.Errorf("agent conversation %s: %w", req.Ref, ErrConversationLost)
			}
		} else {
			if len(req.History) > 0 {
				meta["history"] = req.History
			}
			err = proc.call(ctx, "session/new", map[string]any{"cwd": req.Cwd, "mcpServers": []any{}, "_meta": map[string]any{acpMetaKey: meta}}, &res)
		}
		if err != nil {
			return nil, acpOpenError(proc, "agent session", err)
		}
		if violation := acpToolsViolation(slices.Sorted(maps.Keys(brainToolNames(dshCustomTools(req.Tools)))), res.Meta.Bma.ToolCatalog); violation != "" {
			return nil, &AgentError{Code: AgentErrorCodeAgentProtocolError, Message: violation}
		}
		c.proc, c.mode, c.cwd = proc, "default", req.Cwd
		a.mu.Lock()
		a.convs[c.id] = c
		a.mu.Unlock()
	}
	c.tools = req.Tools
	if c.mode != req.Mode {
		if err := proc.call(ctx, "session/set_mode", map[string]any{"sessionId": c.id, "modeId": req.Mode}, nil); err != nil {
			return nil, acpOpenError(proc, "agent set_mode", err)
		}
		c.mode = req.Mode
	}
	return c, nil
}

// dshWireID is the agent's session id of a conversation handle. The agent
// takes [A-Za-z0-9_.:-] only: the handle's "@" is ":" there. The handle of a
// session's first conversation, before handles had a suffix, is the session
// id and is its own.
func dshWireID(ref string) string { return strings.Replace(ref, "@", ":", 1) }

// placeholderOrNew keeps a conversation's placeholder key across reopens.
func (c *dshConv) placeholderOrNew() string {
	if c != nil {
		return c.placeholder
	}
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	return "bma-local-" + hex.EncodeToString(key)
}

func (a *dshAdapter) modelMeta(c *dshConv, model string, metadata map[string]string) map[string]any {
	meta := map[string]any{"baseUrl": a.proxy.url + "/v1", "token": c.placeholder, "model": model}
	for key, name := range map[string]string{"model_context_window": "contextWindow", "model_max_output_tokens": "maxOutputTokens"} {
		if n, err := strconv.Atoi(metadata[key]); err == nil && n > 0 {
			meta[name] = n
		}
	}
	return meta
}

func (c *dshConv) Ref() string { return c.ref }

func (c *dshConv) Ready() bool {
	if c.proc == nil || !c.proc.alive() {
		return false
	}
	// Suspend removes the old binding under the adapter lock. Keep proc
	// immutable for a concurrent Ready call while the session reloads.
	c.a.mu.Lock()
	defer c.a.mu.Unlock()
	return c.a.convs[c.id] == c
}

func (c *dshConv) Prompt(ctx context.Context, in BrainInput, sink BrainSink) error {
	if in.Model == nil || (in.Model.baseURL == "" && in.Model.platform == nil) {
		return errors.New("the platform handed no model credential for this turn (turn.start metadata model_base_url, model_token)")
	}
	a := c.a
	a.mu.Lock()
	c.prompt = &dshPrompt{ctx: ctx, sink: sink, route: *in.Model, tools: brainToolNames(c.tools)}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		c.prompt = nil
		a.mu.Unlock()
	}()
	meta := map[string]any{"inputId": in.InputID}
	if len(in.ToolPolicy) > 0 {
		meta["toolPolicy"] = in.ToolPolicy
	}
	if in.Effort != "" {
		meta["reasoningEffort"] = in.Effort
	}
	if host := dshHostTools(c.tools); len(host) > 0 {
		meta["hostTools"] = host
	}
	if len(in.Skills) > 0 {
		meta["inputSkills"] = in.Skills
	}
	params := map[string]any{"sessionId": c.id, "prompt": acpPromptBlocks(in), "_meta": map[string]any{acpMetaKey: meta}}
	return promptACP(ctx, c.proc, params, a.env.CancelGrace, a.env.KillGrace)
}

// Steer hands the running prompt a text input (_bma/session/steer): DSH
// reads it at the prompt's next step boundary. The agent refuses it (invalid
// request) when its prompt is not running or is ending.
func (c *dshConv) Steer(ctx context.Context, in BrainInput) error {
	a := c.a
	a.mu.Lock()
	running := c.prompt != nil
	a.mu.Unlock()
	if !running || len(in.Images) > 0 || !c.proc.init.Meta.Bma.Steering {
		return ErrNotSteered
	}
	err := c.proc.call(ctx, acpSteer, map[string]any{"sessionId": c.id, "inputId": in.InputID,
		"prompt": []map[string]any{{"type": "text", "text": in.Text}}}, nil)
	var acpErr *acpError
	if errors.As(err, &acpErr) && acpErr.Code == CodeInvalidRequest {
		return fmt.Errorf("%w: %s", ErrNotSteered, acpErr.Message)
	}
	return err
}

func (c *dshConv) Suspend(ctx context.Context) error {
	a := c.a
	if c.proc != nil && c.proc.alive() {
		err := c.proc.call(ctx, "session/close", map[string]any{"sessionId": c.id}, nil)
		var acpErr *acpError
		if err != nil && !(errors.As(err, &acpErr) && acpErr.Code == CodeNotFound) && c.proc.alive() {
			return fmt.Errorf("agent session/close: %w", err)
		}
	}
	a.forget(c)
	return nil
}

func (c *dshConv) Close(ctx context.Context) error {
	a := c.a
	a.forget(c)
	if c.proc != nil && c.proc.alive() {
		return c.proc.call(ctx, "session/close", map[string]any{"sessionId": c.id}, nil)
	}
	return nil
}

func (a *dshAdapter) forget(c *dshConv) {
	a.mu.Lock()
	if a.convs[c.id] == c {
		delete(a.convs, c.id)
	}
	a.mu.Unlock()
}

// running is the conversation proc knows by wire and its running prompt.
func (a *dshAdapter) running(proc *acpProcess, wire string) (*dshConv, *dshPrompt) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.convs[wire]
	if c == nil || c.proc != proc {
		return nil, nil
	}
	return c, c.prompt
}

// routeFor is the running prompt of the conversation holding placeholder
// (agent_acp_proxy.go), with its session id; nil when none runs.
func (a *dshAdapter) routeFor(placeholder string) (*dshPrompt, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.convs {
		if c.placeholder == placeholder {
			return c.prompt, c.sessionID
		}
	}
	return nil, ""
}

// --- agent -> executor ---

func (a *dshAdapter) onNotification(proc *acpProcess, method string, raw json.RawMessage) {
	switch method {
	case "session/update":
		var n struct {
			SessionID string    `json:"sessionId"`
			Update    acpUpdate `json:"update"`
		}
		if json.Unmarshal(raw, &n) != nil {
			return
		}
		_, p := a.running(proc, n.SessionID)
		if p == nil {
			return
		}
		u := n.Update
		switch u.Kind {
		case "agent_message_chunk", "agent_thought_chunk":
			if text, ok := u.chunkText(); ok {
				p.sink.Delta(acpChunkKind(u.Kind), u.MessageID, text)
			}
		case "tool_call":
			name := u.Meta.Bma.Name
			if name == "" {
				name = u.Title
			}
			permission := u.Meta.Bma.Permission
			if permission == "" {
				permission = "ask"
			}
			p.sink.ToolUse(BrainCall{ID: u.ToolCallID, Name: name, Input: u.RawInput}, permission)
		case "tool_call_update":
			if content, isError, done := u.toolResult(); done {
				p.sink.ToolResult(u.ToolCallID, content, isError)
			}
		}
	case "_bma/message":
		var m struct {
			SessionID string `json:"sessionId"`
			MessageID string `json:"messageId"`
			Kind      string `json:"kind"`
			Text      string `json:"text"`
		}
		if json.Unmarshal(raw, &m) != nil {
			return
		}
		if _, p := a.running(proc, m.SessionID); p != nil {
			kind := BrainKindMessage
			if m.Kind == "thinking" {
				kind = BrainKindThinking
			}
			p.sink.Message(kind, m.MessageID, m.Text)
		}
	}
}

func (a *dshAdapter) onRequest(ctx context.Context, proc *acpProcess, method string, raw json.RawMessage) (any, *RPCError) {
	var base struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &base)
	_, p := a.running(proc, base.SessionID)
	if p != nil {
		// The prompt's end (cancel, deadline) also ends what the agent asked for.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(p.ctx, cancel)()
		// An answer to a canceled prompt goes out after its session/cancel,
		// so the agent does not take it as the result of a running turn.
		defer func() {
			if p.ctx.Err() != nil {
				if err := proc.notify("session/cancel", map[string]any{"sessionId": base.SessionID}); err != nil {
					a.log(LogDebug, "acp session/cancel", err)
				}
			}
		}()
	}
	switch method {
	case "session/request_permission":
		var r acpPermissionRequest
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
		}
		if p == nil {
			return acpPermissionOutcome(nil, BrainDecision{Outcome: BrainCanceled}), nil
		}
		d := p.sink.Permission(ctx, BrainCall{ID: r.ToolCall.ToolCallID, Name: r.ToolCall.Title, Input: r.ToolCall.RawInput})
		return acpPermissionOutcome(r.Options, d), nil
	case "_bma/tools/call":
		var r struct {
			ToolCallID string         `json:"toolCallId"`
			Name       string         `json:"name"`
			Input      map[string]any `json:"input"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
		}
		result := refused("stale_turn", "no turn of this session is running in this agent process")
		if p != nil {
			result = p.sink.Call(ctx, BrainCall{ID: r.ToolCallID, Name: r.Name, Input: r.Input})
		}
		response := map[string]any{"text": result.Text, "isError": result.IsError, "outcome": result.Outcome, "errorCode": result.Code}
		if images := acpImages(result.Images); len(images) > 0 {
			response["images"] = images
		}
		return response, nil
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + method}
}

// acpPlatformTools are the six platform tools (CMA agent_toolset names).
var acpPlatformTools = []string{ToolNameBash, ToolNameEdit, ToolNameGlob, ToolNameGrep, ToolNameRead, ToolNameWrite}

func acpCatalogViolation(catalog []string) string {
	return acpToolsViolation(slices.Sorted(slices.Values(acpPlatformTools)), catalog)
}
