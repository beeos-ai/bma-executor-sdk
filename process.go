package bmaexecutor

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Process limits (v1.1 §1.3, §3). They match DefaultLimits.
const (
	// MaxProcessesPerSession bounds running processes; ended processes are
	// retained separately (see retainEndedLocked).
	MaxProcessesPerSession = 64
	ProcessBufferBytes     = 1024 * 1024
	// A session keeps ended processes' state and output until it ends so a
	// later turn can still read them. Machine sessions live as long as the
	// machine, so retention is bounded: past maxRetainedOutputBytes the
	// oldest ended processes drop their output (reads report a gap), and
	// past maxRetainedEnded the oldest ended processes are forgotten.
	maxRetainedOutputBytes = 64 * 1024 * 1024
	maxRetainedEnded       = 1024
	maxReadBytes           = 32 * 1024
	maxWriteBytes          = 32 * 1024
	maxWaitMS              = 300000
	maxTimeoutMS           = 86400000
	maxGraceMS             = 30000
	maxArgvEntries         = 256
	maxArgBytes            = 4096
	maxArgvTotalBytes      = 16 * 1024
	maxConcurrentReads     = 4
	maxAppliedWrites       = 1024
	processReasonTimeout   = "timeout"
)

// FileTransferer moves one file for a process.start file_transfer. A failure
// is returned both as the error (the process output, exit code 1) and as
// FileTransferResult.Error, which the harness reports.
type FileTransferer interface {
	TransferFile(ctx context.Context, processID string, transfer ProcessFileTransfer) (FileTransferResult, error)
}

// SessionFileTransferer is a FileTransferer that also learns which session
// the transfer runs for (for example to check the path against the folder
// that session may use). When ProcessOptions.FileTransfer implements it,
// TransferSessionFile is called instead of TransferFile.
type SessionFileTransferer interface {
	FileTransferer
	TransferSessionFile(ctx context.Context, process ProcessContext, transfer ProcessFileTransfer) (FileTransferResult, error)
}

// ProcessContext identifies the process a hook runs for.
type ProcessContext struct {
	// SessionID is the executor session (session.assign) of the process.
	SessionID string
	ProcessID string
	// AgentSessionID is process.start metadata agent_session_id: the agent
	// session the process runs for ("" when the harness named none). Pass it
	// to Client.SessionContextByID, or the process id to
	// Client.SessionContext, to read the session's metadata.
	AgentSessionID string
	Metadata       map[string]string
	// Client is the connection of the brain that started the process (for
	// machine-token requests such as a file transfer).
	Client *Client
}

// LaunchRequest is one command process, package install or bash tool command
// about to start.
type LaunchRequest struct {
	// ProcessContext is the process.start's. For a bash tool (Tool set),
	// SessionID is the tool call's session and ProcessID is empty (a tool call
	// is no process.* process); a tool.call fills AgentSessionID, Metadata and
	// Client from the session.assign, a LocalToolRoute (ACPAgent) sets
	// AgentSessionID to its session and has no Metadata or Client.
	ProcessContext
	// Tool is "bash" when a bash tool call is about to start its command
	// (CoreOptions.Launch), "" for process.start. ToolCallID is then the
	// call's id.
	Tool       string
	ToolCallID string
	// WritePath is the additional file a local bash call asks to write.
	WritePath string
	// WriteApproval is the scoped write approval request for a remote process.
	WriteApproval *BashWriteApproval
	// PackageInstall is set for a process.start package_install and nil for
	// a command. Argv, Cwd and Env are then the installer's fixed command
	// (PackageInstallCommand): the hook may wrap it, change its environment
	// or directory, or refuse it, but the packages come from here.
	PackageInstall *ProcessPackageInstall
	Argv           []string
	// Cwd is the requested cwd as sent (not resolved or confined); for a
	// package install, the installer command's Dir.
	Cwd string
	// DefaultCwd is the session workspace, the cwd used when the hook
	// returns no Dir and the request names none.
	DefaultCwd string
	// Env is the complete environment the process would get.
	Env []string
}

// LaunchSpec is how the process starts. An empty field keeps the request's
// value: no Dir resolves the requested cwd inside the session workspace as
// without a hook, no Argv runs the requested command, a nil Env keeps the
// computed environment.
type LaunchSpec struct {
	// Dir is an absolute directory; it is not confined to the workspace.
	Dir  string
	Argv []string
	// Env is the complete environment.
	Env []string
}

// LaunchFunc is called once per new command process or package install (not
// for replays or file transfers), after the session's files are synced and
// before it is spawned. A package install calls the package manager and may
// run install scripts, so a hook that confines or refuses commands should
// check LaunchRequest.PackageInstall too. It may choose the directory (for example from the
// session's metadata), wrap argv in a sandbox command (sandbox-exec, bwrap)
// and change the environment. Returning an error refuses the start: an
// *RPCError (NewReasonError) is answered as is, so the harness sees its
// data.reason; any other error is answered as spawn_failed.
//
// As CoreOptions.Launch it is called once per bash tool call, before its
// command starts (Core's tool.call and LocalToolRoute, so ACPAgent's own
// tools). Argv is then the shell command (bash -lc <command>; cmd.exe /d /s
// /c <command> on Windows). A refusal ends the call with an error result
// "<reason>: <message>" (the route's Code is the reason) and nothing starts.
// Use the same function for both options to give the brain's own commands
// and process.* one admission check and one sandbox.
type LaunchFunc func(ctx context.Context, req LaunchRequest) (LaunchSpec, error)

// GitCredentialGranter backs process.start git_credentials: Grant returns the
// environment that lets processID fetch Git credentials while it runs, and a
// release function called when the process ends.
type GitCredentialGranter interface {
	Grant(processID string, env []string) ([]string, func(), error)
}

// PackageInstaller builds the command for a process.start package_install.
// The core has already checked manager and packages against the contract
// (one of apt, pip, npm; plain package names only), so the installer passes
// the packages as separate arguments after its own fixed options.
type PackageInstaller interface {
	PackageInstallCommand(processID string, install ProcessPackageInstall) (PackageInstallCommand, error)
}

