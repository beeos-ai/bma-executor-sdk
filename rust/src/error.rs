//! Errors.

use std::fmt;

use serde::{Deserialize, Serialize};

/// The result of the SDK's calls.
pub type Result<T, E = Error> = std::result::Result<T, E>;

/// JSON-RPC error codes of the protocol.
pub mod code {
    /// Invalid JSON.
    pub const PARSE_ERROR: i64 = -32700;
    /// Not JSON-RPC 2.0, or a second register.
    pub const INVALID_REQUEST: i64 = -32600;
    /// Unknown method.
    pub const METHOD_NOT_FOUND: i64 = -32601;
    /// Validation failure, including limits.
    pub const INVALID_PARAMS: i64 = -32602;
    /// A peer error.
    pub const INTERNAL_ERROR: i64 = -32603;
    /// Bad credential.
    pub const UNAUTHORIZED: i64 = -32000;
    /// Tenant or policy denial.
    pub const FORBIDDEN: i64 = -32001;
    /// Not found (also across tenants).
    pub const NOT_FOUND: i64 = -32002;
    /// Lease or fencing token invalid.
    pub const LEASE_EXPIRED: i64 = -32003;
    /// Deadline exceeded.
    pub const TIMEOUT: i64 = -32004;
    /// Canceled by the peer.
    pub const CANCELED: i64 = -32005;
    /// Frame over the limit.
    pub const PAYLOAD_TOO_LARGE: i64 = -32006;
    /// Session not assigned or ended.
    pub const SESSION_NOT_ACTIVE: i64 = -32007;
    /// An MCP server failed.
    pub const MCP_UNAVAILABLE: i64 = -32008;
    /// Over capacity; retry with backoff.
    pub const EXECUTOR_BUSY: i64 = -32009;
    /// Protocol version mismatch.
    pub const UNSUPPORTED_PROTOCOL: i64 = -32010;
    /// A resource is unavailable.
    pub const RESOURCE_UNAVAILABLE: i64 = -32011;
    /// The peer did not advertise the capability (`data.capability`).
    pub const CAPABILITY_UNAVAILABLE: i64 = -32012;
    /// Conflicting state (`data.reason`).
    pub const CONFLICT: i64 = -32013;
}

/// A JSON-RPC error object: a definite answer of the peer.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct RpcError {
    /// One of [`code`].
    pub code: i64,
    /// A short message.
    pub message: String,
    /// `retryable`, `detail`, `capability`, `reason`, ...
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub data: Option<serde_json::Value>,
}

impl RpcError {
    /// An error without data.
    pub fn new(code: i64, message: impl Into<String>) -> Self {
        RpcError {
            code,
            message: message.into(),
            data: None,
        }
    }

    /// An error with data.
    pub fn with_data(code: i64, message: impl Into<String>, data: serde_json::Value) -> Self {
        RpcError {
            code,
            message: message.into(),
            data: Some(data),
        }
    }

    /// `data.retryable`, when the peer set it.
    pub fn retryable(&self) -> Option<bool> {
        self.data.as_ref()?.get("retryable")?.as_bool()
    }
}

impl fmt::Display for RpcError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{} ({})", self.message, self.code)
    }
}

impl std::error::Error for RpcError {}

/// Why a call or the client failed.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// The peer answered with a JSON-RPC error.
    #[error("rpc error: {0}")]
    Rpc(RpcError),
    /// No answer within the request timeout: the request may or may not have taken effect.
    #[error("{0} timed out")]
    Timeout(String),
    /// There is no open connection.
    #[error("not connected")]
    NotConnected,
    /// The channel closed with a WebSocket close code.
    #[error("channel closed: {code} {reason}")]
    Closed {
        /// The close code, e.g. 4004 when a newer connection replaced this one.
        code: u16,
        /// The close reason.
        reason: String,
    },
    /// The token endpoint rejected the credential (401 or 403); retrying cannot help.
    #[error("executor credential rejected ({status}): {message}")]
    CredentialRejected {
        /// The HTTP status.
        status: u16,
        /// The response.
        message: String,
    },
    /// The platform refused the registration several times in a row (a configuration error).
    #[error("executor registration refused {attempts} times in a row: {cause}")]
    RegistrationRefused {
        /// Refusals in a row.
        attempts: u32,
        /// The last refusal.
        cause: String,
    },
    /// The configured maximum of reconnect attempts failed.
    #[error("executor reconnect attempts exhausted: {0}")]
    ReconnectExhausted(String),
    /// The client was stopped.
    #[error("executor client stopped")]
    Stopped,
    /// Dialing, the token exchange or the transport failed.
    #[error("transport: {0}")]
    Transport(String),
    /// A frame or result did not match the contract's type.
    #[error("invalid message: {0}")]
    Decode(#[from] serde_json::Error),
    /// The client is not configured correctly.
    #[error("configuration: {0}")]
    Config(String),
}

impl From<RpcError> for Error {
    fn from(err: RpcError) -> Self {
        Error::Rpc(err)
    }
}

impl Error {
    /// Whether a tool.result that failed with this error should be sent again.
    pub fn retryable(&self) -> bool {
        match self {
            Error::Rpc(rpc) => rpc
                .retryable()
                .unwrap_or(rpc.code == code::EXECUTOR_BUSY || rpc.code == code::TIMEOUT),
            Error::NotConnected | Error::Timeout(_) => true,
            _ => false,
        }
    }
}
