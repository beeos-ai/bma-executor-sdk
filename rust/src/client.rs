//! The executor end: registers with BMA (or a local harness), answers tool
//! calls and session requests, sends heartbeats, refreshes its token and
//! reconnects.

use std::collections::{HashMap, HashSet, VecDeque};
use std::future::Future;
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use serde_json::Value;
use tokio::sync::{oneshot, watch};

use crate::error::{Error, Result, RpcError, code};
use crate::methods::{
    ExecutorCapabilitiesUpdate, ExecutorClose, ExecutorDrain, ExecutorHeartbeat, ExecutorRegister,
    ExecutorTokenRefresh, SessionAssign, SessionEnded, SessionReady, SessionStop, ToolCancel,
    ToolProgress, ToolResult as ToolResultMethod,
};
use crate::rpc::{self, Answer, Direction, Handler, Method, Notification, Peer, Tool};
use crate::tools::{ToolContext, ToolError, ToolOutput};
use crate::transport::{DEFAULT_PROTOCOLS, MAX_FRAME_BYTES, dial_websocket};
use crate::types;

/// The hosted executor origin.
pub const DEFAULT_BASE_URL: &str = "https://executor.beeos.ai";
/// The environment variable with the machine id of a machine-scoped executor.
pub const MACHINE_ID_ENV: &str = "BMA_MACHINE_ID";
/// Bounds one request, the token request included.
pub const DEFAULT_REQUEST_TIMEOUT: Duration = Duration::from_secs(30);
/// The first reconnect backoff; it doubles per failed attempt up to 60 s, with jitter.
pub const DEFAULT_RECONNECT_BASE_DELAY: Duration = Duration::from_secs(1);
/// Total tool.result attempts, the first included.
pub const DEFAULT_TOOL_RESULT_ATTEMPTS: u32 = 5;

const DEFAULT_HEARTBEAT_INTERVAL: Duration = Duration::from_secs(15);
const MAX_RECONNECT_DELAY: Duration = Duration::from_secs(60);
const TOOL_RESULT_BASE_DELAY: Duration = Duration::from_millis(250);
const MAX_TOOL_RESULT_DELAY: Duration = Duration::from_secs(10);
const MAX_REFUSED_REGISTRATIONS: u32 = 3;
const MAX_TRACKED_TOOL_CALLS: usize = 8192;
/// Fraction of a token's lifetime after which `executor.token.refresh` is sent.
const TOKEN_REFRESH_AT: f64 = 0.7;
const FILE_TOOLS: [&str; 6] = ["read", "write", "edit", "glob", "grep", "list_files"];

/// Where the client gets its channel URL and token.
#[derive(Debug, Clone)]
enum TokenSource {
    /// `POST {base}/v1/environments/{id}/token` or `/v1/machines/{id}/token` with a credential.
    Exchange {
        base_url: String,
        credential: String,
    },
    /// A harness reached directly: `ws://127.0.0.1:…` or `unix:///path.sock`.
    Static { ws_url: String, token: String },
}

/// The state of the control connection.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ConnectionState {
    /// Not connected (between reconnects).
    Disconnected,
    /// Dialing or registering.
    Connecting,
    /// Registered.
    Ready,
    /// Registered; accepts no new sessions.
    Draining,
    /// Stopped for good.
    Closed,
}

/// Builds an [`ExecutorClient`].
#[derive(Debug, Clone)]
pub struct ExecutorClientBuilder {
    executor: types::ExecutorInfo,
    environment_id: String,
    machine_id: Option<String>,
    instance_id: Option<String>,
    source: Option<TokenSource>,
    base_url: String,
    capabilities: types::Capabilities,
    request_timeout: Duration,
    reconnect: bool,
    max_reconnect_attempts: u32,
    reconnect_base_delay: Duration,
    tool_result_attempts: u32,
}

impl ExecutorClientBuilder {
    /// An environment executor (`POST /v1/environments/{id}/token`); the
    /// credential is the environment key or a machine token with a grant.
    pub fn environment(
        mut self,
        environment_id: impl Into<String>,
        credential: impl Into<String>,
    ) -> Self {
        self.environment_id = environment_id.into();
        self.source = Some(TokenSource::Exchange {
            base_url: String::new(),
            credential: credential.into(),
        });
        self
    }

    /// A machine-scoped executor (`POST /v1/machines/{id}/token` with the
    /// machine daemon token). The id defaults to `BMA_MACHINE_ID`.
    pub fn machine(mut self, machine_id: Option<String>, daemon_token: impl Into<String>) -> Self {
        self.environment_id = String::new();
        self.machine_id = machine_id;
        self.source = Some(TokenSource::Exchange {
            base_url: String::new(),
            credential: daemon_token.into(),
        });
        self
    }

    /// A harness reached directly, without a token exchange: `ws://`, `wss://` or `unix:///path.sock`.
    pub fn harness_url(mut self, ws_url: impl Into<String>, token: impl Into<String>) -> Self {
        self.source = Some(TokenSource::Static {
            ws_url: ws_url.into(),
            token: token.into(),
        });
        self
    }

