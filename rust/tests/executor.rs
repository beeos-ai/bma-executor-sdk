//! The executor end against a scripted harness on a local WebSocket.

use std::time::Duration;

use bma_executor_sdk::{BashResult, Error, ExecutorClient, ToolOutput, code, tool, types};
use futures_util::{SinkExt, StreamExt};
use serde_json::{Value, json};
use tokio::net::{TcpListener, TcpStream};
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::protocol::CloseFrame;
use tokio_tungstenite::{WebSocketStream, accept_hdr_async};

type Socket = WebSocketStream<TcpStream>;

fn info() -> types::ExecutorInfo {
    types::ExecutorInfo {
        name: "rust-test".into(),
        os: "linux".into(),
        arch: "x86_64".into(),
        version: "0.0.0-dev".into(),
        labels: None,
    }
}

/// Accepts one connection, checks the bearer token and echoes bma.executor.v1.1.
async fn accept(listener: &TcpListener) -> Socket {
    let (stream, _) = listener.accept().await.unwrap();
    accept_hdr_async(stream, |request: &Request, mut response: Response| {
        assert_eq!(
            request.headers().get("authorization").unwrap(),
            "Bearer tok"
        );
        response.headers_mut().insert(
            "Sec-WebSocket-Protocol",
            HeaderValue::from_static("bma.executor.v1.1"),
        );
        Ok(response)
    })
    .await
    .unwrap()
}

async fn read(socket: &mut Socket) -> Value {
    loop {
        match socket.next().await.unwrap().unwrap() {
            Message::Text(text) => return serde_json::from_str(&text).unwrap(),
            Message::Close(_) => panic!("closed"),
            _ => {}
        }
    }
}

async fn send(socket: &mut Socket, message: Value) {
    socket
        .send(Message::text(message.to_string()))
        .await
        .unwrap();
}

/// Answers executor.register and returns its params.
async fn register(socket: &mut Socket) -> Value {
    let request = read(socket).await;
    assert_eq!(request["method"], "executor.register");
    send(
        socket,
        json!({"jsonrpc": "2.0", "id": request["id"], "result": {
            "executor_id": "exec_1", "connection_id": "conn_1", "server_time": "2026-12-17T00:00:00Z",
            "heartbeat_interval_ms": 60000, "lease_ttl_ms": 120000, "max_control_frame_bytes": 65536,
            "max_mcp_frame_bytes": 1048576, "drain": false, "protocol": "bma.executor.v1.1"
        }}),
    )
    .await;
    request["params"].clone()
}

fn client(listener: &TcpListener) -> ExecutorClient {
    let url = format!(
        "ws://{}/v1/executors/channel",
        listener.local_addr().unwrap()
    );
    ExecutorClient::builder(info())
        .harness_url(url, "tok")
        .request_timeout(Duration::from_secs(5))
        .build()
        .unwrap()
}

#[tokio::test]
async fn registers_runs_a_tool_call_and_reports_its_result() {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let client = client(&listener);
    client.handle_tool::<tool::Bash, _, _>(|input, context| async move {
        assert_eq!(context.session_id(), "ses_1");
        Ok(ToolOutput::from(BashResult {
            stdout: format!("ran {}", input.command),
            ..Default::default()
        }))
    });
    let harness = tokio::spawn(async move {
        let mut socket = accept(&listener).await;
        let params = register(&mut socket).await;
        assert_eq!(params["protocol"], "bma.executor.v1.1");
        assert_eq!(params["capabilities"]["shell"]["enabled"], true);
        assert_eq!(params["capabilities"]["files"]["enabled"], false);
        let call = json!({"jsonrpc": "2.0", "id": "srv_1", "method": "tool.call", "params": {
            "session_id": "ses_1", "tool_call_id": "call_1", "tool": "bash", "input": {"command": "echo hi"}
        }});
        send(&mut socket, call.clone()).await;
        let ack = read(&mut socket).await;
        assert_eq!(ack["id"], "srv_1");
        assert_eq!(ack["result"]["accepted"], true);
        // A resent call is acknowledged and not run again.
        send(&mut socket, json!({"jsonrpc": "2.0", "id": "srv_2", "method": "tool.call", "params": call["params"]})).await;
        let mut result = None;
        while result.is_none() {
            let frame = read(&mut socket).await;
            if frame["method"] == "tool.result" {
                result = Some(frame);
            } else {
                assert_eq!(frame["id"], "srv_2");
                assert_eq!(frame["result"]["accepted"], true);
            }
        }
        let result = result.unwrap();
        let params = &result["params"];
        assert_eq!(params["tool_call_id"], "call_1");
        assert_eq!(params["outcome"], "succeeded");
        assert_eq!(params["content"][0]["text"], "ran echo hi");
        assert_eq!(params["content"][1]["text"], "exit_code: 0");
        send(
            &mut socket,
            json!({"jsonrpc": "2.0", "id": result["id"], "result": {"accepted": true}}),
        )
        .await;
        send(
            &mut socket,
            json!({"jsonrpc": "2.0", "method": "executor.close", "params": {"reason": "done"}}),
        )
        .await;
        // Keep the socket until the client closes it.
        while let Some(Ok(message)) = socket.next().await {
            if let Message::Close(_) = message {
                break;
            }
        }
    });
    let registered = client.start().await.unwrap();
    assert_eq!(registered.executor_id, "exec_1");
    tokio::time::timeout(Duration::from_secs(10), client.wait_closed())
        .await
        .unwrap()
        .unwrap();
    harness.await.unwrap();
}

