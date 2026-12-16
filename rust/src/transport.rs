//! Transports carry protocol frames unchanged, one JSON-RPC message per
//! frame: WebSocket over TCP (`ws://`, `wss://`) or a Unix socket
//! (`unix:///path.sock`), and in-process pairs.

use futures_util::{SinkExt, StreamExt};
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::protocol::CloseFrame;
use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;
use tokio_tungstenite::tungstenite::{Message, protocol::WebSocketConfig};

use crate::error::{Error, Result};

/// Largest frame accepted on any transport (8 MiB, the platform's control frame limit).
pub const MAX_FRAME_BYTES: usize = 8 << 20;

/// The protocols a client offers, newest first.
pub const DEFAULT_PROTOCOLS: [&str; 2] = ["bma.executor.v1.1", "bma.executor.v1"];

/// What a connection delivers.
#[derive(Debug, Clone, PartialEq)]
pub enum Inbound {
    /// One text frame.
    Frame(String),
    /// The peer closed (or the connection broke: 1006).
    Closed(u16, String),
}

#[derive(Debug)]
pub(crate) enum Outbound {
    Frame(String),
    Close(u16, String),
}

/// One open, message-oriented channel.
#[derive(Debug)]
pub struct Conn {
    protocol: String,
    pub(crate) tx: mpsc::UnboundedSender<Outbound>,
    pub(crate) rx: mpsc::UnboundedReceiver<Inbound>,
}

impl Conn {
    /// The negotiated subprotocol, e.g. `bma.executor.v1.1`.
    pub fn protocol(&self) -> &str {
        &self.protocol
    }

    /// Sends one frame.
    pub fn send(&self, frame: String) -> Result<()> {
        self.tx
            .send(Outbound::Frame(frame))
            .map_err(|_| Error::NotConnected)
    }

    /// Receives the next frame; `Closed` is the last item.
    pub async fn recv(&mut self) -> Inbound {
        self.rx
            .recv()
            .await
            .unwrap_or(Inbound::Closed(1006, "connection lost".into()))
    }

    /// Closes with a WebSocket close code.
    pub fn close(&self, code: u16, reason: &str) {
        let _ = self.tx.send(Outbound::Close(code, reason.to_string()));
    }
}

/// Two connected in-process ends (tests, an executor and a harness in one process).
pub fn in_process_pair(protocol: &str) -> (Conn, Conn) {
    let (a_tx, a_out) = mpsc::unbounded_channel::<Outbound>();
    let (b_tx, b_out) = mpsc::unbounded_channel::<Outbound>();
    let (a_in_tx, a_in) = mpsc::unbounded_channel::<Inbound>();
    let (b_in_tx, b_in) = mpsc::unbounded_channel::<Inbound>();
    tokio::spawn(pipe(a_out, b_in_tx.clone(), a_in_tx.clone()));
    tokio::spawn(pipe(b_out, a_in_tx, b_in_tx));
    let a = Conn {
        protocol: protocol.to_string(),
        tx: a_tx,
        rx: a_in,
    };
    let b = Conn {
        protocol: protocol.to_string(),
        tx: b_tx,
        rx: b_in,
    };
    (a, b)
}

/// Forwards one end's frames to the other; a close reaches both ends.
async fn pipe(
    mut out: mpsc::UnboundedReceiver<Outbound>,
    peer: mpsc::UnboundedSender<Inbound>,
    own: mpsc::UnboundedSender<Inbound>,
) {
    while let Some(message) = out.recv().await {
        match message {
            Outbound::Frame(frame) => {
                if peer.send(Inbound::Frame(frame)).is_err() {
                    break;
                }
            }
            Outbound::Close(code, reason) => {
                let _ = peer.send(Inbound::Closed(code, reason.clone()));
                let _ = own.send(Inbound::Closed(code, reason));
                return;
            }
        }
    }
    let _ = peer.send(Inbound::Closed(1006, "peer gone".into()));
}