    /// The executor origin of the token exchange; default [`DEFAULT_BASE_URL`].
    pub fn base_url(mut self, base_url: impl Into<String>) -> Self {
        self.base_url = base_url.into();
        self
    }

    /// One instance of a platform brain fleet sharing a machine credential (e.g. the pod name).
    pub fn instance_id(mut self, instance_id: impl Into<String>) -> Self {
        self.instance_id = Some(instance_id.into());
        self
    }

    /// Capabilities to advertise. `shell` and `files` follow the registered
    /// tool handlers (an explicit `enabled: false` wins); `computer_use` stays off.
    pub fn capabilities(mut self, capabilities: types::Capabilities) -> Self {
        self.capabilities = capabilities;
        self
    }

    /// Bounds each request; default [`DEFAULT_REQUEST_TIMEOUT`].
    pub fn request_timeout(mut self, timeout: Duration) -> Self {
        self.request_timeout = timeout;
        self
    }

    /// `false` for a connection that cannot be redialed.
    pub fn reconnect(mut self, reconnect: bool) -> Self {
        self.reconnect = reconnect;
        self
    }

    /// Ends the client after this many failed reconnects in a row; 0 (default) reconnects until stopped.
    pub fn max_reconnect_attempts(mut self, attempts: u32) -> Self {
        self.max_reconnect_attempts = attempts;
        self
    }

    /// The first reconnect backoff; default [`DEFAULT_RECONNECT_BASE_DELAY`].
    pub fn reconnect_base_delay(mut self, delay: Duration) -> Self {
        self.reconnect_base_delay = delay;
        self
    }

    /// Total tool.result attempts; 1 disables retries. Default [`DEFAULT_TOOL_RESULT_ATTEMPTS`].
    pub fn tool_result_attempts(mut self, attempts: u32) -> Self {
        self.tool_result_attempts = attempts.max(1);
        self
    }

    /// The client; [`ExecutorClient::start`] connects.
    pub fn build(self) -> Result<ExecutorClient> {
        if self.executor.name.trim().is_empty() {
            return Err(Error::Config("executor.name is required".into()));
        }
        let source = match self.source {
            Some(TokenSource::Exchange { credential, .. }) => {
                if credential.trim().is_empty() {
                    return Err(Error::Config("the executor credential is empty".into()));
                }
                TokenSource::Exchange {
                    base_url: self.base_url.trim_end_matches('/').to_string(),
                    credential,
                }
            }
            Some(source) => source,
            None => {
                return Err(Error::Config(
                    "set environment(), machine() or harness_url()".into(),
                ));
            }
        };
        let machine_id = if self.environment_id.is_empty() {
            self.machine_id
                .or_else(|| std::env::var(MACHINE_ID_ENV).ok())
                .map(|id| id.trim().to_string())
        } else {
            None
        };
        let http = reqwest::Client::builder()
            .timeout(self.request_timeout)
            .build()
            .map_err(|err| Error::Config(err.to_string()))?;
        let (closed, _) = watch::channel(None);
        Ok(ExecutorClient {
            inner: Arc::new(Inner {
                options: Options {
                    executor: self.executor,
                    environment_id: self.environment_id,
                    machine_id: machine_id.filter(|id| !id.is_empty()),
                    instance_id: self.instance_id,
                    source,
                    capabilities: Mutex::new(self.capabilities),
                    request_timeout: self.request_timeout,
                    reconnect: self.reconnect,
                    max_reconnect_attempts: self.max_reconnect_attempts,
                    reconnect_base_delay: self.reconnect_base_delay,
                    tool_result_attempts: self.tool_result_attempts,
                },
                http,
                state: Mutex::new(State::default()),
                tools: Mutex::new(HashMap::new()),
                requests: Mutex::new(HashMap::new()),
                calls: Mutex::new(Calls::default()),
                closed,
            }),
        })
    }
}

struct Options {
    executor: types::ExecutorInfo,
    environment_id: String,
    machine_id: Option<String>,
    instance_id: Option<String>,
    source: TokenSource,
    capabilities: Mutex<types::Capabilities>,
    request_timeout: Duration,
    reconnect: bool,
    max_reconnect_attempts: u32,
    reconnect_base_delay: Duration,
    tool_result_attempts: u32,
}

#[derive(Default)]
struct State {
    peer: Option<Peer>,
    phase: Phase,
    executor_id: String,
    connection_id: String,
    sessions: HashSet<String>,
    stopped: bool,
    started: bool,
}

#[derive(Default, Clone, Copy, PartialEq, Eq)]
enum Phase {
    #[default]
    Disconnected,
    Connecting,
    Ready,
    Draining,
    Closed,
}

/// Ids remembered up to a bound, oldest evicted first.
#[derive(Default)]
struct Bounded {
    order: VecDeque<String>,
    set: HashSet<String>,
}

impl Bounded {
    fn contains(&self, id: &str) -> bool {
        self.set.contains(id)
    }

    fn insert(&mut self, id: &str) {
        if self.set.len() >= MAX_TRACKED_TOOL_CALLS {
            if let Some(oldest) = self.order.pop_front() {
                self.set.remove(&oldest);
            }
        }
        if self.set.insert(id.to_string()) {
            self.order.push_back(id.to_string());
        }
    }

