#![doc = include_str!("../README.md")]

#[macro_use]
mod support;

mod client;
mod error;
pub mod rpc;
mod tools;
pub mod transport;
#[rustfmt::skip]
#[path = "generated/methods.rs"]
pub mod methods;
#[rustfmt::skip]
#[path = "generated/types.rs"]
pub mod types;

pub use crate::client::{
    ConnectionState, DEFAULT_BASE_URL, DEFAULT_RECONNECT_BASE_DELAY, DEFAULT_REQUEST_TIMEOUT,
    DEFAULT_TOOL_RESULT_ATTEMPTS, ExecutorClient, ExecutorClientBuilder, MACHINE_ID_ENV,
};
pub use crate::error::{Error, Result, RpcError, code};
pub use crate::methods::tools as tool;
pub use crate::tools::{BashResult, INLINE_RESULT_BYTES, ToolContext, ToolError, ToolOutput, text};