#[tokio::test]
async fn a_tool_without_handler_is_capability_unavailable() {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let client = client(&listener);
    let harness = tokio::spawn(async move {
        let mut socket = accept(&listener).await;
        register(&mut socket).await;
        send(&mut socket, json!({"jsonrpc": "2.0", "id": "srv_1", "method": "tool.call", "params": {
            "session_id": "ses_1", "tool_call_id": "call_1", "tool": "read", "input": {"path": "/etc/hosts"}
        }}))
        .await;
        let answer = read(&mut socket).await;
        assert_eq!(answer["error"]["code"], code::CAPABILITY_UNAVAILABLE);
        assert_eq!(answer["error"]["data"]["capability"], "tool:read");
        // An unregistered gated method names its capability too.
        send(
            &mut socket,
            json!({"jsonrpc": "2.0", "id": "srv_2", "method": "process.list", "params": {}}),
        )
        .await;
        let answer = read(&mut socket).await;
        assert_eq!(answer["error"]["code"], code::CAPABILITY_UNAVAILABLE);
        assert_eq!(answer["error"]["data"]["capability"], "process.enabled");
        socket
            .send(Message::Close(Some(CloseFrame {
                code: 4004.into(),
                reason: "replaced".into(),
            })))
            .await
            .unwrap();
    });
    client.start().await.unwrap();
    let err = tokio::time::timeout(Duration::from_secs(10), client.wait_closed())
        .await
        .unwrap()
        .unwrap_err();
    assert!(matches!(*err, Error::Closed { code: 4004, .. }), "{err}");
    harness.await.unwrap();
}

#[tokio::test]
async fn session_assign_and_stop_track_active_sessions() {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let client = client(&listener);
    let (seen_tx, seen_rx) = tokio::sync::oneshot::channel::<Vec<String>>();
    let observer = client.clone();
    let harness = tokio::spawn(async move {
        let mut socket = accept(&listener).await;
        register(&mut socket).await;
        send(
            &mut socket,
            json!({"jsonrpc": "2.0", "id": "srv_1", "method": "session.assign", "params": {
                "session_id": "ses_9", "work_id": "ses_9", "environment_id": "env_1",
                "lease": {"token": "l", "fencing_token": 1}
            }}),
        )
        .await;
        let answer = read(&mut socket).await;
        assert_eq!(answer["result"]["accepted"], true);
        let _ = seen_tx.send(observer.active_sessions());
        send(
            &mut socket,
            json!({"jsonrpc": "2.0", "id": "srv_2", "method": "session.stop", "params": {
                "session_id": "ses_9", "reason": "done"
            }}),
        )
        .await;
        let answer = read(&mut socket).await;
        assert_eq!(answer["result"]["stopped"], true);
        observer.stop("test done");
    });
    client.start().await.unwrap();
    assert_eq!(seen_rx.await.unwrap(), ["ses_9"]);
    tokio::time::timeout(Duration::from_secs(10), client.wait_closed())
        .await
        .unwrap()
        .unwrap();
    assert!(client.active_sessions().is_empty());
    harness.await.unwrap();
}