    fn remove(&mut self, id: &str) {
        if self.set.remove(id) {
            self.order.retain(|other| other != id);
        }
    }
}

#[derive(Default)]
struct Calls {
    seen: Bounded,
    reported: Bounded,
    running: HashMap<String, oneshot::Sender<String>>,
}

type ToolFn = Arc<
    dyn Fn(Value, ToolContext) -> Pin<Box<dyn Future<Output = ToolOutcome> + Send>> + Send + Sync,
>;
type RequestFn = Arc<dyn Fn(Value) -> Answer + Send + Sync>;

/// What a tool handler produced.
enum ToolOutcome {
    Output(ToolOutput),
    Error(ToolError),
}

struct Inner {
    options: Options,
    http: reqwest::Client,
    state: Mutex<State>,
    tools: Mutex<HashMap<String, ToolFn>>,
    requests: Mutex<HashMap<String, RequestFn>>,
    calls: Mutex<Calls>,
    closed: watch::Sender<Option<Arc<Error>>>,
}

/// An executor client: one logical executor connection to one harness.
/// Cloning shares the client.
#[derive(Clone)]
pub struct ExecutorClient {
    inner: Arc<Inner>,
}

impl std::fmt::Debug for ExecutorClient {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ExecutorClient")
            .field("executor", &self.inner.options.executor.name)
            .field("state", &self.state())
            .finish_non_exhaustive()
    }
}

/// The token exchange answer, or a static harness URL.
struct Token {
    ws_url: String,
    token: String,
    expires_in: Option<Duration>,
}

impl ExecutorClient {
    /// A builder for an executor described by `executor` (name, os, arch, version).
    pub fn builder(executor: types::ExecutorInfo) -> ExecutorClientBuilder {
        ExecutorClientBuilder {
            executor,
            environment_id: String::new(),
            machine_id: None,
            instance_id: None,
            source: None,
            base_url: DEFAULT_BASE_URL.to_string(),
            capabilities: types::Capabilities::default(),
            request_timeout: DEFAULT_REQUEST_TIMEOUT,
            reconnect: true,
            max_reconnect_attempts: 0,
            reconnect_base_delay: DEFAULT_RECONNECT_BASE_DELAY,
            tool_result_attempts: DEFAULT_TOOL_RESULT_ATTEMPTS,
        }
    }

    /// The connection state.
    pub fn state(&self) -> ConnectionState {
        match self.inner.state.lock().unwrap().phase {
            Phase::Disconnected => ConnectionState::Disconnected,
            Phase::Connecting => ConnectionState::Connecting,
            Phase::Ready => ConnectionState::Ready,
            Phase::Draining => ConnectionState::Draining,
            Phase::Closed => ConnectionState::Closed,
        }
    }

    /// The executor id of the last registration.
    pub fn executor_id(&self) -> String {
        self.inner.state.lock().unwrap().executor_id.clone()
    }

    /// The connection id of the last registration.
    pub fn connection_id(&self) -> String {
        self.inner.state.lock().unwrap().connection_id.clone()
    }

    /// The sessions assigned and not stopped or ended.
    pub fn active_sessions(&self) -> Vec<String> {
        let mut sessions: Vec<String> = self
            .inner
            .state
            .lock()
            .unwrap()
            .sessions
            .iter()
            .cloned()
            .collect();
        sessions.sort();
        sessions
    }

    /// Serves `tool.call` for tool `T` (replacing an earlier handler). The
    /// handler's future is dropped when the call is canceled, its deadline
    /// passes or the client stops. Registered after start, the changed
    /// capabilities are sent with `executor.capabilities.update`.
    pub fn handle_tool<T, F, Fut>(&self, handler: F)
    where
        T: Tool,
        F: Fn(T::Input, ToolContext) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = std::result::Result<ToolOutput, ToolError>> + Send + 'static,
    {
        let handler = Arc::new(handler);
        let tool: ToolFn = Arc::new(move |input, context| {
            let handler = handler.clone();
            Box::pin(async move {
                let input: T::Input = match serde_json::from_value(input) {
                    Ok(input) => input,
                    Err(err) => {
                        return ToolOutcome::Error(ToolError::Failed(format!(
                            "invalid {} input: {err}",
                            T::NAME
                        )));
                    }
                };
                match handler(input, context).await {
                    Ok(output) => ToolOutcome::Output(output),
                    Err(err) => ToolOutcome::Error(err),
                }
            })
        });
        self.inner
            .tools
            .lock()
            .unwrap()
            .insert(T::NAME.to_string(), tool);
        self.inner.send_capabilities();
    }

    /// Serves a harness-to-executor request with the contract's types:
    /// `process.*`, `terminal.*`, `skill.install`, `workspace.backup`, and
    /// hooks for `session.assign`, `session.stop` and `executor.drain` (the
    /// client keeps its own bookkeeping of those). Return an [`RpcError`] to
    /// answer with a JSON-RPC error.
    pub fn on_request<M, F, Fut>(&self, handler: F)
    where
        M: Method,
        F: Fn(M::Params) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = std::result::Result<M::Result, RpcError>> + Send + 'static,
    {
        let handler = Arc::new(handler);
        let request: RequestFn = Arc::new(move |params| {
            let handler = handler.clone();
            Box::pin(async move {
                let params = rpc::params::<M::Params>(M::NAME, params)?;
                rpc::result(handler(params).await?)
            })
        });
        self.inner
            .requests
            .lock()
            .unwrap()
            .insert(M::NAME.to_string(), request);
    }

