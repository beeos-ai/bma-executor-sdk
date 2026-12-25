// Package bmaexecutor implements the BMA Executor Protocol (bma.executor.v1.1,
// generated from contracts/bma): the executor end (Client: token bootstrap,
// pluggable transport, JSON-RPC 2.0, registration, heartbeat, reconnect with
// resume, dispatch, tool cancellation, retried results, artifacts, MCP
// channel), the execution Core with registrable capabilities (process.*,
// skill.install, ...), and the harness end (Harness).
package bmaexecutor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MachineIDEnv is the environment variable that carries the machine id of
	// a machine-scoped executor (injected by the machine pool template).
	MachineIDEnv = "BMA_MACHINE_ID"

	// DefaultBaseURL is the executor origin of the hosted deployment.
	DefaultBaseURL        = "https://executor.beeos.ai"
	DefaultRequestTimeout = 30 * time.Second
	// DefaultMaxReconnectAttempts is 0: reconnect until Stop, as gRPC's
	// connection backoff and long-running agents (GitHub Actions runner,
	// Buildkite agent) do.
	DefaultMaxReconnectAttempts = 0
	DefaultReconnectBaseDelay   = time.Second
	// DefaultToolResultRetryAttempts is the total number of tool.result attempts.
	DefaultToolResultRetryAttempts = 5
	// DefaultToolResultRetryBaseDelay is the first retry backoff for tool.result.
	DefaultToolResultRetryBaseDelay = 250 * time.Millisecond
	defaultHeartbeatInterval        = 15 * time.Second
	defaultReconnectMaxDelay        = 60 * time.Second
	// tokenRefreshAt is the fraction of a token's lifetime after which the
	// client sends executor.token.refresh.
	tokenRefreshAt          = 0.7
	defaultLeaseTTL         = time.Minute
	maxTrackedToolResults   = 8192
	maxToolResultRetryDelay = 10 * time.Second
	// maxFrameBytes is the largest frame the client reads, declared as
	// capabilities.max_control_frame_bytes (contract 2.14.0: 8 MiB, the
	// platform's limit in both directions).
	maxFrameBytes = 8 << 20
	// maxRefusedRegistrations is how many registrations in a row the
	// platform may refuse before the client gives up (ErrRegistrationRefused).
	maxRefusedRegistrations = 3
	// suspendCheckInterval is how often the client compares the wall clock
	// with the monotonic clock; a host suspended in between (a laptop's
	// sleep, a paused sandbox) shows as wall time that passed while the
	// monotonic clock stood still. minSuspend is the smallest such gap taken
	// for a suspend, well above any clock adjustment.
	suspendCheckInterval = 500 * time.Millisecond
	minSuspend           = 2 * time.Second
	// Bound each post-resume attempt, but back off when the host has no route.
	resumeWindow         = 30 * time.Second
	resumeRetryMax       = 15 * time.Second
	resumeAttemptTimeout = 5 * time.Second

	// Artifact upload (v1.1 §6.5).
	headerSessionID = "X-BMA-Session-ID"
)

var (
	// ErrNotConnected is returned when a call is attempted before the channel opens.
	ErrNotConnected = errors.New("bmaexecutor: executor channel is not connected")
	// ErrClientStopped is returned after Stop or a terminal close code.
	ErrClientStopped = errors.New("bmaexecutor: client stopped")
	// ErrReplaced is Err after the harness closed with 4004: a newer
	// connection for this executor is authoritative and this one must stop.
	ErrReplaced = errors.New("bmaexecutor: executor connection was replaced (4004)")
	// errResumedFromSuspend ends a connection the host was suspended with.
	errResumedFromSuspend = errors.New("bmaexecutor: host resumed from suspend")
	// ErrReconnectExhausted is Err after a positive MaxReconnectAttempts
	// failed; it wraps the last failure.
	ErrReconnectExhausted = errors.New("bmaexecutor: executor reconnect attempts exhausted")
	// ErrCredentialRejected is wrapped by the token request error when the
	// token endpoint answers 401 or 403 (an invalid or revoked environment
	// key or machine token). A reconnect does not retry it: the client ends
	// with it as Err. A TokenSource may wrap it for the same effect.
	ErrCredentialRejected = errors.New("bmaexecutor: executor credential rejected")
	// ErrRegistrationRefused is Err after the platform refused the
	// executor's registration maxRefusedRegistrations times in a row: the
	// close 4002 "runtime registration refused" right after
	// executor.register, or an executor.register error for the executor's
	// capabilities. It is a configuration error (a machine-scoped executor
	// must declare the process or agent capability) that reconnecting
	// cannot fix. It wraps the last refusal.
	ErrRegistrationRefused = errors.New("bmaexecutor: executor registration refused")
)

// ConnectionState is the executor control channel state (ConnectionState* values).
type ConnectionState string

type LogLevel string

const (
	LogDebug LogLevel = "debug"
	LogInfo  LogLevel = "info"
	LogWarn  LogLevel = "warn"
	LogError LogLevel = "error"
)

// LogEvent is emitted through Options.OnLog.
type LogEvent struct {
	Level   LogLevel
	Message string
	Err     error
}

// SessionAssignHandler handles an inbound session.assign.
type SessionAssignHandler func(ctx context.Context, params SessionAssignParams) (SessionAssignResult, error)

// SessionStopHandler handles an inbound session.stop.
type SessionStopHandler func(ctx context.Context, params SessionStopParams) (SessionStopResult, error)

// DrainHandler handles an inbound executor.drain.
type DrainHandler func(ctx context.Context, params ExecutorDrainParams) (ExecutorDrainResult, error)

// Options configures a Client.
type Options struct {
	// EnvironmentKey is the bearer of the token exchange: an environment key
	// (POST /v1/environments/{EnvironmentID}/token), or a machine daemon token
	// for a machine-scoped executor (POST /v1/machines/{MachineID}/token).
	EnvironmentKey string
	// EnvironmentID is the selfhost environment. EnvironmentID and MachineID
	// are alternatives: setting both is an error. With neither the client
	// registers a machine-scoped executor on the legacy machine token alias
	// POST /api/v1/executors/token; an environment key always needs
	// EnvironmentID.
	EnvironmentID string
	// MachineID is the machine of a machine-scoped executor, taken from
	// BMA_MACHINE_ID (MachineIDEnv) when empty and EnvironmentID is empty.
	// The id must equal the machine of the credential, otherwise the server
	// answers 404.
	MachineID    string
	Executor     ExecutorInfo
	Capabilities Capabilities
	// Labels are reported with executor.register (ExecutorInfo.Labels, contract
	// 1.4.0) and added to Executor.Labels: at most 32, each 1-64 characters of
	// a-z 0-9 . _ - . They are the machine owner's local configuration; the
	// platform accepts them as given and uses them only to narrow a choice
	// among machines the project is already authorized to use, never for an
	// authorization or security decision.
	Labels []string
	// RemoteBrain is the machine owner's consent to let a brain that runs on
	// another machine use this machine as its hands (Capabilities.RemoteBrain,
	// contract 1.4.0). It is off unless the owner turns it on here, in the
	// executor's local configuration; the platform only reads it back and has
	// no way to switch it on. It applies to a machine the tenant owns; a
	// platform-hosted brain driving this machine does not need it.
	RemoteBrain bool
	// Protocol is the WebSocket subprotocol and executor.register protocol.
	// Defaults to ProtocolV11.
	Protocol string

	BaseURL string
	WSURL   string
	// TokenSource replaces the token exchange bootstrap, for example
	// StaticToken for a local harness. When set, EnvironmentKey and BaseURL
	// are not used.
	TokenSource func(ctx context.Context) (ExecutorTokenResponse, error)
	// Dial opens the control connection. Defaults to WebSocketDialer with
	// HTTPClient; see UnixSocketDialer, ListenUnixSocket and InProcessDialer.
	Dial Dialer
	// HTTPClient is used for the token request, artifact uploads and the
	// default WebSocket dial. Defaults to http.DefaultClient.
	HTTPClient *http.Client
	// RequestTimeout bounds one JSON-RPC request. Defaults to 30s.
	RequestTimeout time.Duration
	// HeartbeatInterval overrides the interval returned by executor.register.
	HeartbeatInterval time.Duration
	// HeartbeatLoad is sampled for each heartbeat.
	HeartbeatLoad func() *ExecutorLoad
	// HeartbeatSessionFiles is sampled for each heartbeat (SessionFiles.Stats).
	HeartbeatSessionFiles func() *SessionFilesStats
	// MaxReconnectAttempts bounds consecutive failed reconnects; the client
	// then ends with ErrReconnectExhausted (see Done and Err). Zero (the
	// default) or a negative value reconnects until Stop.
	MaxReconnectAttempts int
	// ReconnectBaseDelay is the first reconnect backoff (default 1s); it
	// doubles per failed attempt up to ReconnectMaxDelay, with jitter.
	ReconnectBaseDelay time.Duration
	// ReconnectMaxDelay caps the reconnect backoff before jitter. Defaults
	// to 60s.
	ReconnectMaxDelay time.Duration
	Random            func() float64
	// OnHostResumed, when set, is called each time the client notices that
	// the host was suspended and runs again, before it reconnects. It must
	// not block.
	OnHostResumed func()
	// ToolResultRetryAttempts is the total number of attempts for tool.result,
	// session.ready and session.ended, including the first. It defaults to 5;
	// set it to 1 to disable retries.
	ToolResultRetryAttempts int
	// ToolResultRetryBaseDelay is the first backoff for retryable failures.
	// It defaults to 250ms and doubles per attempt up to 10s.
	ToolResultRetryBaseDelay time.Duration
	// OnToolResultLost is called by the dispatch path when a tool result could
	// not be accepted after all retries, or the error is not retryable. The
	// adapter must persist the result and replay it with the same
	// tool_call_id; the client never drops a result silently.
	OnToolResultLost func(params ToolResultParams, err error)
	OnLog            func(LogEvent)
}

