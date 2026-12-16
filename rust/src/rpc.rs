//! JSON-RPC 2.0 over one [`Conn`], shared by the executor and harness ends,
//! and the traits the generated method table implements.

use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde::Serialize;
use serde::de::DeserializeOwned;
use serde_json::{Value, json};
use tokio::sync::{mpsc, oneshot};

use crate::error::{Error, Result, RpcError, code};
use crate::transport::{Conn, Inbound, Outbound};

/// Who sends a method.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Direction {
    /// The harness (the platform or a local brain) sends it to the executor.
    HarnessToExecutor,
    /// The executor sends it to the harness.
    ExecutorToHarness,
    /// Either end.
    Both,
}

/// A request of the protocol: its name, direction, params and result types.
pub trait Method {
    /// The JSON-RPC method name.
    const NAME: &'static str;
    /// Who sends it.
    const DIRECTION: Direction;
    /// The params object.
    type Params: Serialize + DeserializeOwned + Send + 'static;
    /// The result.
    type Result: Serialize + DeserializeOwned + Send + 'static;
}

/// A notification of the protocol (no response).
pub trait Notification {
    /// The JSON-RPC method name.
    const NAME: &'static str;
    /// Who sends it.
    const DIRECTION: Direction;
    /// The params object.
    type Params: Serialize + DeserializeOwned + Send + 'static;
}

/// A tool of `tool.call`: its name and input type.
pub trait Tool {
    /// The tool name in `tool.call`.
    const NAME: &'static str;
    /// The `input` of `tool.call`.
    type Input: DeserializeOwned + Send + 'static;
}

/// A boxed future of a request handler's answer.
pub type Answer = Pin<Box<dyn Future<Output = std::result::Result<Value, RpcError>> + Send>>;

/// Serves the requests and notifications the peer sends.
pub trait Handler: Send + Sync + 'static {
    /// Answers a request; an `RpcError` becomes the JSON-RPC error.
    fn request(&self, method: String, params: Value) -> Answer;
    /// Handles a notification.
    fn notification(&self, method: String, params: Value);
}

type Pending = Arc<Mutex<HashMap<String, oneshot::Sender<std::result::Result<Value, RpcError>>>>>;

/// One end of a JSON-RPC connection. Cloning shares the connection.
#[derive(Clone)]
pub struct Peer {
    tx: mpsc::UnboundedSender<Outbound>,
    pending: Pending,
    next_id: Arc<AtomicU64>,
    id_prefix: &'static str,
    timeout: Duration,
    protocol: Arc<str>,
}

impl std::fmt::Debug for Peer {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Peer")
            .field("protocol", &self.protocol)
            .finish_non_exhaustive()
    }
}

/// Encodes a handler's answer as a response frame.
fn response(id: &Value, answer: std::result::Result<Value, RpcError>) -> String {
    match answer {
        Ok(result) => json!({"jsonrpc": "2.0", "id": id, "result": result}),
        Err(error) => json!({"jsonrpc": "2.0", "id": id, "error": error}),
    }
    .to_string()
}

impl Peer {
    /// Serves `conn` with `handler` until it closes; the returned task ends
    /// with the close code and reason.
    pub fn start(
        conn: Conn,
        handler: Arc<dyn Handler>,
        id_prefix: &'static str,
        timeout: Duration,
    ) -> (Peer, tokio::task::JoinHandle<(u16, String)>) {
        let protocol: Arc<str> = Arc::from(conn.protocol());
        let Conn { tx, mut rx, .. } = conn;
        let peer = Peer {
            tx,
            pending: Arc::default(),
            next_id: Arc::default(),
            id_prefix,
            timeout,
            protocol,
        };
        let reader = peer.clone();
        let task = tokio::spawn(async move {
            loop {
                let frame = match rx.recv().await {
                    Some(Inbound::Frame(frame)) => frame,
                    Some(Inbound::Closed(code, reason)) => {
                        reader.fail_pending();
                        return (code, reason);
                    }
                    None => {
                        reader.fail_pending();
                        return (1006, "connection lost".to_string());
                    }
                };
                reader.on_frame(&frame, &handler);
            }
        });
        (peer, task)
    }

    /// The negotiated subprotocol.
    pub fn protocol(&self) -> &str {
        &self.protocol
    }