    /// Dials, registers and keeps the executor connected (heartbeats, token
    /// refresh, reconnects) until [`ExecutorClient::stop`] or a terminal close.
    pub async fn start(&self) -> Result<types::ExecutorRegisterResult> {
        {
            let mut state = self.inner.state.lock().unwrap();
            if state.stopped {
                return Err(Error::Stopped);
            }
            if state.started {
                return Err(Error::Config(
                    "the executor client is already started".into(),
                ));
            }
            state.started = true;
        }
        let connection = match Inner::connect(&self.inner).await {
            Ok(connection) => connection,
            Err(err) => {
                self.inner.state.lock().unwrap().phase = Phase::Disconnected;
                return Err(err);
            }
        };
        let result = connection.result.clone();
        tokio::spawn(Inner::supervise(self.inner.clone(), connection));
        Ok(result)
    }

    /// Resolves when the client stops for good: `Ok` after [`stop`](Self::stop)
    /// or `executor.close`, the error for a terminal close code (4003, 4004), a
    /// rejected credential, refused registrations or exhausted reconnects.
    pub async fn wait_closed(&self) -> std::result::Result<(), Arc<Error>> {
        let mut closed = self.inner.closed.subscribe();
        loop {
            if self.inner.state.lock().unwrap().phase == Phase::Closed {
                return match closed.borrow().clone() {
                    Some(err) => Err(err),
                    None => Ok(()),
                };
            }
            if closed.changed().await.is_err() {
                return Ok(());
            }
        }
    }

    /// Sends `executor.close`, closes the channel and stops reconnecting.
    pub fn stop(&self, reason: &str) {
        let peer = self.inner.state.lock().unwrap().peer.take();
        if let Some(peer) = peer {
            let _ = peer.notify::<ExecutorClose>(&types::ExecutorCloseParams {
                reason: reason.to_string(),
            });
            peer.close(1000, reason);
        }
        self.inner.end(None);
    }

    /// Sends an executor-to-harness request on the control channel.
    pub async fn call<M: Method>(&self, params: &M::Params) -> Result<M::Result> {
        self.inner.peer()?.call::<M>(params).await
    }

    /// Sends an executor-to-harness notification on the control channel.
    pub fn notify<N: Notification>(&self, params: &N::Params) -> Result<()> {
        self.inner.peer()?.notify::<N>(params)
    }

    /// Reports that a session is prepared; call after workspace and MCP setup.
    pub async fn session_ready(&self, params: &types::SessionReadyParams) -> Result<types::Ack> {
        self.call::<SessionReady>(params).await
    }

    /// Reports that every process of a session stopped.
    pub async fn session_ended(&self, params: &types::SessionEndedParams) -> Result<types::Ack> {
        let ack = self.call::<SessionEnded>(params).await?;
        self.inner
            .state
            .lock()
            .unwrap()
            .sessions
            .remove(&params.session_id);
        Ok(ack)
    }

    /// Sends `tool.result` once per `tool_call_id`, retrying retryable failures
    /// with backoff. A repeat for an accepted id returns without a frame.
    pub async fn report_tool_result(&self, params: &types::ToolResultParams) -> Result<types::Ack> {
        Inner::report_tool_result(&self.inner, params).await
    }
}

/// One registered connection.
struct Connection {
    peer: Peer,
    reader: tokio::task::JoinHandle<(u16, String)>,
    result: types::ExecutorRegisterResult,
    token_lifetime: Option<Duration>,
}

impl Inner {
    fn peer(&self) -> Result<Peer> {
        let state = self.state.lock().unwrap();
        match &state.peer {
            Some(peer) => Ok(peer.clone()),
            None if state.stopped => Err(Error::Stopped),
            None => Err(Error::NotConnected),
        }
    }

    fn end(&self, error: Option<Error>) {
        {
            let mut state = self.state.lock().unwrap();
            if state.phase == Phase::Closed {
                return;
            }
            state.stopped = true;
            state.phase = Phase::Closed;
            state.peer = None;
        }
        for (_, cancel) in self.calls.lock().unwrap().running.drain() {
            let _ = cancel.send("executor client stopped".into());
        }
        self.closed.send_replace(error.map(Arc::new));
    }

    fn stopped(&self) -> bool {
        self.state.lock().unwrap().stopped
    }