// RPCError is a JSON-RPC error returned by the peer, or returned by a handler
// to answer with a specific code and data.
type RPCError struct {
	Code    int
	Message string
	Data    *JSONRPCErrorData
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("bmaexecutor: json-rpc error %d: %s", e.Code, e.Message)
}

type connection struct {
	conn    Conn
	writeMu sync.Mutex
}

func (c *connection) write(ctx context.Context, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.Write(ctx, payload)
}

type rpcOutcome struct {
	result json.RawMessage
	err    error
}

type rpcRequestEnvelope struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcNotificationEnvelope struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcSuccessEnvelope struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Result  any    `json:"result"`
}

type rpcErrorEnvelope struct {
	JSONRPC string       `json:"jsonrpc"`
	ID      string       `json:"id"`
	Error   JSONRPCError `json:"error"`
}

type rpcInbound struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *string         `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *JSONRPCError   `json:"error"`
}

// runningToolCall tracks one in-flight tool.call so tool.cancel can abort it.
type runningToolCall struct {
	cancel   context.CancelFunc
	reason   string
	canceled bool
}

type requestIDKey struct{}

// RequestID returns the JSON-RPC id of the inbound request whose handler
// received ctx (the idempotency key of retried requests), or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

type devicePermissions struct{ computer, files bool }

// Client is an outbound executor client.
type Client struct {
	// Tools has one typed slot per built-in tool: Tools.Bash.Handle(...).
	// Capabilities shell, files and computer_use follow what is registered.
	Tools Tools

	options    Options
	httpClient *http.Client

	rootCtx context.Context
	cancel  context.CancelFunc
	done    chan struct{}

	mu                sync.Mutex
	conn              *connection
	state             ConnectionState
	stopped           bool
	err               error
	registerResult    *ExecutorRegisterResult
	token             ExecutorTokenResponse
	connectionID      string
	executorID        string
	heartbeatInterval time.Duration
	leaseTTL          time.Duration
	disconnectedAt    time.Time
	sessions          map[string]struct{}
	pending           map[string]chan rpcOutcome
	reconnectAttempts int
	// reconnectTimer is the pending reconnect; reconnectNow makes the next
	// one start without a backoff (the host just resumed).
	reconnectTimer                *time.Timer
	reconnectNow                  bool
	networkDown                   bool
	pathExpedited                 bool
	resumeMinimum, resumeFallback time.Duration
	timing                        func(string, time.Duration, error)
	capabilitiesMu                sync.Mutex
	permissions                   *devicePermissions
	networkAvailable              func() bool
	retryAfterAttempt             error
	// resumedAt is when the host last resumed; cancelAttempt ends the
	// reconnect attempt in progress (nil when there is none).
	resumedAt     time.Time
	cancelAttempt context.CancelFunc
	// refusedStreak counts registrations refused in a row; stableConn is the
	// connection that stayed registered for one heartbeat interval, and
	// stable is closed and replaced whenever a connection becomes stable.
	refusedStreak        int
	stableConn           *connection
	stable               chan struct{}
	completedToolResults map[string]struct{}
	seenToolCalls        map[string]struct{}
	runningToolCalls     map[string]*runningToolCall
	// work counts incoming requests and the async work they started
	// (see Activity). lastWork is when work last began or ended.
	work     int
	lastWork time.Time
	// quiesced refuses new harness work as executor_busy; quiesceRefused
	// counts the requests refused since Quiesce.
	quiesced             bool
	quiesceRefused       int
	toolHandlers         map[string]toolHandler
	toolCallAccept       func(ToolCallParams) error
	afterToolResults     []func(ToolCallParams)
	sessionsLost         []func([]string)
	sessionAssignHandler SessionAssignHandler
	sessionStopHandler   SessionStopHandler
	drainHandler         DrainHandler
	requestHandlers      map[string]func(context.Context, json.RawMessage) (any, error)
	nextID               uint64
	// agent is set by ServeAgent; registered is closed and replaced after
	// every successful executor.register so agent outboxes resend.
	agent      *agentRuntime
	registered chan struct{}
	// sessionContexts caches SessionContext reads.
	sessionContexts sessionContextCache
	// wallNow reads the wall clock without its monotonic reading; tests move
	// it to simulate a suspend.
	wallNow func() time.Time
}

// retiredExecutorHosts are API hosts executors used to dial, retired for
// executors, and the executor host of the same deployment that serves the
// same routes. A base URL stored with one of them (configurations written
// before) is moved to the executor host. Remove an entry once no executor
// dials the old host.
var retiredExecutorHosts = map[string]string{
	"api.bma.beeos.ai":         "executor.beeos.ai",
	"api.staging.bma.beeos.ai": "executor.staging.beeos.ai",
}

// executorOrigin is the deployment origin of base (as BMA_BASE_URL in
// bma-sdk): a trailing /api/v1 is dropped so the /v1 paths are not nested,
// and a retired executor host is replaced by its executor host.
func executorOrigin(base string) string {
	base = strings.TrimSuffix(strings.TrimRight(base, "/"), "/api/v1")
	if u, err := url.Parse(base); err == nil {
		if host, ok := retiredExecutorHosts[strings.ToLower(u.Hostname())]; ok {
			if p := u.Port(); p != "" {
				host += ":" + p
			}
			u.Host = host
			base = u.String()
		}
	}
	return base
}

// MigrateExecutorURL answers the executor origin for a stored base URL and
// whether it changed: callers that persist the URL write the answer back.
func MigrateExecutorURL(base string) (string, bool) {
	next := executorOrigin(base)
	return next, next != strings.TrimRight(base, "/")
}

// NewClient validates options and returns a disconnected client.
func NewClient(options Options) (*Client, error) {
	if options.TokenSource == nil && strings.TrimSpace(options.EnvironmentKey) == "" {
		return nil, errors.New("bmaexecutor: EnvironmentKey is required")
	}
	if options.Executor.Name == "" {
		return nil, errors.New("bmaexecutor: Executor.Name is required")
	}
	if options.EnvironmentID != "" && options.MachineID != "" {
		return nil, errors.New("bmaexecutor: EnvironmentID and MachineID are alternatives; set one")
	}
	if options.EnvironmentID == "" && options.MachineID == "" {
		options.MachineID = strings.TrimSpace(os.Getenv(MachineIDEnv))
	}
	labels, err := mergeExecutorLabels(options.Executor.Labels, options.Labels)
	if err != nil {
		return nil, err
	}
	options.Executor.Labels = labels
	if options.RemoteBrain {
		options.Capabilities.RemoteBrain = &RemoteBrainCapability{Enabled: true}
	}
	if options.Protocol == "" {
		options.Protocol = ProtocolV11
	}
	if options.BaseURL == "" {
		options.BaseURL = DefaultBaseURL
	}
	options.BaseURL = executorOrigin(options.BaseURL)
	if options.HTTPClient == nil {
		options.HTTPClient = http.DefaultClient
	}
	if options.Dial == nil {
		options.Dial = WebSocketDialer(options.HTTPClient)
	}
	if options.RequestTimeout <= 0 {
		options.RequestTimeout = DefaultRequestTimeout
	}
	if options.HeartbeatInterval <= 0 {
		options.HeartbeatInterval = defaultHeartbeatInterval
	}
	if options.ReconnectBaseDelay <= 0 {
		options.ReconnectBaseDelay = DefaultReconnectBaseDelay
	}
	if options.ReconnectMaxDelay <= 0 {
		options.ReconnectMaxDelay = defaultReconnectMaxDelay
	}
	if options.Random == nil {
		options.Random = rand.Float64
	}
	if options.ToolResultRetryAttempts <= 0 {
		options.ToolResultRetryAttempts = DefaultToolResultRetryAttempts
	}
	if options.ToolResultRetryBaseDelay <= 0 {
		options.ToolResultRetryBaseDelay = DefaultToolResultRetryBaseDelay
	}
	ctx, cancel := context.WithCancel(context.Background())
	client := &Client{
		options:              options,
		httpClient:           options.HTTPClient,
		rootCtx:              ctx,
		cancel:               cancel,
		done:                 make(chan struct{}),
		state:                ConnectionStateDisconnected,
		heartbeatInterval:    options.HeartbeatInterval,
		leaseTTL:             defaultLeaseTTL,
		sessions:             make(map[string]struct{}),
		pending:              make(map[string]chan rpcOutcome),
		completedToolResults: make(map[string]struct{}),
		seenToolCalls:        make(map[string]struct{}),
		runningToolCalls:     make(map[string]*runningToolCall),
		requestHandlers:      make(map[string]func(context.Context, json.RawMessage) (any, error)),
		registered:           make(chan struct{}),
		stable:               make(chan struct{}),
		toolHandlers:         make(map[string]toolHandler),
		wallNow:              func() time.Time { return time.Now().Round(0) },
	}
	client.Tools = newTools(client)
	return client, nil
}

// Start fetches an executor token, connects, registers, and starts heartbeats.
// After a failed Start the client may be started again.
func (c *Client) Start(ctx context.Context) (ExecutorRegisterResult, error) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return ExecutorRegisterResult{}, ErrClientStopped
	}
	if c.conn != nil {
		c.mu.Unlock()
		return ExecutorRegisterResult{}, errors.New("bmaexecutor: client already started")
	}
	c.state = ConnectionStateConnecting
	c.mu.Unlock()

	token, err := c.fetchToken(ctx)
	if err != nil {
		c.setState(ConnectionStateDisconnected)
		return ExecutorRegisterResult{}, err
	}
	if err := c.connect(ctx, token); err != nil {
		c.setState(ConnectionStateDisconnected)
		return ExecutorRegisterResult{}, err
	}
	go c.heartbeatLoop()
	go c.suspendLoop()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registerResult == nil {
		return ExecutorRegisterResult{}, errors.New("bmaexecutor: registration did not complete")
	}
	return *c.registerResult, nil
}

// Stop sends executor.close, closes the connection, and fails pending calls.
func (c *Client) Stop(ctx context.Context, reason string) error {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return nil
	}
	conn := c.conn
	c.mu.Unlock()

	if conn != nil {
		payload, err := json.Marshal(rpcNotificationEnvelope{
			JSONRPC: "2.0",
			Method:  MethodExecutorClose,
			Params:  ExecutorCloseParams{Reason: reason},
		})
		if err == nil {
			writeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.write(writeCtx, payload)
			cancel()
		}
	}
	c.finish(nil, 1000, reason)
	return nil
}

// finish stops the client for good with err (nil for Stop).
func (c *Client) finish(err error, code int, reason string) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	if c.reconnectTimer != nil {
		c.reconnectTimer.Stop()
		c.reconnectTimer = nil
	}
	c.err = err
	conn := c.conn
	c.conn = nil
	c.state = ConnectionStateClosed
	c.mu.Unlock()
	if conn != nil {
		_ = conn.conn.Close(code, reason)
	}
	c.cancel()
	c.failPending(ErrClientStopped)
	close(c.done)
}

// Done is closed when the client stops for good: Stop, executor.close, a
// terminal close code (4004 replaced, 4003 unsupported protocol, ...), a
// credential rejected on reconnect, or exhausted reconnects.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err explains Done: nil after Stop or executor.close, ErrReplaced after
// 4004, ErrCredentialRejected, ErrReconnectExhausted, or the terminal close
// error.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// State returns the current connection state.
func (c *Client) State() ConnectionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// ExecutorID returns the id assigned by executor.register.
func (c *Client) ExecutorID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.executorID
}

// ConnectionID returns the current connection id.
func (c *Client) ConnectionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectionID
}

// ActiveSessions returns the sessions currently assigned to this executor.
func (c *Client) ActiveSessions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionIDsLocked()
}

// setToolHandler registers a tool handler; on a registered connection the
// changed capabilities are announced with executor.capabilities.update.
func (c *Client) setToolHandler(name string, handler toolHandler) {
	c.capabilitiesMu.Lock()
	defer c.capabilitiesMu.Unlock()
	c.mu.Lock()
	c.toolHandlers[name] = handler
	registered := c.state == ConnectionStateReady || c.state == ConnectionStateDraining
	c.mu.Unlock()
	if registered {
		params := ExecutorCapabilitiesUpdateParams{Capabilities: c.registeredCapabilities()}
		if err := Notifications.ExecutorCapabilitiesUpdate.Notify(c.rootCtx, c, params); err != nil {
			c.log(LogWarn, "executor.capabilities.update not sent; the next registration carries it", err)
		}
	}
}

// registeredCapabilities is Options.Capabilities with shell and files
// enabled when a handler of the group is registered and the option does not
// turn the group off (a ShellCapability / FilesCapability passed with
// Enabled false; MCP's RegisteredTool.enabled), so nothing unimplemented is
// advertised. computer_use is advertised only when the option asks for it and
// both computer_* tools have a handler (Core registers them for
// CoreOptions.ComputerUse; there is no public slot until the contract defines
// the tools' input members).
func (c *Client) registeredCapabilities() Capabilities {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.capabilitiesLocked()
}

func (c *Client) capabilitiesLocked() Capabilities {
	has := func(names ...string) bool {
		for _, name := range names {
			if c.toolHandlers[name] != nil {
				return true
			}
		}
		return false
	}
	capabilities := c.options.Capabilities
	shell := ShellCapability{Enabled: true}
	if capabilities.Shell != nil {
		shell = *capabilities.Shell
	}
	shell.Enabled = shell.Enabled && has(ToolNameBash)
	files := FilesCapability{Enabled: true}
	if capabilities.Files != nil {
		files = *capabilities.Files
	}
	if c.agent != nil {
		capabilities.Agent = &c.agent.capability
	}
	if p := c.permissions; p != nil {
		capabilities.ComputerUse = capabilities.ComputerUse && p.computer
		capabilities.BrowserUse = capabilities.BrowserUse && capabilities.ComputerUse
		files.Enabled = p.files
		capabilities.RemoteBrain = nil
		if p.files {
			capabilities.RemoteBrain = &RemoteBrainCapability{Enabled: true}
		}
	}
	files.Enabled = files.Enabled && has(ToolNameRead, ToolNameWrite, ToolNameEdit, ToolNameGlob, ToolNameGrep, ToolNameListFiles)
	capabilities.Shell, capabilities.Files = &shell, &files
	capabilities.ComputerUse = capabilities.ComputerUse && has(ToolNameComputerObserve) && has(ToolNameComputerAction)
	capabilities.LocalMCP = capabilities.LocalMCP && has(ToolNameLocalMcpList) && has(ToolNameLocalMcpCall)
	capabilities.ComputerWindows = capabilities.ComputerWindows && capabilities.ComputerUse
	capabilities.ComputerWindowExport = capabilities.ComputerWindowExport && supportsWindowExport(capabilities)
	capabilities.MaxControlFrameBytes = maxFrameBytes
	return capabilities
}

// UpdateDevicePermissions publishes a complete replacement on the current
// connection. Call before Start to configure the first registration. The host
// must enforce consent locally even when the platform has not received it.
func (c *Client) UpdateDevicePermissions(ctx context.Context, computer, files bool) error {
	c.capabilitiesMu.Lock()
	defer c.capabilitiesMu.Unlock()
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return ErrClientStopped
	}
	conn := c.conn
	initial := c.registerResult == nil && conn == nil && c.state != ConnectionStateConnecting
	if !initial && (conn == nil || c.state != ConnectionStateReady) {
		c.mu.Unlock()
		return ErrNotConnected
	}
	prev := c.permissions
	next := &devicePermissions{computer, files}
	c.permissions = next
	caps := c.capabilitiesLocked()
	if (files && (c.options.MachineID == "" || !caps.Files.Enabled)) || (computer && !caps.ComputerUse) {
		c.permissions = prev
		c.mu.Unlock()
		return errors.New("bmaexecutor: device permission requires a configured handler and scope")
	}
	if !initial {
		c.permissions = prev
	}
	c.mu.Unlock()
	if initial {
		return nil
	}
	payload, err := json.Marshal(rpcNotificationEnvelope{JSONRPC: "2.0", Method: MethodExecutorCapabilitiesUpdate, Params: ExecutorCapabilitiesUpdateParams{Capabilities: caps}})
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.options.RequestTimeout)
	defer cancel()
	if err = conn.write(writeCtx, payload); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != conn {
		return ErrNotConnected
	}
	c.permissions = next
	return nil
}

// OnToolCallAccept registers a check run before a tool.call is acknowledged.
// An error answers the request instead (a *RPCError keeps its code, for
// example session_not_active or capability_unavailable) and the tool does
// not run.
func (c *Client) OnToolCallAccept(accept func(ToolCallParams) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.toolCallAccept = accept
}

// afterToolResult registers a hook run after a tool call's result was
// delivered (or given up on).
func (c *Client) afterToolResult(hook func(ToolCallParams)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.afterToolResults = append(c.afterToolResults, hook)
}

// onSessionsLost registers a hook run when the client gives up its sessions
// because it stayed disconnected past the harness lease.
func (c *Client) onSessionsLost(hook func([]string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionsLost = append(c.sessionsLost, hook)
}

// OnSessionAssign registers the session.assign handler.
func (c *Client) OnSessionAssign(handler SessionAssignHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionAssignHandler = handler
}

// OnSessionStop registers the session.stop handler.
func (c *Client) OnSessionStop(handler SessionStopHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionStopHandler = handler
}

// OnDrain registers the executor.drain handler.
func (c *Client) OnDrain(handler DrainHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drainHandler = handler
}

// onRequest registers the raw handler of a harness-to-executor request;
// users register typed handlers with Requests.<Method>.Handle. RequestID(ctx)
// is the request's JSON-RPC id.
func (c *Client) onRequest(method string, handler func(context.Context, json.RawMessage) (any, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requestHandlers[method] = handler
}

// callInto sends a JSON-RPC request and decodes the result; users call
// typed methods with Calls.<Method>.Call.
func (c *Client) callInto(ctx context.Context, method string, params any, result any) error {
	raw, err := c.call(ctx, method, params)
	if err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	if len(raw) == 0 {
		raw = []byte("null")
	}
	if err := json.Unmarshal(raw, result); err != nil {
		return fmt.Errorf("bmaexecutor: decode %s result: %w", method, err)
	}
	return nil
}

// notify sends a JSON-RPC notification; users send typed notifications with
// Notifications.<Method>.Notify.
func (c *Client) notify(ctx context.Context, method string, params any) error {
	conn := c.currentConn()
	if conn == nil {
		return ErrNotConnected
	}
	payload, err := json.Marshal(rpcNotificationEnvelope{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.options.RequestTimeout)
	defer cancel()
	if err := conn.write(writeCtx, payload); err != nil {
		return fmt.Errorf("bmaexecutor: write %s: %w", method, err)
	}
	return nil
}

// ReportToolResult sends tool.result once per tool_call_id, retrying retryable
// failures (executor_busy, timeout, a disconnect) with exponential backoff
// across reconnects. A duplicate call for an accepted tool_call_id returns
// accepted without sending another frame.
func (c *Client) ReportToolResult(ctx context.Context, params ToolResultParams) (Ack, error) {
	c.mu.Lock()
	if _, ok := c.completedToolResults[params.ToolCallID]; ok {
		c.mu.Unlock()
		return Ack{Accepted: true}, nil
	}
	c.rememberToolCallLocked(c.completedToolResults, params.ToolCallID)
	c.mu.Unlock()

	var ack Ack
	err := c.callRetrying(ctx, MethodToolResult, params, &ack)
	if err != nil {
		c.mu.Lock()
		delete(c.completedToolResults, params.ToolCallID)
		c.mu.Unlock()
		return Ack{}, err
	}
	return ack, nil
}

// SessionReady reports that the executor accepted session.assign and has
// prepared the session. Call it after workspace and MCP setup complete.
func (c *Client) SessionReady(ctx context.Context, params SessionReadyParams) (Ack, error) {
	var ack Ack
	err := c.callRetrying(ctx, MethodSessionReady, params, &ack)
	return ack, err
}

// RefreshModelToken asks the platform for a fresh model credential for the
// running turn (model_token.refresh, contract 1.3.0): call it before the
// turn.start model_token expires (ModelTokenRefreshResult.ExpiresAt). A turn
// that already ended answers an *RPCError with reason turn_inactive; a
// platform that cannot mint one answers forbidden or model_token_unavailable.
// It makes one attempt; the caller owns retry and backoff.
func (c *Client) RefreshModelToken(ctx context.Context, sessionID, turnID string) (ModelTokenRefreshResult, error) {
	var result ModelTokenRefreshResult
	err := c.callInto(ctx, MethodModelTokenRefresh, ModelTokenRefreshParams{SessionID: sessionID, TurnID: turnID}, &result)
	return result, err
}

// RefreshToolsToken asks the platform for a fresh credential for the running
// turn's platform tool calls (tools_token.refresh, contract 1.4.0): call it
// before the turn.start tools_mcp_token expires
// (ToolsTokenRefreshResult.ExpiresAt). A turn that already ended, or one that
// was started again in a newer epoch, answers an *RPCError with reason
// turn_inactive or forbidden; a platform that cannot mint one answers
// tools_token_unavailable. It makes one attempt; the caller owns retry and
// backoff.
func (c *Client) RefreshToolsToken(ctx context.Context, sessionID, turnID string) (ToolsTokenRefreshResult, error) {
	var result ToolsTokenRefreshResult
	err := c.callInto(ctx, MethodToolsTokenRefresh, ToolsTokenRefreshParams{SessionID: sessionID, TurnID: turnID}, &result)
	return result, err
}

// SessionEnded reports that every process and MCP server for the session has
// stopped. The session leaves ActiveSessions after the harness accepts.
func (c *Client) SessionEnded(ctx context.Context, params SessionEndedParams) (Ack, error) {
	var result Ack
	if err := c.callRetrying(ctx, MethodSessionEnded, params, &result); err != nil {
		return Ack{}, err
	}
	c.mu.Lock()
	delete(c.sessions, params.SessionID)
	c.mu.Unlock()
	return result, nil
}

// callRetrying sends a request whose delivery is mandatory (v1.1 §8.4),
// retrying retryable failures with backoff.
func (c *Client) callRetrying(ctx context.Context, method string, params, out any) error {
	var lastErr error
	for attempt := 1; attempt <= c.options.ToolResultRetryAttempts; attempt++ {
		err := c.callInto(ctx, method, params, out)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == c.options.ToolResultRetryAttempts || !retryableToolResultError(err) {
			break
		}
		c.log(LogWarn, fmt.Sprintf("%s failed on attempt %d, retrying", method, attempt), err)
		if err := c.waitToolResultRetry(ctx, attempt); err != nil {
			lastErr = err
			break
		}
	}
	return lastErr
}

func retryableToolResultError(err error) bool {
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		if rpcErr.Data != nil && rpcErr.Data.Retryable {
			return true
		}
		switch rpcErr.Code {
		case CodeExecutorBusy, CodeTimeout:
			return true
		default:
			return false
		}
	}
	return errors.Is(err, ErrNotConnected) || errors.Is(err, context.DeadlineExceeded)
}

func (c *Client) waitToolResultRetry(ctx context.Context, attempt int) error {
	delay := c.options.ToolResultRetryBaseDelay
	for i := 1; i < attempt; i++ {
		if delay >= maxToolResultRetryDelay {
			delay = maxToolResultRetryDelay
			break
		}
		delay *= 2
	}
	if delay > maxToolResultRetryDelay {
		delay = maxToolResultRetryDelay
	}
	delay = time.Duration(float64(delay) * (0.5 + c.options.Random()*0.5))

	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.rootCtx.Done():
		return ErrClientStopped
	case <-timer.C:
		return nil
	}
}

func (c *Client) rememberToolCallLocked(set map[string]struct{}, id string) {
	if len(set) >= maxTrackedToolResults {
		for key := range set {
			delete(set, key)
			break
		}
	}
	set[id] = struct{}{}
}

// StaticToken is a TokenSource for a harness reached directly, typically a
// local harness. token may be empty when the harness has no Authenticate hook.
func StaticToken(wsURL, token string) func(context.Context) (ExecutorTokenResponse, error) {
	return func(context.Context) (ExecutorTokenResponse, error) {
		return ExecutorTokenResponse{Token: token, WSURL: wsURL}, nil
	}
}

// tokenPath is the token exchange of the executor's own resource (ADR-0023
// 1.3): an environment key goes to /v1/environments/{id}/token, a machine
// daemon token to /v1/machines/{id}/token. Without either id the token is a
// machine daemon token and goes to its legacy alias /api/v1/executors/token
// (the server derives the machine from it). /v1/executors/token is the
// environment key alias and answers a machine token 401 (ADR-0023 3.3).
func tokenPath(environmentID, machineID string) string {
	switch {
	case environmentID != "":
		return "/v1/environments/" + url.PathEscape(environmentID) + "/token"
	case machineID != "":
		return "/v1/machines/" + url.PathEscape(machineID) + "/token"
	default:
		return "/api/v1/executors/token"
	}
}

// SetConnectionTiming installs a diagnostic callback before Start. Stage names
// are fixed. Errors can contain sensitive information and must not be logged raw.
func (c *Client) SetConnectionTiming(report func(string, time.Duration, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registerResult == nil && c.conn == nil && c.state != ConnectionStateConnecting {
		c.timing = report
	}
}

func (c *Client) reportTime(stage string, start time.Time, err error) {
	if c.timing != nil {
		c.timing(stage, time.Since(start), err)
	}
}

func (c *Client) fetchToken(ctx context.Context) (result ExecutorTokenResponse, failure error) {
	start := time.Now()
	defer func() { c.reportTime("token", start, failure) }()
	if c.options.TokenSource != nil {
		token, err := c.options.TokenSource(ctx)
		if err == nil && token.WSURL == "" {
			err = errors.New("bmaexecutor: token source returned no ws_url")
		}
		return token, err
	}
	body, err := json.Marshal(ExecutorTokenRequest{
		EnvironmentID: c.options.EnvironmentID,
		Executor:      c.options.Executor,
	})
	if err != nil {
		return ExecutorTokenResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.options.BaseURL+tokenPath(c.options.EnvironmentID, c.options.MachineID), bytes.NewReader(body))
	if err != nil {
		return ExecutorTokenResponse{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.options.EnvironmentKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return ExecutorTokenResponse{}, fmt.Errorf("bmaexecutor: token request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		err := fmt.Errorf("bmaexecutor: token request failed: %s: %s", response.Status, strings.TrimSpace(string(detail)))
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			err = fmt.Errorf("%w: %w", ErrCredentialRejected, err)
		}
		return ExecutorTokenResponse{}, err
	}
	var token ExecutorTokenResponse
	if err := json.NewDecoder(response.Body).Decode(&token); err != nil {
		return ExecutorTokenResponse{}, fmt.Errorf("bmaexecutor: decode token response: %w", err)
	}
	if token.Token == "" || token.WSURL == "" {
		return ExecutorTokenResponse{}, errors.New("bmaexecutor: token response is missing token or ws_url")
	}
	return token, nil
}

func (c *Client) connect(ctx context.Context, token ExecutorTokenResponse) error {
	if c.options.WSURL != "" {
		token.WSURL = c.options.WSURL
	}
	c.setState(ConnectionStateConnecting)
	start := time.Now()
	transport, err := c.options.Dial(ctx, token, c.options.Protocol, ChannelTarget{Channel: ChannelControl})
	c.reportTime("websocket", start, err)
	if err != nil {
		return err
	}
	conn := &connection{conn: transport}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		_ = transport.Close(1000, "stopped")
		return ErrClientStopped
	}
	c.conn = conn
	c.token = token
	c.mu.Unlock()
	go c.readLoop(conn)

	params := ExecutorRegisterParams{
		Protocol:      c.options.Protocol,
		EnvironmentID: c.options.EnvironmentID,
		Executor:      c.options.Executor,
		Capabilities:  c.registeredCapabilities(),
		Resume:        c.resumeState(),
	}
	var result ExecutorRegisterResult
	start = time.Now()
	err = c.callInto(ctx, MethodExecutorRegister, params, &result)
	c.reportTime("register", start, err)
	if err != nil {
		c.dropConnection(conn)
		return err
	}
	if c.options.Protocol == ProtocolV11 && result.Protocol != ProtocolV11 {
		c.dropConnection(conn)
		return fmt.Errorf("bmaexecutor: register result protocol %q, need %s", result.Protocol, ProtocolV11)
	}
	c.mu.Lock()
	interval := time.Duration(result.HeartbeatIntervalMS) * time.Millisecond
	if interval <= 0 {
		interval = c.options.HeartbeatInterval
	}
	c.registerResult = &result
	c.connectionID = result.ConnectionID
	c.executorID = result.ExecutorID
	c.heartbeatInterval = interval
	if result.LeaseTTLMS > 0 {
		c.leaseTTL = time.Duration(result.LeaseTTLMS) * time.Millisecond
	}
	// A connection already lost (the read loop handled its close before this
	// registration returned) is not ready, and its reconnect is already
	// counted: resetting the budget here would grant an extra attempt.
	if c.conn == conn {
		c.disconnectedAt = time.Time{}
		c.state = ConnectionStateReady
		c.reconnectAttempts = 0
		c.resumedAt = time.Time{}
		c.pathExpedited = false
		time.AfterFunc(interval, func() { c.markStable(conn) })
	}
	close(c.registered)
	c.registered = make(chan struct{})
	c.mu.Unlock()
	c.log(LogInfo, "executor registered as "+result.ExecutorID, nil)
	go c.refreshTokenLoop(conn, token)
	return nil
}

// markStable records that conn stayed registered for one heartbeat
// interval: the platform did not refuse its runtime, so it is ready.
func (c *Client) markStable(conn *connection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped || c.conn != conn {
		return
	}
	c.stableConn = conn
	c.refusedStreak = 0
	close(c.stable)
	c.stable = make(chan struct{})
}

// WaitReady blocks until the executor is registered and the registration
// stayed open for one heartbeat interval. State() is ready as soon as
// executor.register returns, but a machine-scoped executor that declared
// neither the process nor the agent capability is closed with 4002 right
// after that, so only WaitReady separates a usable executor from a
// registration that is about to be refused. It returns the error of a client
// that ended (Err, or ErrClientStopped after Stop) and ctx.Err() on timeout.
func (c *Client) WaitReady(ctx context.Context) error {
	for {
		c.mu.Lock()
		if c.stopped {
			err := c.err
			c.mu.Unlock()
			if err == nil {
				err = ErrClientStopped
			}
			return err
		}
		if c.conn != nil && c.stableConn == c.conn {
			c.mu.Unlock()
			return nil
		}
		stable := c.stable
		c.mu.Unlock()
		select {
		case <-stable:
		case <-c.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// refusedRegistration reports whether err is the platform refusing the
// registration: the close 4002 "runtime registration refused", or an
// executor.register error for the executor's capabilities or params.
func refusedRegistration(err error) bool {
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == CodeCapabilityUnavailable || rpcErr.Code == CodeInvalidParams
	}
	var closeErr *CloseError
	return errors.As(err, &closeErr) && closeErr.Code == 4002 &&
		strings.Contains(strings.ToLower(closeErr.Reason), "registration refused")
}

// countRefusedRegistration records one refusal and ends the client with
// ErrRegistrationRefused at maxRefusedRegistrations in a row.
func (c *Client) countRefusedRegistration(cause error) bool {
	c.mu.Lock()
	c.refusedStreak++
	streak := c.refusedStreak
	c.mu.Unlock()
	if streak < maxRefusedRegistrations {
		return false
	}
	err := fmt.Errorf("%w: %d registrations in a row (a machine-scoped executor must declare the process or agent capability): %w",
		ErrRegistrationRefused, streak, cause)
	c.log(LogError, "executor registration refused; not reconnecting", err)
	c.finish(err, 1000, "registration refused")
	return true
}

// refreshTokenLoop keeps conn open across token lifetimes: at 70% of the
// current token's lifetime it fetches a new token and sends it with
// executor.token.refresh. It ends with the connection, or when the harness
// does not serve the method; the harness then closes with 4001 at expiry and
// the client reconnects as before. A token without expires_in (StaticToken)
// is never refreshed.
func (c *Client) refreshTokenLoop(conn *connection, token ExecutorTokenResponse) {
	if token.ExpiresIn <= 0 {
		return
	}
	expiry := time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	wait := time.Duration(float64(time.Duration(token.ExpiresIn)*time.Second) * tokenRefreshAt)
	for {
		timer := time.NewTimer(wait)
		select {
		case <-c.rootCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if c.currentConn() != conn {
			return
		}
		fresh, err := c.fetchToken(c.rootCtx)
		if err == nil {
			var result ExecutorTokenRefreshResult
			err = c.callInto(c.rootCtx, MethodExecutorTokenRefresh, ExecutorTokenRefreshParams{Token: fresh.Token}, &result)
			if err == nil {
				c.mu.Lock()
				if c.conn == conn {
					c.token.Token = fresh.Token
					c.token.ExpiresIn = fresh.ExpiresIn
				}
				c.mu.Unlock()
				lifetime := time.Duration(fresh.ExpiresIn) * time.Second
				if fresh.ExpiresIn <= 0 {
					return
				}
				expiry = time.Now().Add(lifetime)
				wait = time.Duration(float64(lifetime) * tokenRefreshAt)
				continue
			}
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) && (rpcErr.Code == -32601 || rpcErr.Code == -32012) {
				c.log(LogInfo, "harness does not refresh executor tokens; reconnecting at expiry", nil)
				return
			}
		}
		// Retry halfway to the expiry; give up when too little is left and let
		// the 4001 reconnect take over.
		remaining := time.Until(expiry)
		c.log(LogWarn, "executor token refresh failed", err)
		if remaining < 2*time.Second {
			return
		}
		wait = remaining / 2
	}
}

func (c *Client) resumeState() *ExecutorResume {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.executorID == "" && c.connectionID == "" && len(c.sessions) == 0 {
		return nil
	}
	return &ExecutorResume{
		ExecutorID: c.executorID, LastConnectionID: c.connectionID, ActiveSessions: c.sessionIDsLocked(),
	}
}

func (c *Client) sessionIDsLocked() []string {
	ids := make([]string, 0, len(c.sessions))
	for id := range c.sessions {
		ids = append(ids, id)
	}
	return ids
}

func (c *Client) currentConn() *connection {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	id := fmt.Sprintf("req_%d", atomic.AddUint64(&c.nextID, 1))
	pending := make(chan rpcOutcome, 1)
	c.pending[id] = pending
	c.mu.Unlock()

	payload, err := json.Marshal(rpcRequestEnvelope{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		c.removePending(id)
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, c.options.RequestTimeout)
	defer cancel()
	if err := conn.write(callCtx, payload); err != nil {
		c.removePending(id)
		return nil, fmt.Errorf("bmaexecutor: write %s: %w: %w", method, ErrNotConnected, err)
	}
	select {
	case outcome := <-pending:
		return outcome.result, outcome.err
	case <-callCtx.Done():
		c.removePending(id)
		return nil, fmt.Errorf("bmaexecutor: %s: %w", method, callCtx.Err())
	case <-c.rootCtx.Done():
		c.removePending(id)
		return nil, ErrClientStopped
	}
}

func (c *Client) removePending(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) readLoop(conn *connection) {
	for {
		data, err := conn.conn.Read(c.rootCtx)
		if err != nil {
			c.disconnected(conn, err)
			return
		}
		c.handleFrame(conn, data)
	}
}

func (c *Client) handleFrame(conn *connection, data []byte) {
	var message rpcInbound
	if err := json.Unmarshal(data, &message); err != nil {
		c.log(LogError, "invalid JSON-RPC frame", err)
		return
	}
	switch {
	case message.Method != "" && message.ID != nil:
		go c.dispatchRequest(conn, *message.ID, message.Method, message.Params)
	case message.Method != "":
		c.dispatchNotification(message.Method, message.Params)
	case message.ID != nil:
		c.settle(*message.ID, message)
	default:
		c.log(LogError, "JSON-RPC frame is neither request nor response", nil)
	}
}

func (c *Client) settle(id string, message rpcInbound) {
	c.mu.Lock()
	pending, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	if message.Error != nil {
		pending <- rpcOutcome{err: &RPCError{Code: message.Error.Code, Message: message.Error.Message, Data: message.Error.Data}}
		return
	}
	pending <- rpcOutcome{result: message.Result}
}

// quiesceExempt are the requests a quiesced executor still answers: they
// start no work, and refusing them would leave work running or a session
// the harness believes stopped.
var quiesceExempt = map[string]bool{
	MethodToolCancel:    true,
	MethodSessionStop:   true,
	MethodExecutorDrain: true,
}

// enterWork counts a harness request as work. It refuses (false) while
// quiesced, except for quiesceExempt methods.
func (c *Client) enterWork(method string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.quiesced && !quiesceExempt[method] {
		c.quiesceRefused++
		return false
	}
	c.work++
	c.lastWork = time.Now()
	return true
}

// holdWork extends an already admitted request past its reply. Acquire
// the hold before the request returns, so Quiesce cannot slip in between.
func (c *Client) holdWork() {
	c.mu.Lock()
	c.work++
	c.lastWork = time.Now()
	c.mu.Unlock()
}

func (c *Client) leaveWork() {
	c.mu.Lock()
	c.work--
	c.lastWork = time.Now()
	c.mu.Unlock()
}

// Quiesce stops taking new work from the harness if none is in progress,
// atomically: it reports false, and changes nothing, while a request is
// being answered, a tool or process result is pending, or an agent session
// is still running a turn or delivering events. Once quiesced, a request that
// would start work (tool.call, process.*, turn.start, session.assign, a
// capability method) is answered executor_busy (-32009) before any ack, so
// the harness knows it did not run and may send it again; tool.cancel,
// session.stop and executor.drain are still served.
//
// An executor that ends its connection on its own (to register changed
// capabilities) quiesces first, so the connection never ends under work it
// accepted. Resume undoes it; QuiesceRefused tells whether the harness tried
// to send work meanwhile. A new Client starts unquiesced.
func (c *Client) Quiesce() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.work != 0 {
		return false
	}
	c.quiesced, c.quiesceRefused = true, 0
	return true
}

// Resume takes work again after Quiesce.
func (c *Client) Resume() {
	c.mu.Lock()
	c.quiesced = false
	c.mu.Unlock()
}

// QuiesceRefused is the number of requests refused since the last Quiesce.
func (c *Client) QuiesceRefused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.quiesceRefused
}

// Activity counts harness requests being answered, tool calls with an
// outstanding result, processes through their final reads (at most one
// minute after exit), and agent sessions running a turn or delivering events.
// last records activity, not expiry of an unread process (zero before any).
func (c *Client) Activity() (work int, last time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.work, c.lastWork
}

func (c *Client) dispatchRequest(conn *connection, id string, method string, params json.RawMessage) {
	if !c.enterWork(method) {
		c.respondHandlerError(conn, id, &RPCError{Code: CodeExecutorBusy, Message: "executor_reconnecting"})
		return
	}
	defer c.leaveWork()
	switch method {
	case MethodToolCall:
		var call ToolCallParams
		if err := json.Unmarshal(params, &call); err != nil {
			c.respondError(conn, id, CodeInvalidParams, "invalid tool.call params")
			return
		}
		c.mu.Lock()
		accept := c.toolCallAccept
		_, handled := c.toolHandlers[call.Tool]
		c.mu.Unlock()
		if accept == nil && !handled {
			// As Core: a tool without a handler is refused before the ack.
			c.respondHandlerError(conn, id, &RPCError{Code: CodeCapabilityUnavailable, Message: "capability_unavailable",
				Data: &JSONRPCErrorData{Capability: "tool:" + call.Tool}})
			return
		}
		if accept != nil {
			if err := accept(call); err != nil {
				c.respondHandlerError(conn, id, err)
				return
			}
		}
		callCtx, started := c.beginToolCall(call)
		if started {
			// The call stays work until its result is reported, past
			// this request's answer.
			c.holdWork()
		}
		c.respondResult(conn, id, Ack{Accepted: true})
		if started {
			go func() {
				defer c.leaveWork()
				c.runToolCall(callCtx, call)
			}()
			return
		}
		c.log(LogDebug, "duplicate tool.call for "+call.ToolCallID+" ignored", nil)
	case MethodToolCancel:
		var cancel ToolCancelParams
		if err := json.Unmarshal(params, &cancel); err != nil {
			c.respondError(conn, id, CodeInvalidParams, "invalid tool.cancel params")
			return
		}
		c.respondResult(conn, id, c.cancelToolCall(cancel))
	case MethodSessionAssign:
		var assign SessionAssignParams
		if err := json.Unmarshal(params, &assign); err != nil {
			c.respondError(conn, id, CodeInvalidParams, "invalid session.assign params")
			return
		}
		result, err := c.assignSession(assign)
		if err != nil {
			c.respondHandlerError(conn, id, err)
			return
		}
		c.respondResult(conn, id, result)
	case MethodSessionStop:
		var stop SessionStopParams
		if err := json.Unmarshal(params, &stop); err != nil {
			c.respondError(conn, id, CodeInvalidParams, "invalid session.stop params")
			return
		}
		result, err := c.stopSession(stop)
		if err != nil {
			c.respondHandlerError(conn, id, err)
			return
		}
		c.respondResult(conn, id, result)
	case MethodExecutorDrain:
		var drain ExecutorDrainParams
		if err := json.Unmarshal(params, &drain); err != nil {
			c.respondError(conn, id, CodeInvalidParams, "invalid executor.drain params")
			return
		}
		result, err := c.drain(drain)
		if err != nil {
			c.respondError(conn, id, CodeInternalError, err.Error())
			return
		}
		c.respondResult(conn, id, result)
	default:
		c.mu.Lock()
		handler, ok := c.requestHandlers[method]
		c.mu.Unlock()
		if !ok {
			c.respondHandlerError(conn, id, unregisteredMethodError(method))
			return
		}
		result, err := handler(context.WithValue(c.rootCtx, requestIDKey{}, id), params)
		if err != nil {
			c.respondHandlerError(conn, id, err)
			return
		}
		c.respondResult(conn, id, result)
	}
}

// unregisteredMethodError answers a request no handler serves: a contract
// method behind a capability this executor did not register is
// capability_unavailable naming that capability; anything else is
// method_not_found.
func unregisteredMethodError(method string) *RPCError {
	spec, ok := Methods[method]
	if !ok || spec.Capability == "" || spec.Direction == DirectionExecutorToHarness {
		return &RPCError{Code: CodeMethodNotFound, Message: "unknown method " + method}
	}
	return &RPCError{Code: CodeCapabilityUnavailable, Message: "capability_unavailable",
		Data: &JSONRPCErrorData{Capability: spec.Capability}}
}

// dispatchNotification handles executor.close, the only harness-to-executor
// notification of the contract.
func (c *Client) dispatchNotification(method string, params json.RawMessage) {
	if method == MethodExecutorClose {
		c.finish(nil, 1000, "executor.close")
	}
}

func (c *Client) assignSession(params SessionAssignParams) (SessionAssignResult, error) {
	c.mu.Lock()
	draining := c.state == ConnectionStateDraining
	handler := c.sessionAssignHandler
	c.mu.Unlock()
	if draining {
		return SessionAssignResult{Accepted: false, SessionID: params.SessionID}, nil
	}
	result := SessionAssignResult{Accepted: true, SessionID: params.SessionID}
	if handler != nil {
		var err error
		result, err = handler(c.rootCtx, params)
		if err != nil {
			return SessionAssignResult{}, err
		}
	}
	if result.Accepted {
		c.mu.Lock()
		c.sessions[params.SessionID] = struct{}{}
		c.mu.Unlock()
	}
	return result, nil
}

func (c *Client) stopSession(params SessionStopParams) (SessionStopResult, error) {
	c.mu.Lock()
	handler := c.sessionStopHandler
	c.mu.Unlock()
	result := SessionStopResult{Stopped: true}
	if handler != nil {
		var err error
		result, err = handler(c.rootCtx, params)
		if err != nil {
			return SessionStopResult{}, err
		}
	}
	c.mu.Lock()
	delete(c.sessions, params.SessionID)
	c.mu.Unlock()
	return result, nil
}

func (c *Client) drain(params ExecutorDrainParams) (ExecutorDrainResult, error) {
	c.mu.Lock()
	c.state = ConnectionStateDraining
	handler := c.drainHandler
	c.mu.Unlock()
	if handler != nil {
		return handler(c.rootCtx, params)
	}
	return ExecutorDrainResult{Accepted: true, ActiveSessions: c.ActiveSessions()}, nil
}

// beginToolCall registers an inbound tool.call exactly once. It returns false
// for a duplicate tool_call_id, which the harness may resend after reconnect.
func (c *Client) beginToolCall(params ToolCallParams) (context.Context, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.seenToolCalls[params.ToolCallID]; ok {
		return nil, false
	}
	if _, ok := c.runningToolCalls[params.ToolCallID]; ok {
		return nil, false
	}
	c.rememberToolCallLocked(c.seenToolCalls, params.ToolCallID)

	var (
		callCtx context.Context
		cancel  context.CancelFunc
	)
	if params.DeadlineMS > 0 {
		callCtx, cancel = context.WithTimeout(c.rootCtx, time.Duration(params.DeadlineMS)*time.Millisecond)
	} else {
		callCtx, cancel = context.WithCancel(c.rootCtx)
	}
	c.runningToolCalls[params.ToolCallID] = &runningToolCall{cancel: cancel}
	return callCtx, true
}

// cancelToolCall aborts a running tool.call. The handler observes cancellation
// through its context and the client reports outcome=canceled.
func (c *Client) cancelToolCall(params ToolCancelParams) ToolCancelResult {
	c.mu.Lock()
	running, ok := c.runningToolCalls[params.ToolCallID]
	if ok {
		running.canceled = true
		running.reason = params.Reason
	}
	c.mu.Unlock()
	if !ok {
		return ToolCancelResult{Canceled: false}
	}
	running.cancel()
	c.log(LogInfo, "canceled tool.call "+params.ToolCallID, nil)
	return ToolCancelResult{Canceled: true}
}

func (c *Client) runToolCall(ctx context.Context, params ToolCallParams) {
	c.mu.Lock()
	handler := c.toolHandlers[params.Tool]
	c.mu.Unlock()

	var result ToolResultParams
	if handler == nil { // Core's OnToolCallAccept admitted a tool it serves differently
		result = failedToolResult(params, "no handler registered for tool "+params.Tool)
	} else {
		var err error
		result, err = handler(ctx, params, func(message string) {
			if err := c.notify(c.rootCtx, MethodToolProgress, ToolProgressParams{SessionID: params.SessionID, ToolCallID: params.ToolCallID, Message: message}); err != nil {
				c.log(LogDebug, "tool.progress not sent", err)
			}
		})
		if err != nil {
			result = failedToolResult(params, err.Error())
		}
	}

	c.mu.Lock()
	running := c.runningToolCalls[params.ToolCallID]
	canceled := running != nil && running.canceled
	reason := ""
	if running != nil {
		reason = running.reason
	}
	delete(c.runningToolCalls, params.ToolCallID)
	hooks := slices.Clone(c.afterToolResults)
	c.mu.Unlock()

	if canceled {
		result = canceledToolResult(params, reason)
	}
	// The result must identify the call the harness dispatched, whatever the
	// handler put in the struct.
	result.ToolCallID = params.ToolCallID
	result.SessionID = params.SessionID

	if _, err := c.ReportToolResult(c.rootCtx, result); err != nil {
		c.log(LogError, "failed to report tool result for "+params.ToolCallID, err)
		if c.options.OnToolResultLost != nil {
			c.options.OnToolResultLost(result, err)
		}
	}
	for _, hook := range hooks {
		hook(params)
	}
}

func failedToolResult(params ToolCallParams, message string) ToolResultParams {
	return ToolResultParams{
		SessionID:  params.SessionID,
		ToolCallID: params.ToolCallID,
		Outcome:    ToolOutcomeFailed,
		IsError:    true,
		Content:    []ContentBlock{{Type: ContentBlockTypeText, Text: message}},
	}
}

func canceledToolResult(params ToolCallParams, reason string) ToolResultParams {
	text := "canceled"
	if reason != "" {
		text += ": " + reason
	}
	return ToolResultParams{
		SessionID:  params.SessionID,
		ToolCallID: params.ToolCallID,
		Outcome:    ToolOutcomeCanceled,
		Content:    []ContentBlock{{Type: ContentBlockTypeText, Text: text}},
	}
}

func (c *Client) respondResult(conn *connection, id string, result any) {
	payload, err := json.Marshal(rpcSuccessEnvelope{JSONRPC: "2.0", ID: id, Result: result})
	if err != nil {
		c.log(LogError, "marshal JSON-RPC result", err)
		return
	}
	ctx, cancel := context.WithTimeout(c.rootCtx, 5*time.Second)
	defer cancel()
	if err := conn.write(ctx, payload); err != nil {
		c.log(LogWarn, "write JSON-RPC result", err)
	}
}

// respondHandlerError answers with the handler's *RPCError code and data (for
// example executor_busy for a full executor), or internal_error otherwise.
func (c *Client) respondHandlerError(conn *connection, id string, err error) {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		c.respondError(conn, id, CodeInternalError, err.Error())
		return
	}
	payload, marshalErr := json.Marshal(rpcErrorEnvelope{
		JSONRPC: "2.0", ID: id, Error: JSONRPCError{Code: rpcErr.Code, Message: rpcErr.Message, Data: rpcErr.Data},
	})
	if marshalErr != nil {
		c.log(LogError, "marshal JSON-RPC error", marshalErr)
		return
	}
	ctx, cancel := context.WithTimeout(c.rootCtx, 5*time.Second)
	defer cancel()
	if err := conn.write(ctx, payload); err != nil {
		c.log(LogWarn, "write JSON-RPC error", err)
	}
}

func (c *Client) respondError(conn *connection, id string, code int, message string) {
	payload, err := json.Marshal(rpcErrorEnvelope{
		JSONRPC: "2.0",
		ID:      id,
		Error:   JSONRPCError{Code: code, Message: message},
	})
	if err != nil {
		c.log(LogError, "marshal JSON-RPC error", err)
		return
	}
	ctx, cancel := context.WithTimeout(c.rootCtx, 5*time.Second)
	defer cancel()
	if err := conn.write(ctx, payload); err != nil {
		c.log(LogWarn, "write JSON-RPC error", err)
	}
}

func (c *Client) heartbeatLoop() {
	for {
		c.mu.Lock()
		interval := c.heartbeatInterval
		c.mu.Unlock()
		timer := time.NewTimer(interval)
		select {
		case <-c.rootCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		c.heartbeat()
	}
}

func (c *Client) heartbeat() {
	c.mu.Lock()
	state := c.state
	c.mu.Unlock()
	if state != ConnectionStateReady && state != ConnectionStateDraining {
		return
	}
	params := ExecutorHeartbeatParams{ConnectionID: c.ConnectionID(), ActiveSessions: c.ActiveSessions(),
		SentAtMS: time.Now().UnixMilli()}
	if c.options.HeartbeatLoad != nil {
		params.Load = c.options.HeartbeatLoad()
	}
	if c.options.HeartbeatSessionFiles != nil {
		params.SessionFiles = c.options.HeartbeatSessionFiles()
	}
	conn := c.currentConn()
	var result ExecutorHeartbeatResult
	if err := c.callInto(c.rootCtx, MethodExecutorHeartbeat, params, &result); err != nil {
		c.log(LogWarn, "executor heartbeat failed", err)
		if errors.Is(err, context.DeadlineExceeded) && conn != nil {
			// No answer within RequestTimeout: the connection is dead (a
			// half-open TCP connection after a network cut). Close it so the
			// read loop ends and the client reconnects, as gRPC keepalive
			// closes a transport whose ping times out.
			c.log(LogWarn, "executor heartbeat timed out; closing the connection to reconnect", nil)
			_ = conn.conn.Close(1001, "heartbeat timeout")
		}
		return
	}
	if result.Drain {
		c.mu.Lock()
		if c.state == ConnectionStateReady {
			c.state = ConnectionStateDraining
		}
		c.mu.Unlock()
	}
}

func (c *Client) disconnected(conn *connection, err error) {
	c.mu.Lock()
	if c.conn != conn {
		c.mu.Unlock()
		return
	}
	c.conn = nil
	pending := c.pending
	c.pending = make(map[string]chan rpcOutcome)
	stopped := c.stopped
	stable := c.stableConn == conn
	if c.disconnectedAt.IsZero() {
		c.disconnectedAt = time.Now()
	}
	c.mu.Unlock()
	for _, channel := range pending {
		channel <- rpcOutcome{err: ErrNotConnected}
	}
	if stopped {
		return
	}
	c.setState(ConnectionStateDisconnected)
	if c.finishOnTerminalClose(err) {
		return
	}
	if !stable && refusedRegistration(err) {
		if c.countRefusedRegistration(err) {
			return
		}
	} else {
		c.mu.Lock()
		c.refusedStreak = 0
		c.mu.Unlock()
	}
	c.log(LogWarn, "executor connection lost", err)
	c.scheduleReconnect(err)
}

// finishOnTerminalClose stops the client for good when err carries a
// terminal close code, whether it ended a registered connection or a
// re-registration.
func (c *Client) finishOnTerminalClose(err error) bool {
	switch code := CloseCode(err); {
	case code == 4004:
		c.finish(ErrReplaced, 1000, "replaced")
	case terminalCloseCode(code):
		c.finish(err, 1000, "terminal close")
	default:
		return false
	}
	return true
}

// scheduleReconnect retries after cause, the failure that ended the last
// connection or reconnect attempt.
func (c *Client) scheduleReconnect(cause error) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	// The read loop can report a lost registration while the same dial
	// is still unwinding. Its completion owns the next timer in that case.
	if c.cancelAttempt != nil {
		c.retryAfterAttempt = cause
		c.mu.Unlock()
		return
	}
	if c.reconnectTimer != nil || c.conn != nil {
		c.mu.Unlock()
		return
	}
	if c.options.MaxReconnectAttempts > 0 && c.reconnectAttempts >= c.options.MaxReconnectAttempts {
		c.mu.Unlock()
		err := fmt.Errorf("%w: %w", ErrReconnectExhausted, cause)
		c.log(LogError, "executor reconnect attempts exhausted", err)
		c.finish(err, 1000, "reconnect exhausted")
		return
	}
	attempt := c.reconnectAttempts
	var lost []string
	var hooks []func([]string)
	// v1.1 §3.9: once the harness lease has certainly expired the sessions
	// and their processes are gone on the harness side; stop them here too.
	if !c.disconnectedAt.IsZero() && time.Since(c.disconnectedAt) > c.leaseTTL && len(c.sessions) > 0 {
		lost = c.sessionIDsLocked()
		c.sessions = make(map[string]struct{})
		hooks = append(hooks, c.sessionsLost...)
	}
	c.mu.Unlock()
	if len(lost) > 0 {
		for _, hook := range hooks {
			hook(lost)
		}
	}

	delay := c.reconnectDelay(attempt)
	offline := c.networkAvailable != nil && !c.networkAvailable()
	c.mu.Lock()
	if c.stopped || c.reconnectTimer != nil || c.conn != nil || c.cancelAttempt != nil {
		c.mu.Unlock()
		return
	}
	c.reconnectAttempts++
	c.networkDown = offline
	if c.reconnectNow {
		c.reconnectNow, delay = false, c.resumeWait(c.resumeFallback)
	}
	if offline {
		delay = resumeWindow
	}
	c.reconnectTimer = time.AfterFunc(delay, c.reconnect)
	c.mu.Unlock()
	c.log(LogInfo, fmt.Sprintf("reconnecting executor channel in %s", delay), nil)
}

// suspendLoop notices that the host was suspended and resumed. Nothing else
// tells the client: a connection that died while the host was suspended
// looks open until a heartbeat times out, and a reconnect backoff (on the
// monotonic clock, which stood still) still has its whole remainder to run.
func (c *Client) suspendLoop() {
	ticker := time.NewTicker(suspendCheckInterval)
	defer ticker.Stop()
	lastWall, lastMono := c.wallNow(), time.Now()
	for {
		select {
		case <-c.rootCtx.Done():
			return
		case <-ticker.C:
		}
		wall, mono := c.wallNow(), time.Now()
		if suspended := wall.Sub(lastWall) - mono.Sub(lastMono); suspended >= minSuspend {
			c.resumed(suspended)
		} else if c.networkAvailable != nil {
			c.checkNetwork(false)
		}
		lastWall, lastMono = wall, mono
	}
}

// SetNetworkProbe supplies an optional local connectivity hint before Start.
// Return true if uncertain. A false result delays retries, never the initial Start.
func (c *Client) SetNetworkProbe(probe func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registerResult == nil && c.conn == nil && c.state != ConnectionStateConnecting {
		c.networkAvailable = probe
	}
}

// SetResumeNetworkWait lets a host with a native network monitor wait for
// routing to settle after sleep. An available path update can shorten the
// fallback to the minimum. Both durations run from resume, before dialing.
// Configure before Start. The default is to dial immediately.
func (c *Client) SetResumeNetworkWait(minimum, fallback time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registerResult == nil && c.conn == nil && c.state != ConnectionStateConnecting && minimum >= 0 && fallback >= minimum {
		c.resumeMinimum, c.resumeFallback = minimum, fallback
	}
}

// Caller holds c.mu. Late path updates must not add another wait.
func (c *Client) resumeWait(wait time.Duration) time.Duration {
	if wait == 0 || c.resumedAt.IsZero() {
		return 0
	}
	return max(0, wait-time.Since(c.resumedAt))
}

// NotifyNetworkChange rechecks a native path change during backoff. It never
// interrupts a live connection or starts a parallel dial.
func (c *Client) NotifyNetworkChange() { c.checkNetwork(true) }

// Moving the existing timer avoids parallel dials.
func (c *Client) checkNetwork(changed bool) {
	c.mu.Lock()
	timer, probe := c.reconnectTimer, c.networkAvailable
	c.mu.Unlock()
	if timer == nil || probe == nil {
		return
	}
	down := !probe()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped || c.reconnectTimer != timer {
		return
	}
	// A tunnel can stay satisfied as the underlying route recovers. Honor
	// one such update per resume, without refilling the retry budget.
	if down == c.networkDown && (!changed || down || c.pathExpedited || c.resumedAt.IsZero() || time.Since(c.resumedAt) >= resumeWindow) {
		return
	}
	c.networkDown = down
	if timer.Stop() {
		if down {
			timer.Reset(resumeWindow)
		} else {
			c.pathExpedited = true
			timer.Reset(c.resumeWait(c.resumeMinimum))
		}
	}
}

// resumed schedules recovery after a suspend: the registered connection is
// dropped as dead (the platform has long since stopped hearing from it) and
// the reconnect starts without a backoff. A reconnect attempt the host was
// suspended with is ended too: it waits on a connection that is dead.
func (c *Client) resumed(suspended time.Duration) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	// A second maintenance wake must not reset the failure budget.
	first := c.resumedAt.IsZero() || c.reconnectAttempts == 0
	if first {
		c.resumedAt = time.Now()
	}
	conn, state, timer, cancelAttempt := c.conn, c.state, c.reconnectTimer, c.cancelAttempt
	registered := conn != nil && (state == ConnectionStateReady || state == ConnectionStateDraining)
	c.reconnectNow = registered || (first && cancelAttempt != nil)
	expedite := first && !c.networkDown
	c.mu.Unlock()
	if c.options.OnHostResumed != nil {
		c.options.OnHostResumed()
	}
	c.log(LogInfo, fmt.Sprintf("host resumed after about %s suspended; checking connection", suspended.Round(time.Second)), nil)
	switch {
	case registered:
		// Close can wait seconds for the close handshake of a dead
		// connection; the connection counts as lost right away.
		go func() { _ = conn.conn.Close(1001, "host resumed from suspend") }()
		c.disconnected(conn, errResumedFromSuspend)
	case cancelAttempt != nil:
		cancelAttempt()
	case conn == nil && timer != nil && expedite:
		c.mu.Lock()
		if timer == c.reconnectTimer && timer.Stop() {
			timer.Reset(c.resumeWait(c.resumeFallback))
		}
		c.mu.Unlock()
	}
}

// reconnectDelay is the exponential backoff for attempt, capped at
// ReconnectMaxDelay. Positive jitter after a resume preserves the minimum
// spacing, even when a failed dial returns immediately.
func (c *Client) reconnectDelay(attempt int) time.Duration {
	shift := attempt
	if shift > 6 {
		shift = 6
	}
	delay := float64(c.options.ReconnectBaseDelay) * float64(int(1)<<shift)
	if delay > float64(c.options.ReconnectMaxDelay) {
		delay = float64(c.options.ReconnectMaxDelay)
	}
	if c.justResumed() {
		base := 500 * time.Millisecond << max(0, shift-1)
		return min(time.Duration(float64(base)*(1+c.options.Random()*0.2)), resumeRetryMax, c.options.ReconnectMaxDelay)
	}
	return time.Duration(delay * (0.5 + c.options.Random()*0.5))
}

// justResumed reports whether the host resumed within resumeWindow.
func (c *Client) justResumed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.resumedAt.IsZero() && time.Since(c.resumedAt) < resumeWindow
}

func (c *Client) reconnect() {
	attemptCtx, cancelAttempt := context.WithCancel(c.rootCtx)
	defer cancelAttempt()
	if c.justResumed() {
		bounded, cancel := context.WithTimeout(attemptCtx, resumeAttemptTimeout)
		defer cancel()
		attemptCtx = bounded
	}
	c.mu.Lock()
	c.reconnectTimer = nil
	stopped := c.stopped || c.conn != nil || c.cancelAttempt != nil
	if !stopped {
		c.cancelAttempt = cancelAttempt
	}
	c.mu.Unlock()
	if stopped {
		return
	}
	err := c.attemptReconnect(attemptCtx)
	c.mu.Lock()
	c.cancelAttempt = nil
	if err == nil {
		err = c.retryAfterAttempt
	}
	c.retryAfterAttempt = nil
	c.mu.Unlock()
	if err != nil {
		c.scheduleReconnect(err)
	}
}

// attemptReconnect makes one attempt. It answers the failure to retry after,
// or nil when the client registered or ended.
func (c *Client) attemptReconnect(ctx context.Context) error {
	// Each attempt dials afresh: after a network cut the pooled connection
	// (HTTP/2 multiplexes every request on one) is dead, and a timed-out
	// request does not close it.
	c.httpClient.CloseIdleConnections()
	// Bounded: after a network cut the request can land on a dead pooled
	// connection and, with http.DefaultClient (no timeout), never return.
	tokenCtx, cancel := context.WithTimeout(ctx, c.options.RequestTimeout)
	token, err := c.fetchToken(tokenCtx)
	cancel()
	if errors.Is(err, ErrCredentialRejected) {
		// Retrying cannot help a revoked or invalid credential (GitHub
		// Actions runner and Buildkite agent stop on 401/403 too).
		c.log(LogError, "executor credential rejected; not reconnecting", err)
		c.finish(err, 1000, "credential rejected")
		return nil
	}
	if err != nil {
		c.log(LogWarn, "executor reconnect token request failed", err)
		return err
	}
	if err := c.connect(ctx, token); err != nil {
		if c.finishOnTerminalClose(err) {
			return nil
		}
		if refusedRegistration(err) && c.countRefusedRegistration(err) {
			return nil
		}
		c.log(LogWarn, "executor reconnect failed", err)
		return err
	}
	return nil
}

func (c *Client) dropConnection(conn *connection) {
	c.mu.Lock()
	if c.conn == conn {
		c.conn = nil
	}
	c.mu.Unlock()
	// Close can wait seconds for the close handshake of a dead connection.
	go func() { _ = conn.conn.Close(1011, "registration failed") }()
}

func (c *Client) failPending(err error) {
	c.mu.Lock()
	pending := c.pending
	c.pending = make(map[string]chan rpcOutcome)
	c.mu.Unlock()
	for _, channel := range pending {
		channel <- rpcOutcome{err: err}
	}
}

func (c *Client) setState(state ConnectionState) {
	c.mu.Lock()
	c.state = state
	c.mu.Unlock()
}

func (c *Client) log(level LogLevel, message string, err error) {
	if c.options.OnLog != nil {
		c.options.OnLog(LogEvent{Level: level, Message: message, Err: err})
	}
}

// terminalCloseCode reports the contract's close codes after which the
// executor must not reconnect: 4003 (unsupported protocol) and 4004 (replaced,
// handled by the caller). Every other close, including 4002 (machine runtime
// refused or ended, for example by a restarting server), reconnects; a
// revoked credential then fails at the token endpoint.
func terminalCloseCode(code int) bool {
	return code == 4003 || code == 4004
}

func authHeader(token string) http.Header {
	if token == "" {
		return nil
	}
	return http.Header{"Authorization": []string{"Bearer " + token}}
}

// registeredSignal is closed after the next successful executor.register.
func (c *Client) registeredSignal() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.registered
}

func stringPtr(value string) *string {
	return &value
}

const (
	maxExecutorLabels   = 32
	maxExecutorLabelLen = 64
)

// mergeExecutorLabels is the union of the label lists (first occurrence
// order), checked against the contract's limits.
func mergeExecutorLabels(lists ...[]string) ([]string, error) {
	var labels []string
	seen := map[string]bool{}
	for _, list := range lists {
		for _, label := range list {
			if len(label) == 0 || len(label) > maxExecutorLabelLen || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789._-") != "" {
				return nil, fmt.Errorf("bmaexecutor: label %q must be 1-%d characters of a-z 0-9 . _ -", label, maxExecutorLabelLen)
			}
			if !seen[label] {
				seen[label] = true
				labels = append(labels, label)
			}
		}
	}
	if len(labels) > maxExecutorLabels {
		return nil, fmt.Errorf("bmaexecutor: at most %d labels, got %d", maxExecutorLabels, len(labels))
	}
	return labels, nil
}