    fn on_frame(&self, frame: &str, handler: &Arc<dyn Handler>) {
        let Ok(message) = serde_json::from_str::<Value>(frame) else {
            let _ = self.tx.send(Outbound::Frame(response(
                &Value::String(String::new()),
                Err(RpcError::new(code::PARSE_ERROR, "parse_error")),
            )));
            return;
        };
        let id = message.get("id").filter(|id| !id.is_null()).cloned();
        let method = message
            .get("method")
            .and_then(Value::as_str)
            .map(str::to_string);
        let params = message
            .get("params")
            .cloned()
            .unwrap_or(Value::Object(Default::default()));
        match (method, id) {
            (Some(method), Some(id)) => {
                let answer = handler.request(method, params);
                let tx = self.tx.clone();
                tokio::spawn(async move {
                    let _ = tx.send(Outbound::Frame(response(&id, answer.await)));
                });
            }
            (Some(method), None) => handler.notification(method, params),
            (None, Some(id)) => {
                let key = match &id {
                    Value::String(s) => s.clone(),
                    other => other.to_string(),
                };
                let Some(waiter) = self.pending.lock().unwrap().remove(&key) else {
                    return;
                };
                let outcome = match message.get("error") {
                    Some(error) => {
                        Err(serde_json::from_value(error.clone()).unwrap_or_else(|_| {
                            RpcError::new(code::INTERNAL_ERROR, error.to_string())
                        }))
                    }
                    None => Ok(message.get("result").cloned().unwrap_or(Value::Null)),
                };
                let _ = waiter.send(outcome);
            }
            (None, None) => {}
        }
    }

    fn fail_pending(&self) {
        self.pending.lock().unwrap().clear();
    }

    /// Sends a request and waits for its result, up to the request timeout.
    pub async fn call<M: Method>(&self, params: &M::Params) -> Result<M::Result> {
        let result = self
            .call_raw(M::NAME, serde_json::to_value(params)?, self.timeout)
            .await?;
        Ok(serde_json::from_value(result)?)
    }

    /// Sends a request by name and waits up to `timeout`.
    pub async fn call_raw(&self, method: &str, params: Value, timeout: Duration) -> Result<Value> {
        let id = format!(
            "{}{}",
            self.id_prefix,
            self.next_id.fetch_add(1, Ordering::Relaxed) + 1
        );
        let (waiter, answer) = oneshot::channel();
        self.pending.lock().unwrap().insert(id.clone(), waiter);
        let frame =
            json!({"jsonrpc": "2.0", "id": id, "method": method, "params": params}).to_string();
        if self.tx.send(Outbound::Frame(frame)).is_err() {
            self.pending.lock().unwrap().remove(&id);
            return Err(Error::NotConnected);
        }
        match tokio::time::timeout(timeout, answer).await {
            Ok(Ok(Ok(result))) => Ok(result),
            Ok(Ok(Err(error))) => Err(Error::Rpc(error)),
            Ok(Err(_)) => Err(Error::NotConnected),
            Err(_) => {
                self.pending.lock().unwrap().remove(&id);
                Err(Error::Timeout(method.to_string()))
            }
        }
    }

    /// Sends a notification.
    pub fn notify<N: Notification>(&self, params: &N::Params) -> Result<()> {
        self.notify_raw(N::NAME, serde_json::to_value(params)?)
    }

    /// Sends a notification by name.
    pub fn notify_raw(&self, method: &str, params: Value) -> Result<()> {
        let frame = json!({"jsonrpc": "2.0", "method": method, "params": params}).to_string();
        self.tx
            .send(Outbound::Frame(frame))
            .map_err(|_| Error::NotConnected)
    }

    /// Closes the connection with a WebSocket close code.
    pub fn close(&self, code: u16, reason: &str) {
        let _ = self.tx.send(Outbound::Close(code, reason.to_string()));
    }
}

/// Decodes a request's params into `M::Params`, or answers `invalid_params`.
pub fn params<P: DeserializeOwned>(
    method: &str,
    params: Value,
) -> std::result::Result<P, RpcError> {
    serde_json::from_value(params).map_err(|err| {
        RpcError::new(
            code::INVALID_PARAMS,
            format!("invalid {method} params: {err}"),
        )
    })
}

/// Encodes a handler's result.
pub fn result<R: Serialize>(result: R) -> std::result::Result<Value, RpcError> {
    serde_json::to_value(result).map_err(|err| RpcError::new(code::INTERNAL_ERROR, err.to_string()))
}