    /// The configured capabilities, with shell and files following the registered tools.
    fn capabilities(&self) -> types::Capabilities {
        let mut capabilities = self.options.capabilities.lock().unwrap().clone();
        let tools = self.tools.lock().unwrap();
        let shell =
            capabilities.shell.as_ref().is_none_or(|c| c.enabled) && tools.contains_key("bash");
        capabilities.shell = Some(types::ShellCapability { enabled: shell });
        let files = capabilities.files.as_ref().is_none_or(|c| c.enabled)
            && FILE_TOOLS.iter().any(|t| tools.contains_key(*t));
        let mut files_capability = capabilities.files.take().unwrap_or(types::FilesCapability {
            enabled: false,
            read_roots: None,
            write_roots: None,
        });
        files_capability.enabled = files;
        capabilities.files = Some(files_capability);
        if capabilities.local_mcp.is_some() {
            capabilities.local_mcp =
                Some(tools.contains_key("local_mcp_list") && tools.contains_key("local_mcp_call"));
        }
        capabilities.computer_use = Some(false);
        capabilities.max_control_frame_bytes = Some(MAX_FRAME_BYTES as i64);
        capabilities
    }

    fn send_capabilities(&self) {
        let state = self.state.lock().unwrap();
        if !matches!(state.phase, Phase::Ready | Phase::Draining) {
            return;
        }
        if let Some(peer) = &state.peer {
            let params = types::ExecutorCapabilitiesUpdateParams {
                capabilities: self.capabilities(),
            };
            if let Err(err) = peer.notify::<ExecutorCapabilitiesUpdate>(&params) {
                tracing::warn!(
                    "executor.capabilities.update not sent; the next registration carries it: {err}"
                );
            }
        }
    }

    async fn token(&self) -> Result<Token> {
        let (base_url, credential) = match &self.options.source {
            TokenSource::Static { ws_url, token } => {
                return Ok(Token {
                    ws_url: ws_url.clone(),
                    token: token.clone(),
                    expires_in: None,
                });
            }
            TokenSource::Exchange {
                base_url,
                credential,
            } => (base_url, credential),
        };
        let path = if !self.options.environment_id.is_empty() {
            format!("/v1/environments/{}/token", self.options.environment_id)
        } else if let Some(machine) = &self.options.machine_id {
            format!("/v1/machines/{machine}/token")
        } else {
            "/api/v1/executors/token".to_string()
        };
        let body = types::ExecutorTokenRequest {
            environment_id: self.options.environment_id.clone(),
            executor: self.options.executor.clone(),
            instance_id: self.options.instance_id.clone(),
        };
        let response = self
            .http
            .post(format!("{base_url}{path}"))
            .bearer_auth(credential)
            .header("Content-Type", "application/json")
            .body(serde_json::to_vec(&body)?)
            .send()
            .await
            .map_err(|err| Error::Transport(format!("executor token request: {err}")))?;
        let status = response.status().as_u16();
        let text = response.text().await.unwrap_or_default();
        if status != 200 {
            let message = format!(
                "executor token request failed: {status}: {}",
                text.chars().take(4096).collect::<String>()
            );
            return Err(if status == 401 || status == 403 {
                Error::CredentialRejected { status, message }
            } else {
                Error::Transport(message)
            });
        }
        let token: types::ExecutorTokenResponse = serde_json::from_str(&text)?;
        if token.token.is_empty() || token.ws_url.is_empty() {
            return Err(Error::Transport(
                "executor token response is missing token or ws_url".into(),
            ));
        }
        Ok(Token {
            ws_url: token.ws_url,
            token: token.token,
            expires_in: (token.expires_in > 0)
                .then(|| Duration::from_secs(token.expires_in as u64)),
        })
    }

    async fn connect(inner: &Arc<Inner>) -> Result<Connection> {
        inner.state.lock().unwrap().phase = Phase::Connecting;
        let token = inner.token().await?;
        let conn = dial_websocket(&token.ws_url, &token.token, &DEFAULT_PROTOCOLS).await?;
        let protocol = match conn.protocol() {
            "bma.executor.v1" => types::ProtocolVersion::BmaExecutorV1,
            _ => types::ProtocolVersion::BmaExecutorV11,
        };
        let handler: Arc<dyn Handler> = Arc::new(Dispatch(inner.clone()));
        let (peer, reader) = Peer::start(conn, handler, "req_", inner.options.request_timeout);
        let resume = {
            let mut state = inner.state.lock().unwrap();
            if state.stopped {
                peer.close(1000, "stopped");
                return Err(Error::Stopped);
            }
            state.peer = Some(peer.clone());
            let mut sessions: Vec<String> = state.sessions.iter().cloned().collect();
            sessions.sort();
            (!state.executor_id.is_empty()
                || !state.connection_id.is_empty()
                || !sessions.is_empty())
            .then(|| types::ExecutorResume {
                executor_id: Some(state.executor_id.clone()).filter(|id| !id.is_empty()),
                last_connection_id: Some(state.connection_id.clone()).filter(|id| !id.is_empty()),
                active_sessions: Some(sessions),
            })
        };
        let params = types::ExecutorRegisterParams {
            protocol,
            environment_id: inner.options.environment_id.clone(),
            executor: inner.options.executor.clone(),
            capabilities: inner.capabilities(),
            resume,
        };
        let result = match peer.call::<ExecutorRegister>(&params).await {
            Ok(result) => result,
            Err(err) => {
                let mut state = inner.state.lock().unwrap();
                state.peer = None;
                peer.close(1011, "registration failed");
                return Err(err);
            }
        };
        {
            let mut state = inner.state.lock().unwrap();
            state.executor_id = result.executor_id.clone();
            state.connection_id = result.connection_id.clone();
            state.phase = if result.drain {
                Phase::Draining
            } else {
                Phase::Ready
            };
        }
        tracing::info!("executor registered as {}", result.executor_id);
        Ok(Connection {
            peer,
            reader,
            result,
            token_lifetime: token.expires_in,
        })
    }

