# bma-executor-sdk (Rust)

Rust SDK of the BMA executor protocol `bma.executor.v1.1` (and `v1`): connect
a machine or your own process to BMA as an executor (a "hand") that answers
tool calls and session requests. The protocol types and the method table are
generated from the contract snapshot
[`contracts/bma/executor`](../contracts/bma/executor); the runtime (JSON-RPC,
WebSocket and Unix-socket transports, the executor client) is this crate.
See the [protocol reference](../docs/executor/protocol-reference.md) for the
protocol itself.

```toml
[dependencies]
bma-executor-sdk = "1"
tokio = { version = "1", features = ["macros", "rt-multi-thread"] }
```

Rust 1.85 or newer, Tokio.

## An executor

```rust,no_run
use bma_executor_sdk::{BashResult, ExecutorClient, ToolOutput, tool, types};

# async fn run() -> Result<(), Box<dyn std::error::Error>> {
let client = ExecutorClient::builder(types::ExecutorInfo {
    name: "my-executor".into(),
    os: "linux".into(),
    arch: "arm64".into(),
    version: "0.1.0".into(),
    labels: None,
})
.environment(std::env::var("BMA_ENVIRONMENT_ID")?, std::env::var("BMA_ENVIRONMENT_KEY")?)
.build()?;

// One typed handler per tool; only tools with a handler are advertised.
client.handle_tool::<tool::Bash, _, _>(|input, _context| async move {
    Ok(ToolOutput::from(BashResult { stdout: format!("would run {}", input.command), ..Default::default() }))
});

let registered = client.start().await?;
println!("registered as {}", registered.executor_id);
client.wait_closed().await?;
# Ok(())
# }
```

A runnable version is [`examples/bash_executor.rs`](examples/bash_executor.rs).

| Connect as | Builder | Token exchange |
| --- | --- | --- |
| An environment executor | `.environment(environment_id, environment_key)` | `POST /v1/environments/{id}/token` |
| A machine-scoped executor | `.machine(machine_id, daemon_token)` (id defaults to `BMA_MACHINE_ID`) | `POST /v1/machines/{id}/token` |
| A harness reached directly | `.harness_url("ws://127.0.0.1:…" or "unix:///path.sock", token)` | none |

`.base_url(...)` sets the executor origin (default `https://executor.beeos.ai`).

## What the client does

- **Register and heartbeat.** `start()` exchanges the credential for a token,
  opens the control channel (subprotocol `bma.executor.v1.1`, else `v1`),
  sends `executor.register` with the capabilities and, on a reconnect,
  `resume` (executor id, last connection id, active sessions). Heartbeats
  follow `heartbeat_interval_ms`; a heartbeat without an answer closes the
  connection so it reconnects.
- **Token refresh.** At 70 % of the token's lifetime it sends
  `executor.token.refresh` with a fresh token; a harness without the method
  closes with 4001 at expiry and the client reconnects.
- **Reconnect.** Every close except 4003 and 4004 reconnects with backoff from
  1 s doubling to 60 s with jitter, until `stop()` or an optional maximum of
  attempts. A token endpoint answer of 401 or 403 ends the client
  (`Error::CredentialRejected`); 3 refused registrations in a row end it
  (`Error::RegistrationRefused`). `wait_closed()` returns how it ended.
- **Tool calls.** A `tool.call` is acknowledged at once and run once per
  `tool_call_id` (a resent call is acknowledged and ignored). The handler's
  future is dropped when `tool.cancel` arrives, its `deadline_ms` passes or
  the client stops; the result is `canceled`. `tool.result` is sent once per
  id and retried on retryable errors with backoff. A tool without a handler
  answers `-32012 capability_unavailable` with `data.capability = "tool:<name>"`.
- **Sessions and drain.** `session.assign` and `session.stop` keep the active
  sessions (sent with heartbeats and `resume`); while draining, new sessions
  are refused. `session_ready` and `session_ended` report the session's state.
- **Other requests.** `on_request::<methods::ProcessStart, _, _>(...)` serves
  any harness-to-executor request with the contract's types (`process.*`,
  `terminal.*`, `skill.install`, `workspace.backup`; also hooks for
  `session.assign`, `session.stop` and `executor.drain`). An unregistered
  method behind a capability answers `capability_unavailable`.
- `call::<M>(params)` and `notify::<N>(params)` send any executor-to-harness
  method; `rpc::Peer` and `transport` are the JSON-RPC and transport layers on
  their own.

The harness end and the agent capability (`turn.*`) are in the Go,
TypeScript and Python SDKs; the Rust SDK has the executor end.

## Tool results

| Handler returns | `tool.result` |
| --- | --- |
| `Ok(ToolOutput::Text(..))`, `Content(..)` | outcome `succeeded` |
| `Ok(ToolOutput::Bash(BashResult))` | stdout, stderr, `exit_code: N`; output over 48 KiB is cut to Core's preview |
| `Ok(ToolOutput::Full { is_error: true, .. })` or `Err(ToolError::Model(..))` | `succeeded` with `is_error: true` (the model sees the error) |
| `Err(ToolError::Failed(..))`, an input that does not match the tool's type | `failed` |
| canceled, deadline, stop | `canceled` |

## Development

`src/generated/` comes from [`tools/rsgen.py`](../tools/rsgen.py) (run by CI
with no diff allowed); never edit it by hand.

```bash
python3 tools/rsgen.py   # from the repository root
cargo fmt --check
cargo clippy --all-targets -- -D warnings
cargo test
```