/// Dials a WebSocket channel: `ws://` / `wss://`, or `unix:///path.sock`
/// (the same WebSocket upgrade over a Unix socket). The token goes in
/// `Authorization: Bearer`.
pub async fn dial_websocket(url: &str, token: &str, protocols: &[&str]) -> Result<Conn> {
    let parsed =
        url::Url::parse(url).map_err(|err| Error::Config(format!("channel URL {url}: {err}")))?;
    let target = match parsed.scheme() {
        "ws" | "wss" => url.to_string(),
        "unix" => {
            let query = parsed.query().map(|q| format!("?{q}")).unwrap_or_default();
            format!("ws://localhost/v1/executors/channel{query}")
        }
        other => {
            return Err(Error::Config(format!(
                "channel URL scheme {other} is not ws, wss or unix"
            )));
        }
    };
    let mut request = target
        .into_client_request()
        .map_err(|err| Error::Transport(err.to_string()))?;
    let headers = request.headers_mut();
    let protocol_list = HeaderValue::from_str(&protocols.join(", "))
        .map_err(|err| Error::Config(err.to_string()))?;
    headers.insert("Sec-WebSocket-Protocol", protocol_list);
    if !token.is_empty() {
        let mut bearer = HeaderValue::from_str(&format!("Bearer {token}"))
            .map_err(|err| Error::Config(err.to_string()))?;
        bearer.set_sensitive(true);
        headers.insert("Authorization", bearer);
    }
    let mut config = WebSocketConfig::default();
    config.max_message_size = Some(MAX_FRAME_BYTES);
    config.max_frame_size = Some(MAX_FRAME_BYTES);
    if parsed.scheme() == "unix" {
        #[cfg(unix)]
        {
            let stream = tokio::net::UnixStream::connect(parsed.path())
                .await
                .map_err(|err| Error::Transport(format!("dial {url}: {err}")))?;
            let (socket, response) =
                tokio_tungstenite::client_async_with_config(request, stream, Some(config))
                    .await
                    .map_err(|err| Error::Transport(format!("dial {url}: {err}")))?;
            return Ok(spawn_socket(socket, subprotocol(&response)));
        }
        #[cfg(not(unix))]
        return Err(Error::Config(
            "unix:// channels need a Unix platform".into(),
        ));
    }
    let (socket, response) =
        tokio_tungstenite::connect_async_with_config(request, Some(config), false)
            .await
            .map_err(|err| Error::Transport(format!("dial {url}: {err}")))?;
    Ok(spawn_socket(socket, subprotocol(&response)))
}

fn subprotocol(response: &tokio_tungstenite::tungstenite::handshake::client::Response) -> String {
    response
        .headers()
        .get("Sec-WebSocket-Protocol")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
        .to_string()
}

fn spawn_socket<S>(socket: tokio_tungstenite::WebSocketStream<S>, protocol: String) -> Conn
where
    S: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin + Send + 'static,
{
    let (out_tx, mut out_rx) = mpsc::unbounded_channel::<Outbound>();
    let (in_tx, in_rx) = mpsc::unbounded_channel::<Inbound>();
    let (mut sink, mut stream) = socket.split();
    tokio::spawn(async move {
        loop {
            tokio::select! {
                outbound = out_rx.recv() => match outbound {
                    Some(Outbound::Frame(frame)) => {
                        if sink.send(Message::text(frame)).await.is_err() {
                            let _ = in_tx.send(Inbound::Closed(1006, "write failed".into()));
                            return;
                        }
                    }
                    Some(Outbound::Close(code, reason)) => {
                        let frame = CloseFrame { code: CloseCode::from(code), reason: reason.clone().into() };
                        let _ = sink.send(Message::Close(Some(frame))).await;
                        let _ = in_tx.send(Inbound::Closed(code, reason));
                        return;
                    }
                    None => {
                        let _ = sink.close().await;
                        return;
                    }
                },
                inbound = stream.next() => match inbound {
                    Some(Ok(Message::Text(text))) => {
                        let _ = in_tx.send(Inbound::Frame(text.to_string()));
                    }
                    Some(Ok(Message::Binary(bytes))) => {
                        let _ = in_tx.send(Inbound::Frame(String::from_utf8_lossy(&bytes).into_owned()));
                    }
                    Some(Ok(Message::Close(frame))) => {
                        let (code, reason) = frame
                            .map(|f| (u16::from(f.code), f.reason.to_string()))
                            .unwrap_or((1005, String::new()));
                        let _ = in_tx.send(Inbound::Closed(code, reason));
                        return;
                    }
                    Some(Ok(_)) => {}
                    Some(Err(err)) => {
                        let _ = in_tx.send(Inbound::Closed(1006, err.to_string()));
                        return;
                    }
                    None => {
                        let _ = in_tx.send(Inbound::Closed(1006, "connection lost".into()));
                        return;
                    }
                },
            }
        }
    });
    Conn {
        protocol,
        tx: out_tx,
        rx: in_rx,
    }
}