    /// Keeps the executor connected until it ends.
    async fn supervise(inner: Arc<Inner>, mut connection: Connection) {
        let mut refused = 0u32;
        loop {
            let registered = Instant::now();
            let interval = u64::try_from(connection.result.heartbeat_interval_ms)
                .ok()
                .filter(|ms| *ms > 0)
                .map_or(DEFAULT_HEARTBEAT_INTERVAL, Duration::from_millis);
            let heartbeat = tokio::spawn(Inner::heartbeats(
                inner.clone(),
                connection.peer.clone(),
                interval,
            ));
            let refresh = connection.token_lifetime.map(|lifetime| {
                tokio::spawn(Inner::refresh_tokens(
                    inner.clone(),
                    connection.peer.clone(),
                    lifetime,
                ))
            });
            let (code, reason) = (&mut connection.reader)
                .await
                .unwrap_or((1006, "reader stopped".into()));
            heartbeat.abort();
            if let Some(refresh) = refresh {
                refresh.abort();
            }
            let stable = registered.elapsed() >= interval;
            {
                let mut state = inner.state.lock().unwrap();
                state.peer = None;
                if state.stopped {
                    return;
                }
                state.phase = Phase::Disconnected;
            }
            if code == 4003 || code == 4004 || !inner.options.reconnect {
                tracing::warn!("executor channel closed with {code}; not reconnecting");
                inner.end(Some(Error::Closed { code, reason }));
                return;
            }
            let mut cause = format!("channel closed: {code} {reason}");
            if !stable && code == 4002 && reason.to_lowercase().contains("registration refused") {
                refused += 1;
                if refused >= MAX_REFUSED_REGISTRATIONS {
                    inner.end(Some(Error::RegistrationRefused {
                        attempts: refused,
                        cause,
                    }));
                    return;
                }
            } else {
                refused = 0;
            }
            let mut attempt = 0u32;
            connection = loop {
                let max = inner.options.max_reconnect_attempts;
                if max > 0 && attempt >= max {
                    inner.end(Some(Error::ReconnectExhausted(cause)));
                    return;
                }
                let base = inner
                    .options
                    .reconnect_base_delay
                    .saturating_mul(1 << attempt.min(16))
                    .min(MAX_RECONNECT_DELAY);
                attempt += 1;
                tokio::time::sleep(base.mul_f64(0.5 + fastrand::f64() * 0.5)).await;
                if inner.stopped() {
                    return;
                }
                match Inner::connect(&inner).await {
                    Ok(connection) => break connection,
                    Err(Error::Stopped) => return,
                    Err(err @ Error::CredentialRejected { .. }) => {
                        tracing::error!("executor credential rejected; not reconnecting: {err}");
                        inner.end(Some(err));
                        return;
                    }
                    Err(Error::Rpc(rpc))
                        if rpc.code == code::CAPABILITY_UNAVAILABLE
                            || rpc.code == code::INVALID_PARAMS =>
                    {
                        refused += 1;
                        cause = rpc.to_string();
                        if refused >= MAX_REFUSED_REGISTRATIONS {
                            inner.end(Some(Error::RegistrationRefused {
                                attempts: refused,
                                cause,
                            }));
                            return;
                        }
                    }
                    Err(err) => {
                        tracing::warn!("executor reconnect failed: {err}");
                        cause = err.to_string();
                    }
                }
                inner.state.lock().unwrap().phase = Phase::Disconnected;
            };
        }
    }

    async fn heartbeats(inner: Arc<Inner>, peer: Peer, interval: Duration) {
        loop {
            tokio::time::sleep(interval).await;
            let params = {
                let state = inner.state.lock().unwrap();
                let mut sessions: Vec<String> = state.sessions.iter().cloned().collect();
                sessions.sort();
                types::ExecutorHeartbeatParams {
                    connection_id: state.connection_id.clone(),
                    active_sessions: sessions,
                    load: None,
                    session_files: None,
                    sent_at_ms: None,
                }
            };
            match peer.call::<ExecutorHeartbeat>(&params).await {
                Ok(result) => {
                    let mut state = inner.state.lock().unwrap();
                    if result.drain && state.phase == Phase::Ready {
                        state.phase = Phase::Draining;
                    }
                }
                Err(Error::Timeout(_)) => {
                    // No answer: a dead, half-open connection. Close it so the client reconnects.
                    tracing::warn!(
                        "executor heartbeat timed out; closing the connection to reconnect"
                    );
                    peer.close(1001, "heartbeat timeout");
                    return;
                }
                Err(err) => tracing::warn!("executor heartbeat failed: {err}"),
            }
        }
    }