// PackageInstallCommand is the fixed command one package install runs. Env
// is its complete environment, except that a command that is not Privileged
// gets HOME and USER of the session's identity (CoreOptions.SessionRunAs or
// RunAs) when it has one, so a user-level install lands in that identity's
// home. Privileged runs it with the executor's own identity instead: system
// package managers need root, user-level ones must not get it.
type PackageInstallCommand struct {
	Argv       []string
	Dir        string
	Env        []string
	Privileged bool
}

// packageNamePattern is a plain package name: no option, version, release,
// path, URL or shell syntax can pass it.
var packageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+-]{0,127}$`)

const maxPackages = 32

// ProcessOptions configures the process capability. Nil hooks leave the
// matching capability bit unset, and the core rejects those process.start
// fields with capability_unavailable.
type ProcessOptions struct {
	// Env is set on every process (not on bash tools) over the request env,
	// for example a canonical skill root such as BMA_HOME.
	Env            map[string]string
	FileTransfer   FileTransferer
	GitCredentials GitCredentialGranter
	// PackageInstaller serves process.start package_install.
	PackageInstaller PackageInstaller
	// Launch runs before each new command process starts; see LaunchFunc.
	Launch LaunchFunc
	// ConsentWait is the longest Launch holds a process.start for the
	// consent of the person at the computer (for example a desktop app
	// allowing a screen capture) before it returns. It is declared as
	// capabilities.process.consent_wait_ms, so the harness waits that much
	// longer for the answer instead of ending the call as an unknown outcome.
	// Zero: Launch never waits for a person.
	ConsentWait time.Duration
	// BashWriteApproval opts Launch in to process.start write approval requests.
	BashWriteApproval bool
	// SessionFiles syncs each agent session's files below its root, which
	// is advertised as capabilities.session_files.root; see SessionFiles.
	SessionFiles *SessionFiles
}

// NewProcessCapability serves process.start/read/write/interrupt/terminate/list
// and process.status (v1.1 §3) on core sessions: pipes or a PTY, bounded
// cursor-addressed output, idempotent starts and writes, timeouts, process
// group signals, and file transfers and Git credentials through opts. A
// session's processes are terminated when it stops.
func NewProcessCapability(core *Core, opts ProcessOptions) Capability {
	p := &processes{core: core, opts: opts}
	if opts.SessionFiles != nil {
		core.files.Store(opts.SessionFiles)
	}
	return Capability{
		Advertise: func(capabilities *Capabilities) {
			capabilities.Process = &ProcessCapability{
				Enabled: true, MaxProcesses: MaxProcessesPerSession, BufferBytes: ProcessBufferBytes,
				PTY: ptySupported, FileTransfer: opts.FileTransfer != nil, GitCredentials: opts.GitCredentials != nil,
				PackageInstall: opts.PackageInstaller != nil, ConsentWaitMS: opts.ConsentWait.Milliseconds(),
				WriteApproval: opts.BashWriteApproval && opts.Launch != nil,
			}
			if opts.SessionFiles != nil {
				capabilities.SessionFiles = &SessionFilesCapability{Root: opts.SessionFiles.Root(), Memory: true,
					Mount: opts.SessionFiles.opts.Mounter != nil, MemoryWriteback: true}
			}
		},
		SessionScoped:   true,
		UnscopedMethods: p.unscopedMethods(),
		Methods: map[string]Handler{
			MethodProcessStart:     p.start,
			MethodProcessRead:      p.read,
			MethodProcessWrite:     p.write,
			MethodProcessInterrupt: func(ctx context.Context, req Request) (any, error) { return p.signal(req, false) },
			MethodProcessTerminate: func(ctx context.Context, req Request) (any, error) { return p.signal(req, true) },
			MethodProcessList:      p.list,
		},
		OnSessionEnd: func(session *CoreSession) { p.table(session).terminateAll(2 * time.Second) },
		Busy:         func(session *CoreSession) bool { return p.table(session).running() > 0 },
	}
}

// unscopedMethods are session_files.sync with SessionFiles.
func (p *processes) unscopedMethods() map[string]Handler {
	if p.opts.SessionFiles == nil {
		return nil
	}
	return map[string]Handler{MethodSessionFilesSync: p.syncSessionFiles}
}

// syncSessionFiles serves session_files.sync: the session's files are shown
// as before a process (a bash change to them undone) before a turn.
func (p *processes) syncSessionFiles(ctx context.Context, req Request) (any, error) {
	var params SessionFilesSyncParams
	if err := decode(req.Params, &params); err != nil {
		return nil, err
	}
	if err := p.opts.SessionFiles.syncSession(ctx, req.Client, params.AgentSessionID, params.DownloadToken); err != nil {
		p.core.log(LogWarn, "session memory not synced: "+params.AgentSessionID, err)
		return SessionFilesSyncResult{State: "failed", Error: err.Error(),
			SessionMemory: p.opts.SessionFiles.memoryReports(params.AgentSessionID)}, nil
	}
	return SessionFilesSyncResult{State: "synced", SessionMemory: p.opts.SessionFiles.memoryReports(params.AgentSessionID)}, nil
}

type processes struct {
	core  *Core
	opts  ProcessOptions
	reads sync.Map // *Client -> *atomic.Int32
}

type processTableKey struct{}

func (p *processes) table(session *CoreSession) *processTable {
	return session.Value(processTableKey{}, func() any {
		return &processTable{processes: map[string]*process{}}
	}).(*processTable)
}

func decode(raw json.RawMessage, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return invalidParams("invalid params: %v", err)
	}
	return nil
}

func invalidParams(format string, args ...any) *RPCError {
	return &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

func conflict(reason string) *RPCError {
	return &RPCError{Code: CodeConflict, Message: "conflict", Data: &JSONRPCErrorData{Reason: reason}}
}

func spawnFailed(err error) *RPCError {
	return NewReasonError(CodeInternalError, ReasonSpawnFailed, err.Error())
}

// stream is a bounded byte buffer addressed by absolute cursors. When it
// overflows the oldest bytes are dropped and earliest advances (§3.2).
type stream struct {
	buf      []byte
	earliest int64
	eof      bool
}

func (s *stream) next() int64 { return s.earliest + int64(len(s.buf)) }

// release drops the retained bytes; later reads before next() report a gap.
func (s *stream) release() {
	s.earliest = s.next()
	s.buf = nil
}

func (s *stream) append(p []byte) {
	s.buf = append(s.buf, p...)
	if over := len(s.buf) - ProcessBufferBytes; over > 0 {
		s.buf = append([]byte(nil), s.buf[over:]...)
		s.earliest += int64(over)
	}
}

type process struct {
	id        string
	specHash  string
	tree      *processTree
	pid       int
	startedAt time.Time

	mu          sync.Mutex
	endedAt     time.Time
	changed     chan struct{}
	stdout      stream
	stderr      stream
	stdin       io.WriteCloser
	stdinClosed bool
	applied     map[string]bool
	state       string
	exitCode    *int
	exitSignal  *string
	stopReason  string
	stderrMode  string
	exited      chan struct{}
	// wait blocks until the process ends and returns its exit code or
	// signal name.
	wait func() (int, string)
	// pty marks io_mode=pty: stdin is the PTY master and cannot be closed.
	pty bool
	// cancel stops an in-executor file transfer (it has no OS process); the
	// argument is the signal name the stop is reported as.
	cancel       func(signal string)
	fileTransfer *FileTransferResult
	// onEnd releases per-process resources (Git credential grant).
	onEnd func()
	// filesSession is the agent session whose outputs the read reporting
	// this process's end uploads ("" for none).
	filesSession string
	delivery     *processDelivery
}

// signal delivers sig to the process group, or stops a file transfer.
func (p *process) signal(sig processSignal) error {
	if p.cancel != nil {
		name := "SIGKILL"
		switch sig {
		case signalInterrupt:
			name = "SIGINT"
		case signalTerminate:
			name = "SIGTERM"
		}
		p.cancel(name)
		return nil
	}
	return p.tree.signal(sig)
}

// notifyLocked wakes every waiting read. Callers hold p.mu.
func (p *process) notifyLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *process) snapshotLocked() ProcessState {
	return ProcessState{
		ProcessID: p.id, State: p.state, PID: p.pid,
		StartedAt: p.startedAt.UTC().Format(time.RFC3339Nano),
		EndedAt:   p.endedAtLocked(), Reason: p.reasonLocked(),
		Cursors:  Cursors{Stdout: p.stdout.next(), Stderr: p.stderr.next()},
		ExitCode: p.exitCode, ExitSignal: p.exitSignal, Stderr: p.stderrMode,
		FileTransfer: p.endedFileTransferLocked(),
	}
}

func (p *process) endedFileTransferLocked() *FileTransferResult {
	if p.endedAt.IsZero() {
		return nil
	}
	return p.fileTransfer
}

func (p *process) endedAtLocked() string {
	if p.endedAt.IsZero() {
		return ""
	}
	return p.endedAt.UTC().Format(time.RFC3339Nano)
}

// reasonLocked explains a failed state; other states carry their exit code
// or signal instead.
func (p *process) reasonLocked() string {
	if p.state != ProcessFailed {
		return ""
	}
	return p.stopReason
}

func (p *process) snapshot() ProcessState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotLocked()
}

type processTable struct {
	mu               sync.Mutex
	processes        map[string]*process
	writeStarts      map[string]*writeStart
	endedWriteStarts []string
}

func (t *processTable) get(id string) (*process, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.processes[id]
	if !ok {
		return nil, &RPCError{Code: CodeNotFound, Message: "process not found"}
	}
	return p, nil
}

func validateStart(params ProcessStartParams) error {
	if params.ProcessID == "" || len(params.ProcessID) > 128 {
		return invalidParams("process_id is required")
	}
	if params.IOMode != "" && params.IOMode != IOModePTY {
		return invalidParams("io_mode must be empty or pty")
	}
	if install := params.PackageInstall; install != nil {
		if len(params.Argv) != 0 || params.IOMode != "" || params.GitCredentials || params.FileTransfer != nil {
			return invalidParams("package_install excludes argv, io_mode, file_transfer and git_credentials")
		}
		switch install.Manager {
		case PackageManagerApt, PackageManagerPip, PackageManagerNpm:
		default:
			return invalidParams("package_install.manager must be apt, pip or npm")
		}
		if len(install.Packages) == 0 || len(install.Packages) > maxPackages {
			return invalidParams("package_install.packages must have 1-%d entries", maxPackages)
		}
		for _, name := range install.Packages {
			if !packageNamePattern.MatchString(name) {
				return invalidParams("package_install.packages: %q is not a plain package name", name)
			}
		}
	} else if params.FileTransfer != nil {
		if len(params.Argv) != 0 || params.IOMode != "" || params.GitCredentials {
			return invalidParams("file_transfer excludes argv, io_mode and git_credentials")
		}
		transfer := params.FileTransfer
		if transfer.Direction != FileTransferUpload && transfer.Direction != FileTransferDownload {
			return invalidParams("file_transfer.direction must be upload or download")
		}
		if transfer.LocalPath == "" || strings.ContainsRune(transfer.LocalPath, 0) || len(transfer.LocalPath) > maxArgBytes {
			return invalidParams("file_transfer.local_path is invalid")
		}
	} else if len(params.Argv) == 0 || len(params.Argv) > maxArgvEntries {
		return invalidParams("argv must have 1-%d entries", maxArgvEntries)
	}
	total := 0
	for _, arg := range params.Argv {
		if len(arg) > maxArgBytes {
			return invalidParams("argv entry exceeds %d bytes", maxArgBytes)
		}
		total += len(arg)
	}
	if total > maxArgvTotalBytes {
		return invalidParams("argv exceeds %d bytes", maxArgvTotalBytes)
	}
	if params.Stderr != "" && params.Stderr != StderrMerge {
		return invalidParams("stderr must be empty or merge")
	}
	if params.Stdin != "" && params.Stdin != StdinOpen && params.Stdin != StdinClosed {
		return invalidParams("stdin must be open or closed")
	}
	if params.WaitMS < 0 || params.WaitMS > maxWaitMS {
		return invalidParams("wait_ms must be 0-%d", maxWaitMS)
	}
	if params.TimeoutMS < 0 || params.TimeoutMS > maxTimeoutMS {
		return invalidParams("timeout_ms must be 0-%d", maxTimeoutMS)
	}
	return nil
}

func startSpecHash(params ProcessStartParams) string {
	var approvalToolCall string
	if params.WriteApproval != nil {
		approvalToolCall = params.Metadata["tool_call_id"]
	}
	normalized, _ := json.Marshal(struct {
		Argv             []string               `json:"argv"`
		Cwd              string                 `json:"cwd"`
		Env              map[string]string      `json:"env"`
		Stdin            string                 `json:"stdin"`
		Stderr           string                 `json:"stderr"`
		TimeoutMS        int64                  `json:"timeout_ms"`
		IOMode           string                 `json:"io_mode"`
		FileTransfer     *ProcessFileTransfer   `json:"file_transfer"`
		PackageInstall   *ProcessPackageInstall `json:"package_install"`
		GitCredentials   bool                   `json:"git_credentials"`
		WriteApproval    *BashWriteApproval     `json:"write_approval,omitempty"`
		ApprovalToolCall string                 `json:"approval_tool_call,omitempty"`
	}{params.Argv, params.Cwd, params.Env, params.Stdin, params.Stderr, params.TimeoutMS,
		params.IOMode, params.FileTransfer, params.PackageInstall, params.GitCredentials, params.WriteApproval, approvalToolCall})
	sum := sha256.Sum256(normalized)
	return hex.EncodeToString(sum[:])
}

func (p *processes) start(ctx context.Context, req Request) (result any, err error) {
	var params ProcessStartParams
	if err := decode(req.Params, &params); err != nil {
		return nil, err
	}
	var extra map[string]json.RawMessage
	_ = json.Unmarshal(req.Params, &extra)
	if _, hasPTY := extra["pty"]; hasPTY {
		return nil, invalidParams("pty is not part of process.start; use io_mode pty or terminal.open")
	}
	if err := validateStart(params); err != nil {
		return nil, err
	}
	if raw, set := extra["write_approval"]; set {
		if err := validateWriteStart(params, raw); err != nil {
			return nil, err
		}
		if !p.opts.BashWriteApproval || p.opts.Launch == nil {
			return nil, &RPCError{Code: CodeCapabilityUnavailable, Message: "write approval is not supported by this executor",
				Data: &JSONRPCErrorData{Capability: "process.write_approval"}}
		}
	}
	switch {
	case params.IOMode == IOModePTY && !ptySupported:
		return nil, &RPCError{Code: CodeCapabilityUnavailable, Message: "io_mode pty is not supported on this executor",
			Data: &JSONRPCErrorData{Capability: "process.pty"}}
	case params.FileTransfer != nil && p.opts.FileTransfer == nil:
		return nil, &RPCError{Code: CodeCapabilityUnavailable, Message: "file transfers are not supported by this executor",
			Data: &JSONRPCErrorData{Capability: "process.file_transfer"}}
	case params.PackageInstall != nil && p.opts.PackageInstaller == nil:
		return nil, &RPCError{Code: CodeCapabilityUnavailable, Message: "package installs are not supported by this executor",
			Data: &JSONRPCErrorData{Capability: "process.package_install"}}
	case params.GitCredentials && p.opts.GitCredentials == nil:
		return nil, &RPCError{Code: CodeCapabilityUnavailable, Message: "Git credentials are not supported by this executor",
			Data: &JSONRPCErrorData{Capability: "process.git_credentials"}}
	}
	session := req.Session
	table := p.table(session)
	hash := startSpecHash(params)
	existing, original, owned, err := table.beginStart(ctx, params, hash)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return waitState(existing, params.WaitMS), nil
	}
	if original != nil {
		if !owned {
			return table.replayWriteStart(ctx, params, original)
		}
		defer func() { table.finishWriteStart(params.ProcessID, original, err) }()
		ctx = original.ctx
	}
	plan, err := p.prepare(ctx, req, params)
	if original != nil && ctx.Err() != nil {
		return nil, writeStartCancelled()
	}
	if err != nil {
		return nil, err
	}
	table.mu.Lock()
	if pending := table.writeStarts[params.ProcessID]; pending != nil && pending != original {
		table.mu.Unlock()
		return nil, conflict(ReasonProcessIDSpecMismatch)
	}
	if original != nil && ctx.Err() != nil {
		table.mu.Unlock()
		return nil, writeStartCancelled()
	}
	if existing, ok := table.processes[params.ProcessID]; ok {
		table.mu.Unlock()
		if existing.specHash != hash {
			return nil, conflict(ReasonProcessIDSpecMismatch)
		}
		return waitState(existing, params.WaitMS), nil
	}
	if table.runningLocked() >= MaxProcessesPerSession {
		table.mu.Unlock()
		return nil, busy("process limit reached")
	}
	proc, err := p.create(plan, params)
	if err != nil {
		table.mu.Unlock()
		return nil, err
	}
	proc.specHash = hash
	proc.filesSession = plan.filesSession
	// Only the creator owns a hold. Replaying a start reuses it.
	proc.delivery = holdProcessDelivery(req.Client, proc.stderrMode == StderrMerge || proc.pty || params.FileTransfer != nil)
	table.processes[params.ProcessID] = proc
	table.mu.Unlock()
	if files := p.opts.SessionFiles; files != nil && proc.filesSession != "" {
		files.processStarted(proc.filesSession)
	}
	go p.watch(session, table, proc, time.Duration(params.TimeoutMS)*time.Millisecond)
	return waitState(proc, params.WaitMS), nil
}

// launchPlan is a prepared start: the process context and, for a command,
// where and how it runs.
type launchPlan struct {
	process      ProcessContext
	cwd          string
	argv, env    []string
	filesSession string
	runAs        *RunAs // the session's identity
	// install is the installer's command of a package install, with the
	// Launch hook's changes applied.
	install *PackageInstallCommand
}

// prepare validates the command's cwd and env, syncs the agent session's
// files and runs the Launch hook.
func (p *processes) prepare(ctx context.Context, req Request, params ProcessStartParams) (launchPlan, error) {
	session := req.Session
	plan := launchPlan{process: ProcessContext{
		SessionID: session.ID(), ProcessID: params.ProcessID,
		AgentSessionID: params.Metadata[MetadataAgentSessionID], Metadata: params.Metadata, Client: req.Client,
	}, runAs: session.runAs}
	command := params.FileTransfer == nil && params.PackageInstall == nil
	if command {
		env, err := p.core.env(params.Env, session.runAs)
		if err != nil {
			return launchPlan{}, invalidParams("%v", err)
		}
		plan.env, plan.argv = withEnv(env, p.opts.Env), params.Argv
		if p.opts.Launch == nil {
			if plan.cwd, err = session.ResolveCwd(params.Cwd); err != nil {
				return launchPlan{}, invalidParams("%v", err)
			}
		}
	}
	download := params.FileTransfer != nil && params.FileTransfer.Direction == FileTransferDownload
	if files := p.opts.SessionFiles; files != nil && plan.process.AgentSessionID != "" && (command || download) {
		if err := files.prepare(ctx, req.Client, plan.process.AgentSessionID, params.ProcessID); err != nil {
			if !download {
				return launchPlan{}, spawnFailed(fmt.Errorf("session files: %w", err))
			}
			// A download writes its own path; only a target inside the
			// session's files depends on them.
			p.core.log(LogWarn, "session files not shown before a download", err)
		}
		plan.filesSession = plan.process.AgentSessionID
		if command && files.mirrorsMemory(plan.filesSession) {
			plan.env = withEnv(plan.env, map[string]string{EnvMemoryDir: files.MemoryDir(plan.filesSession)})
		}
	}
	if params.PackageInstall != nil {
		return p.prepareInstall(ctx, session, plan, params)
	}
	if !command || p.opts.Launch == nil {
		return plan, nil
	}
	defaultCwd, err := session.ResolveCwd("")
	if err != nil {
		return launchPlan{}, spawnFailed(err)
	}
	spec, err := p.launch(ctx, LaunchRequest{
		ProcessContext: plan.process, Argv: slices.Clone(plan.argv), Cwd: params.Cwd,
		DefaultCwd: defaultCwd, Env: slices.Clone(plan.env), WriteApproval: params.WriteApproval,
	})
	if err != nil {
		return launchPlan{}, err
	}
	if len(spec.Argv) > 0 {
		plan.argv = spec.Argv
	}
	if spec.Env != nil {
		plan.env = spec.Env
	}
	switch {
	case spec.Dir != "" && !filepath.IsAbs(spec.Dir):
		return launchPlan{}, spawnFailed(fmt.Errorf("launch: dir %q is not absolute", spec.Dir))
	case spec.Dir != "":
		plan.cwd = spec.Dir
	default:
		if plan.cwd, err = session.ResolveCwd(params.Cwd); err != nil {
			return launchPlan{}, invalidParams("%v", err)
		}
	}
	return plan, nil
}

// launch runs the Launch hook and maps its error: an *RPCError is answered
// as is, any other error is spawn_failed.
func (p *processes) launch(ctx context.Context, req LaunchRequest) (LaunchSpec, error) {
	return runLaunch(ctx, p.opts.Launch, req)
}

// runLaunch runs a Launch hook and maps its error: an *RPCError is returned
// as is, any other error is spawn_failed.
func runLaunch(ctx context.Context, launch LaunchFunc, req LaunchRequest) (LaunchSpec, error) {
	spec, err := launch(ctx, req)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return LaunchSpec{}, rpcErr
		}
		return LaunchSpec{}, spawnFailed(fmt.Errorf("launch: %w", err))
	}
	return spec, nil
}

// prepareInstall builds the installer's command and, with a Launch hook,
// lets it wrap, re-environ, move or refuse the install.
func (p *processes) prepareInstall(ctx context.Context, session *CoreSession, plan launchPlan, params ProcessStartParams) (launchPlan, error) {
	command, err := p.opts.PackageInstaller.PackageInstallCommand(params.ProcessID, *params.PackageInstall)
	if err != nil {
		return launchPlan{}, invalidParams("%v", err)
	}
	if len(command.Argv) == 0 {
		return launchPlan{}, spawnFailed(errors.New("package installer returned no command"))
	}
	if p.opts.Launch != nil {
		defaultCwd, err := session.ResolveCwd("")
		if err != nil {
			return launchPlan{}, spawnFailed(err)
		}
		install := *params.PackageInstall
		install.Packages = slices.Clone(install.Packages)
		spec, err := p.launch(ctx, LaunchRequest{
			ProcessContext: plan.process, PackageInstall: &install, Argv: slices.Clone(command.Argv),
			Cwd: command.Dir, DefaultCwd: defaultCwd, Env: slices.Clone(command.Env),
		})
		if err != nil {
			return launchPlan{}, err
		}
		if len(spec.Argv) > 0 {
			command.Argv = spec.Argv
		}
		if spec.Env != nil {
			command.Env = spec.Env
		}
		switch {
		case spec.Dir != "" && !filepath.IsAbs(spec.Dir):
			return launchPlan{}, spawnFailed(fmt.Errorf("launch: dir %q is not absolute", spec.Dir))
		case spec.Dir != "":
			command.Dir = spec.Dir
		}
	}
	plan.install = &command
	return plan, nil
}

// create starts the process for a prepared start request. Callers hold the
// table lock.
func (p *processes) create(plan launchPlan, params ProcessStartParams) (*process, error) {
	if params.FileTransfer != nil {
		return p.startTransfer(plan.process, params), nil
	}
	if params.PackageInstall != nil {
		return p.startPackageInstall(params, *plan.install, plan.runAs)
	}
	env := plan.env
	var release func()
	if params.GitCredentials {
		var err error
		if env, release, err = p.opts.GitCredentials.Grant(params.ProcessID, env); err != nil {
			return nil, spawnFailed(err)
		}
	}
	spawnParams := params
	spawnParams.Argv = plan.argv
	proc, err := spawn(spawnParams, plan.cwd, env, plan.runAs)
	if err != nil {
		if release != nil {
			release()
		}
		return nil, spawnFailed(err)
	}
	proc.onEnd = release
	return proc, nil
}

// startPackageInstall runs the installer's fixed command with stdin closed;
// only a privileged command keeps the executor's identity.
func (p *processes) startPackageInstall(params ProcessStartParams, command PackageInstallCommand, runAs *RunAs) (*process, error) {
	env := command.Env
	switch {
	case command.Privileged:
		runAs = nil
	case runAs != nil:
		identity := map[string]string{}
		for name, value := range map[string]string{"HOME": runAs.Home, "USER": runAs.User} {
			if value != "" {
				identity[name] = value
			}
		}
		env = withEnv(env, identity)
	}
	spawnParams := params
	spawnParams.Argv, spawnParams.Stdin, spawnParams.PackageInstall = command.Argv, StdinClosed, nil
	proc, err := spawn(spawnParams, command.Dir, env, runAs)
	if err != nil {
		return nil, spawnFailed(err)
	}
	return proc, nil
}

// startTransfer runs a file transfer inside the executor as a process: it
// is listed, read, timed out and terminated like any other, its errors are
// its output and it exits 0 or 1 with the outcome in FileTransfer. A stop
// reports the signal and no outcome.
func (p *processes) startTransfer(processContext ProcessContext, params ProcessStartParams) *process {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	proc := &process{
		id: params.ProcessID, startedAt: time.Now(), changed: make(chan struct{}), stdinClosed: true,
		applied: map[string]bool{}, state: ProcessRunning, exited: make(chan struct{}),
		stderrMode: params.Stderr,
	}
	proc.stderr.eof = true
	var stopSignal string
	proc.cancel = func(signal string) {
		proc.mu.Lock()
		if stopSignal == "" {
			stopSignal = signal
		}
		proc.mu.Unlock()
		cancel()
	}
	go func() {
		defer close(done)
		defer cancel()
		var result FileTransferResult
		var err error
		if transferer, ok := p.opts.FileTransfer.(SessionFileTransferer); ok {
			result, err = transferer.TransferSessionFile(ctx, processContext, *params.FileTransfer)
		} else {
			result, err = p.opts.FileTransfer.TransferFile(ctx, params.ProcessID, *params.FileTransfer)
		}
		proc.mu.Lock()
		defer proc.mu.Unlock()
		if err != nil {
			proc.stdout.append([]byte(err.Error() + "\n"))
		}
		proc.stdout.eof = true
		if stopSignal == "" {
			proc.fileTransfer = &result
		}
		proc.notifyLocked()
	}()
	proc.wait = func() (int, string) {
		<-done
		proc.mu.Lock()
		defer proc.mu.Unlock()
		switch {
		case stopSignal != "":
			return -1, stopSignal
		case proc.fileTransfer.Error != nil:
			return 1, ""
		}
		return 0, ""
	}
	return proc
}

func spawn(params ProcessStartParams, cwd string, env []string, runAs *RunAs) (*process, error) {
	cmd := exec.Command(params.Argv[0], params.Argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = env
	setCommandLine(cmd)
	if params.IOMode == IOModePTY {
		return spawnPTY(params, cmd, runAs)
	}
	setProcessGroupID(cmd)
	setCredential(cmd, runAs)
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	merge := params.Stderr == StderrMerge
	var stderrR, stderrW *os.File
	if merge {
		// One fd for both: exec dup2s the same file onto 1 and 2.
		cmd.Stdout, cmd.Stderr = stdoutW, stdoutW
	} else {
		stderrR, stderrW, err = os.Pipe()
		if err != nil {
			_ = stdoutR.Close()
			_ = stdoutW.Close()
			return nil, err
		}
		cmd.Stdout, cmd.Stderr = stdoutW, stderrW
	}
	var stdin io.WriteCloser
	if params.Stdin != StdinClosed {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
	}
	tree, err := startCommand(cmd)
	if err != nil {
		for _, f := range []*os.File{stdoutR, stdoutW, stderrR, stderrW} {
			if f != nil {
				_ = f.Close()
			}
		}
		return nil, fmt.Errorf("spawn %s: %w", params.Argv[0], err)
	}
	// The child holds its own copies; closing ours lets readers see EOF.
	_ = stdoutW.Close()
	if stderrW != nil {
		_ = stderrW.Close()
	}
	proc := newCommandProcess(params.ProcessID, cmd, tree)
	proc.stdin, proc.stdinClosed = stdin, stdin == nil
	go proc.pump(stdoutR, func(p *process) *stream { return &p.stdout })
	if merge {
		proc.stderrMode = StderrMerge
		proc.stderr.eof = true
	} else {
		go proc.pump(stderrR, func(p *process) *stream { return &p.stderr })
	}
	return proc, nil
}

// ptyDrainGrace bounds how long a PTY master stays open after its process
// exited so pump can read the output still queued.
const ptyDrainGrace = 2 * time.Second

func newCommandProcess(id string, cmd *exec.Cmd, tree *processTree) *process {
	return newProcess(id, cmd.Process.Pid, tree, func() (int, string) {
		_ = cmd.Wait()
		return tree.exit(cmd.ProcessState)
	})
}

// newProcess is a running process; wait blocks until it ends and returns its
// exit code or signal name.
func newProcess(id string, pid int, tree *processTree, wait func() (int, string)) *process {
	return &process{
		id: id, tree: tree, pid: pid, startedAt: time.Now(),
		changed: make(chan struct{}), applied: map[string]bool{},
		state: ProcessRunning, exited: make(chan struct{}), wait: wait,
	}
}

func (p *process) pump(r io.ReadCloser, pick func(*process) *stream) {
	defer func() { _ = r.Close() }()
	chunk := make([]byte, 32*1024)
	for {
		n, err := r.Read(chunk)
		p.mu.Lock()
		if n > 0 {
			pick(p).append(chunk[:n])
		}
		if err != nil {
			pick(p).eof = true
		}
		p.notifyLocked()
		p.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// running counts processes that have not ended.
func (t *processTable) running() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.runningLocked()
}

// runningLocked counts processes that have not ended. Callers hold t.mu.
func (t *processTable) runningLocked() int {
	running := 0
	for _, p := range t.processes {
		select {
		case <-p.exited:
		default:
			running++
		}
	}
	return running
}

// retainEndedLocked enforces the ended-process retention bounds, oldest
// ended first. Callers hold t.mu.
func (t *processTable) retainEndedLocked() {
	type ended struct {
		p       *process
		endedAt time.Time
		bytes   int
	}
	var all []ended
	retained := 0
	for _, p := range t.processes {
		p.mu.Lock()
		if !p.endedAt.IsZero() {
			size := len(p.stdout.buf) + len(p.stderr.buf)
			all = append(all, ended{p: p, endedAt: p.endedAt, bytes: size})
			retained += size
		}
		p.mu.Unlock()
	}
	sort.Slice(all, func(i, j int) bool { return all[i].endedAt.Before(all[j].endedAt) })
	for i, e := range all {
		if len(all)-i > maxRetainedEnded {
			delete(t.processes, e.p.id)
			e.p.delivery.release()
			if e.p.tree != nil {
				e.p.tree.release()
			}
			retained -= e.bytes
			continue
		}
		if retained <= maxRetainedOutputBytes {
			return
		}
		e.p.mu.Lock()
		e.p.stdout.release()
		e.p.stderr.release()
		e.p.mu.Unlock()
		retained -= e.bytes
	}
}

// watch records the exit state, enforces timeout_ms and sends the advisory
// process.status notification.
func (p *processes) watch(session *CoreSession, table *processTable, proc *process, timeout time.Duration) {
	if timeout > 0 {
		timer := time.AfterFunc(timeout, func() {
			proc.mu.Lock()
			if proc.stopReason == "" {
				proc.stopReason = processReasonTimeout
			}
			proc.mu.Unlock()
			terminate(proc, 2*time.Second)
		})
		defer timer.Stop()
	}
	code, signal := proc.wait()
	if files := p.opts.SessionFiles; files != nil && proc.filesSession != "" {
		files.processEnded(proc.filesSession)
	}
	if proc.onEnd != nil {
		proc.onEnd()
	}
	proc.mu.Lock()
	switch {
	case proc.stopReason == processReasonTimeout:
		proc.state = ProcessFailed
	case signal != "":
		proc.state = ProcessKilled
	default:
		proc.state = ProcessExited
	}
	if signal != "" {
		proc.exitSignal = &signal
	} else {
		proc.exitCode = &code
	}
	if proc.stdin != nil && !proc.stdinClosed {
		if proc.pty {
			// The PTY master is also the output reader: closing it now drops
			// output the child wrote that pump has not read yet. pump closes
			// it at end of output; the grace only matters when a background
			// process keeps the slave open.
			time.AfterFunc(ptyDrainGrace, func() { _ = proc.stdin.Close() })
		} else {
			_ = proc.stdin.Close()
		}
		proc.stdinClosed = true
	}
	proc.endedAt = time.Now()
	proc.delivery.ended()
	close(proc.exited)
	proc.notifyLocked()
	status := ProcessStatusParams{
		SessionID: session.ID(), ProcessID: proc.id, State: proc.state,
		ExitCode: proc.exitCode, ExitSignal: proc.exitSignal,
		EndedAt: proc.endedAtLocked(), Reason: proc.reasonLocked(),
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	proc.mu.Unlock()
	table.mu.Lock()
	table.retainEndedLocked()
	table.mu.Unlock()
	_ = session.client.notify(context.Background(), MethodProcessStatus, status)
}

func waitState(p *process, waitMS int64) ProcessState {
	if waitMS > 0 {
		timer := time.NewTimer(time.Duration(waitMS) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-p.exited:
		case <-timer.C:
		}
	}
	state := p.snapshot()
	state.Accepted = true
	return state
}

func (p *processes) read(ctx context.Context, req Request) (any, error) {
	var params ProcessReadParams
	if err := decode(req.Params, &params); err != nil {
		return nil, err
	}
	if params.MaxBytes == 0 {
		params.MaxBytes = maxReadBytes
	}
	if params.MaxBytes < 0 || params.MaxBytes > maxReadBytes {
		return nil, invalidParams("max_bytes must be 1-%d", maxReadBytes)
	}
	if params.WaitMS < 0 || params.WaitMS > maxWaitMS {
		return nil, invalidParams("wait_ms must be 0-%d", maxWaitMS)
	}
	if params.Stream != StreamStdout && params.Stream != StreamStderr {
		return nil, invalidParams("stream must be stdout or stderr")
	}
	proc, err := p.table(req.Session).readProcess(params.ProcessID)
	if err != nil {
		return nil, err
	}
	if params.WaitMS > 0 {
		counter, _ := p.reads.LoadOrStore(req.Client, new(atomic.Int32))
		reads := counter.(*atomic.Int32)
		if reads.Add(1) > maxConcurrentReads {
			reads.Add(-1)
			return nil, busy("too many concurrent process reads")
		}
		defer reads.Add(-1)
	}
	result, err := proc.read(params, ctx.Done())
	if err == nil && proc.filesSession != "" && endedProcessState(result.State) {
		// process.read is the authoritative end-of-process signal and the
		// turn may go idle after the tool result it produces, so the
		// session's outputs are uploaded before answering and listed with
		// whether each upload went through: a failed upload is never a
		// silent success (the platform reads again while one is pending).
		result.SessionOutputs = p.opts.SessionFiles.flush(ctx, proc.filesSession)
		result.SessionMemory = p.opts.SessionFiles.flushMemory(ctx, proc.filesSession)
	}
	if err == nil {
		proc.delivery.read(result)
	}
	return result, err
}

func endedProcessState(state string) bool {
	return state == ProcessExited || state == ProcessFailed || state == ProcessKilled
}

func (p *process) read(params ProcessReadParams, cancel <-chan struct{}) (ProcessReadResult, error) {
	deadline := time.Now().Add(time.Duration(params.WaitMS) * time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	pick := &p.stdout
	if params.Stream == StreamStderr {
		pick = &p.stderr
	}
	if params.Cursor < 0 || params.Cursor > pick.next() {
		return ProcessReadResult{}, invalidParams("cursor is out of range")
	}
	// Block only when the caller is at the end of a live stream.
	for params.Cursor == pick.next() && !pick.eof && time.Now().Before(deadline) {
		changed := p.changed
		p.mu.Unlock()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-changed:
		case <-timer.C:
		case <-cancel:
		}
		timer.Stop()
		p.mu.Lock()
		select {
		case <-cancel:
			deadline = time.Now()
		default:
		}
	}
	result := ProcessReadResult{
		ProcessID: p.id, Stream: params.Stream, EarliestCursor: pick.earliest,
		State: p.state, EndedAt: p.endedAtLocked(), Reason: p.reasonLocked(),
		ExitCode: p.exitCode, ExitSignal: p.exitSignal, FileTransfer: p.endedFileTransferLocked(),
	}
	if params.Cursor < pick.earliest {
		result.Gap = true
		result.FromCursor, result.NextCursor = pick.earliest, pick.earliest
		return result, nil
	}
	offset := int(params.Cursor - pick.earliest)
	available := pick.buf[offset:]
	if len(available) > params.MaxBytes {
		available = available[:params.MaxBytes]
		result.Truncated = true
	}
	result.Data = base64.StdEncoding.EncodeToString(available)
	result.FromCursor = params.Cursor
	result.NextCursor = params.Cursor + int64(len(available))
	result.EOF = pick.eof && result.NextCursor == pick.next()
	return result, nil
}

func (p *processes) write(ctx context.Context, req Request) (any, error) {
	var params ProcessWriteParams
	if err := decode(req.Params, &params); err != nil {
		return nil, err
	}
	if (params.Data == "") == !params.CloseStdin {
		return nil, invalidParams("exactly one of data or close_stdin is required")
	}
	data, err := base64.StdEncoding.DecodeString(params.Data)
	if err != nil {
		return nil, invalidParams("data must be base64")
	}
	if len(data) > maxWriteBytes {
		return nil, invalidParams("data exceeds %d bytes", maxWriteBytes)
	}
	proc, err := p.table(req.Session).get(params.ProcessID)
	if err != nil {
		return nil, err
	}
	if err := proc.write(req.ID, data, params.CloseStdin); err != nil {
		return nil, err
	}
	return ProcessWriteResult{Accepted: true}, nil
}

// write applies one stdin write or close. The JSON-RPC id is the
// idempotency key: a replay is not re-applied.
func (p *process) write(requestID string, data []byte, closeStdin bool) error {
	if closeStdin && p.pty {
		return &RPCError{Code: CodeCapabilityUnavailable, Message: "close_stdin is not supported for PTY-backed processes"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if requestID != "" && p.applied[requestID] {
		return nil
	}
	if p.stdinClosed {
		return conflict("stdin_closed")
	}
	if closeStdin {
		_ = p.stdin.Close()
		p.stdinClosed = true
	} else if _, err := p.stdin.Write(data); err != nil {
		return conflict("stdin_closed")
	}
	if requestID != "" && len(p.applied) < maxAppliedWrites {
		p.applied[requestID] = true
	}
	return nil
}

func (p *processes) signal(req Request, terminateProcess bool) (any, error) {
	var params ProcessSignalParams
	if err := decode(req.Params, &params); err != nil {
		return nil, err
	}
	table := p.table(req.Session)
	proc, err := table.get(params.ProcessID)
	if err != nil && terminateProcess {
		proc, err = table.cancelWriteStart(params.ProcessID)
		if proc == nil && err == nil {
			return ProcessState{ProcessID: params.ProcessID, State: ProcessKilled, Accepted: true}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if !terminateProcess {
		select {
		case <-proc.exited:
		default:
			if err := proc.signal(signalInterrupt); err != nil {
				return nil, &RPCError{Code: CodeInternalError, Message: "interrupt: " + err.Error()}
			}
		}
		state := proc.snapshot()
		state.Accepted = true
		return state, nil
	}
	grace := 5 * time.Second
	if params.GraceMS != nil {
		if *params.GraceMS < 0 || *params.GraceMS > maxGraceMS {
			return nil, invalidParams("grace_ms must be 0-%d", maxGraceMS)
		}
		grace = time.Duration(*params.GraceMS) * time.Millisecond
	}
	terminate(proc, grace)
	state := proc.snapshot()
	state.Accepted = true
	return state, nil
}

// terminate sends SIGTERM to the process group, waits grace, then SIGKILL.
// It returns once the process has exited. Terminating an exited process is a
// no-op.
func terminate(p *process, grace time.Duration) {
	select {
	case <-p.exited:
		return
	default:
	}
	if grace > 0 {
		_ = p.signal(signalTerminate)
		select {
		case <-p.exited:
			return
		case <-time.After(grace):
		}
	}
	_ = p.signal(signalKill)
	<-p.exited
}

func (t *processTable) terminateAll(grace time.Duration) {
	t.mu.Lock()
	processes := make([]*process, 0, len(t.processes))
	for _, p := range t.processes {
		processes = append(processes, p)
	}
	t.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range processes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			terminate(p, grace)
			p.delivery.release()
			if p.tree != nil {
				p.tree.killAll()
			}
		}()
	}
	wg.Wait()
}

func (p *processes) list(ctx context.Context, req Request) (any, error) {
	table := p.table(req.Session)
	table.mu.Lock()
	processes := make([]*process, 0, len(table.processes))
	for _, proc := range table.processes {
		processes = append(processes, proc)
	}
	table.mu.Unlock()
	result := ProcessListResult{Processes: make([]ProcessState, 0, len(processes))}
	for _, proc := range processes {
		result.Processes = append(result.Processes, proc.snapshot())
	}
	sort.Slice(result.Processes, func(i, j int) bool {
		return result.Processes[i].StartedAt < result.Processes[j].StartedAt
	})
	return result, nil
}

var errSkillInstallerMissing = errors.New("bmaexecutor: NewSkillInstallCapability needs an installer")

// SkillInstaller installs one skill revision; the result state is "ready" or
// "failed" with error_code and error. It must be idempotent by (skill_id,
// revision_id, digest).
type SkillInstaller func(ctx context.Context, params SkillInstallParams) SkillInstallResult

// NewSkillInstallCapability serves skill.install (skills.install) with install.
// Installs run one at a time.
func NewSkillInstallCapability(install SkillInstaller) (Capability, error) {
	if install == nil {
		return Capability{}, errSkillInstallerMissing
	}
	var mu sync.Mutex
	return Capability{
		Advertise: func(capabilities *Capabilities) { capabilities.Skills = &SkillsCapability{Install: true} },
		Methods: map[string]Handler{
			MethodSkillInstall: func(ctx context.Context, req Request) (any, error) {
				var params SkillInstallParams
				if err := decode(req.Params, &params); err != nil {
					return nil, err
				}
				mu.Lock()
				defer mu.Unlock()
				return install(ctx, params), nil
			},
		},
	}, nil
}

// withEnv sets values over env entries of the same name.
func withEnv(env []string, values map[string]string) []string {
	if len(values) == 0 {
		return env
	}
	result := make([]string, 0, len(env)+len(values))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if _, set := values[name]; !set {
			result = append(result, entry)
		}
	}
	for name, value := range values {
		result = append(result, name+"="+value)
	}
	sort.Strings(result)
	return result
}