    /// At 70 % of the token's lifetime: fetch a new token and send `executor.token.refresh`.
    async fn refresh_tokens(inner: Arc<Inner>, peer: Peer, lifetime: Duration) {
        let mut lifetime = lifetime;
        let mut expires = Instant::now() + lifetime;
        let mut wait = lifetime.mul_f64(TOKEN_REFRESH_AT);
        loop {
            tokio::time::sleep(wait).await;
            let refreshed = async {
                let token = inner.token().await?;
                peer.call::<ExecutorTokenRefresh>(&types::ExecutorTokenRefreshParams {
                    token: token.token,
                })
                .await?;
                Ok::<_, Error>(token.expires_in)
            }
            .await;
            match refreshed {
                Ok(Some(next)) => {
                    lifetime = next;
                    expires = Instant::now() + lifetime;
                    wait = lifetime.mul_f64(TOKEN_REFRESH_AT);
                }
                Ok(None) => return,
                Err(Error::Rpc(rpc))
                    if rpc.code == code::METHOD_NOT_FOUND
                        || rpc.code == code::CAPABILITY_UNAVAILABLE =>
                {
                    tracing::info!(
                        "harness does not refresh executor tokens; reconnecting at expiry"
                    );
                    return;
                }
                Err(err) => {
                    tracing::warn!("executor token refresh failed: {err}");
                    let remaining = expires.saturating_duration_since(Instant::now());
                    if remaining < Duration::from_secs(2) {
                        return;
                    }
                    wait = remaining / 2;
                }
            }
        }
    }

    async fn report_tool_result(
        inner: &Arc<Inner>,
        params: &types::ToolResultParams,
    ) -> Result<types::Ack> {
        {
            let mut calls = inner.calls.lock().unwrap();
            if calls.reported.contains(&params.tool_call_id) {
                return Ok(types::Ack { accepted: true });
            }
            calls.reported.insert(&params.tool_call_id);
        }
        let attempts = inner.options.tool_result_attempts;
        let mut attempt = 1;
        let outcome = loop {
            let result = match inner.peer() {
                Ok(peer) => peer.call::<ToolResultMethod>(params).await,
                Err(err) => Err(err),
            };
            match result {
                Ok(ack) => break Ok(ack),
                Err(err) if attempt < attempts && err.retryable() && !inner.stopped() => {
                    tracing::warn!(
                        "tool.result for {} failed on attempt {attempt}, retrying: {err}",
                        params.tool_call_id
                    );
                    let delay = TOOL_RESULT_BASE_DELAY
                        .saturating_mul(1 << (attempt - 1).min(16))
                        .min(MAX_TOOL_RESULT_DELAY);
                    tokio::time::sleep(delay.mul_f64(0.5 + fastrand::f64() * 0.5)).await;
                    attempt += 1;
                }
                Err(err) => break Err(err),
            }
        };
        if outcome.is_err() {
            inner
                .calls
                .lock()
                .unwrap()
                .reported
                .remove(&params.tool_call_id);
        }
        outcome
    }

    /// Accepts a `tool.call` at most once per `tool_call_id`, then runs it after the acknowledgement.
    fn accept_tool_call(
        inner: &Arc<Inner>,
        params: Value,
    ) -> std::result::Result<types::Ack, RpcError> {
        #[derive(serde::Deserialize)]
        struct Call {
            session_id: String,
            tool_call_id: String,
            tool: String,
            #[serde(default)]
            input: Value,
            #[serde(default)]
            deadline_ms: Option<i64>,
            #[serde(default)]
            permission: Option<types::ToolPermission>,
        }
        let call: Call = rpc::params("tool.call", params)?;
        let Some(handler) = inner.tools.lock().unwrap().get(&call.tool).cloned() else {
            return Err(RpcError::with_data(
                code::CAPABILITY_UNAVAILABLE,
                "capability_unavailable",
                serde_json::json!({"capability": format!("tool:{}", call.tool)}),
            ));
        };
        let (cancel_tx, cancel_rx) = oneshot::channel::<String>();
        {
            let mut calls = inner.calls.lock().unwrap();
            if calls.seen.contains(&call.tool_call_id)
                || calls.running.contains_key(&call.tool_call_id)
            {
                return Ok(types::Ack { accepted: true });
            }
            calls.seen.insert(&call.tool_call_id);
            calls.running.insert(call.tool_call_id.clone(), cancel_tx);
        }
        let inner = inner.clone();
        tokio::spawn(async move {
            // Runs after the acknowledgement is written.
            tokio::task::yield_now().await;
            let context = ToolContext::new(
                call.session_id.clone(),
                call.tool_call_id.clone(),
                call.permission,
                inner.peer().ok(),
            );
            let started = Instant::now();
            let deadline = call
                .deadline_ms
                .and_then(|ms| u64::try_from(ms).ok())
                .filter(|ms| *ms > 0)
                .map(Duration::from_millis);
            let run = handler(call.input, context);
            let outcome = tokio::select! {
                outcome = run => Ok(outcome),
                reason = cancel_rx => Err(reason.unwrap_or_default()),
                () = async {
                    match deadline {
                        Some(deadline) => tokio::time::sleep(deadline).await,
                        None => std::future::pending().await,
                    }
                } => Err("deadline exceeded".to_string()),
            };
            inner
                .calls
                .lock()
                .unwrap()
                .running
                .remove(&call.tool_call_id);
            let duration = i64::try_from(started.elapsed().as_millis()).ok();
            let mut result = match outcome {
                Ok(ToolOutcome::Output(output)) => output.into_result(),
                Ok(ToolOutcome::Error(error)) => error.into_result(),
                Err(reason) => ToolError::canceled(&reason),
            };
            result.session_id = call.session_id;
            result.tool_call_id = call.tool_call_id;
            result.duration_ms = duration;
            if let Err(err) = Inner::report_tool_result(&inner, &result).await {
                tracing::error!(
                    "failed to report tool result for {}: {err}",
                    result.tool_call_id
                );
            }
        });
        Ok(types::Ack { accepted: true })
    }

    fn user_handler(&self, method: &str) -> Option<RequestFn> {
        self.requests.lock().unwrap().get(method).cloned()
    }
}

/// Serves the harness's requests on the control channel.
struct Dispatch(Arc<Inner>);

impl Handler for Dispatch {
    fn request(&self, method: String, params: Value) -> Answer {
        let inner = self.0.clone();
        Box::pin(async move {
            match method.as_str() {
                "tool.call" => rpc::result(Inner::accept_tool_call(&inner, params)?),
                "tool.cancel" => {
                    let params: types::ToolCancelParams = rpc::params(ToolCancel::NAME, params)?;
                    let cancel = inner
                        .calls
                        .lock()
                        .unwrap()
                        .running
                        .remove(&params.tool_call_id);
                    let canceled = cancel.is_some_and(|cancel| {
                        cancel.send(params.reason.unwrap_or_default()).is_ok()
                    });
                    rpc::result(types::ToolCancelResult { canceled })
                }
                "session.assign" => {
                    let typed: types::SessionAssignParams =
                        rpc::params(SessionAssign::NAME, params.clone())?;
                    if inner.state.lock().unwrap().phase == Phase::Draining {
                        return rpc::result(types::SessionAssignResult {
                            accepted: false,
                            session_id: typed.session_id,
                        });
                    }
                    let result: types::SessionAssignResult = match inner
                        .user_handler(SessionAssign::NAME)
                    {
                        Some(handler) => rpc::params(SessionAssign::NAME, handler(params).await?)?,
                        None => types::SessionAssignResult {
                            accepted: true,
                            session_id: typed.session_id.clone(),
                        },
                    };
                    if result.accepted {
                        inner
                            .state
                            .lock()
                            .unwrap()
                            .sessions
                            .insert(typed.session_id);
                    }
                    rpc::result(result)
                }
                "session.stop" => {
                    let typed: types::SessionStopParams =
                        rpc::params(SessionStop::NAME, params.clone())?;
                    let result = match inner.user_handler(SessionStop::NAME) {
                        Some(handler) => handler(params).await?,
                        None => rpc::result(types::SessionStopResult { stopped: true })?,
                    };
                    inner
                        .state
                        .lock()
                        .unwrap()
                        .sessions
                        .remove(&typed.session_id);
                    Ok(result)
                }
                "executor.drain" => {
                    inner.state.lock().unwrap().phase = Phase::Draining;
                    match inner.user_handler(ExecutorDrain::NAME) {
                        Some(handler) => handler(params).await,
                        None => {
                            let mut sessions: Vec<String> = inner
                                .state
                                .lock()
                                .unwrap()
                                .sessions
                                .iter()
                                .cloned()
                                .collect();
                            sessions.sort();
                            rpc::result(types::ExecutorDrainResult {
                                accepted: true,
                                active_sessions: sessions,
                            })
                        }
                    }
                }
                _ => match inner.user_handler(&method) {
                    Some(handler) => handler(params).await,
                    None => Err(unregistered(&method)),
                },
            }
        })
    }

    fn notification(&self, method: String, _params: Value) {
        // executor.close is the only harness-to-executor notification.
        if method == "executor.close" {
            let peer = self.0.state.lock().unwrap().peer.take();
            if let Some(peer) = peer {
                peer.close(1000, "executor.close");
            }
            self.0.end(None);
        }
    }
}

/// A contract method behind a capability this executor did not register is
/// `capability_unavailable` naming that capability; anything else is `method_not_found`.
fn unregistered(method: &str) -> RpcError {
    match crate::methods::capability(method) {
        Some((capability, direction)) if direction != Direction::ExecutorToHarness => {
            RpcError::with_data(
                code::CAPABILITY_UNAVAILABLE,
                "capability_unavailable",
                serde_json::json!({"capability": capability}),
            )
        }
        _ => RpcError::new(code::METHOD_NOT_FOUND, format!("unknown method {method}")),
    }
}

/// Sends `tool.progress` for a call (best effort).
pub(crate) fn progress(peer: &Peer, session_id: &str, tool_call_id: &str, message: &str) {
    let params = types::ToolProgressParams {
        session_id: session_id.to_string(),
        tool_call_id: tool_call_id.to_string(),
        message: message.to_string(),
    };
    if let Err(err) = peer.notify::<ToolProgress>(&params) {
        tracing::debug!("tool.progress dropped: {err}");
    }
}
