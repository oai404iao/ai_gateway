mod dialer;
mod upload;

use base64::{Engine as _, engine::general_purpose::STANDARD};
use bytes::Bytes;
use futures_util::FutureExt;
use http::{HeaderName, HeaderValue, Request, StatusCode, Uri};
use http_body_util::{BodyExt, Empty, combinators::UnsyncBoxBody};
use hyper::client::conn::http1;
use hyper_util::rt::TokioIo;
use rustix::event::{PollFd, PollFlags, Timespec, poll};
use serde::{Deserialize, Serialize};
use std::{
    collections::VecDeque,
    io,
    os::unix::fs::PermissionsExt,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::{Duration, SystemTime},
};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::{
        UnixListener, UnixStream,
        unix::{OwnedReadHalf, OwnedWriteHalf},
    },
    time::{Instant, timeout},
};

const MAX_HEAD: usize = 1 << 20;
const IDLE_TIMEOUT: Duration = Duration::from_secs(90);
type Body = UnsyncBoxBody<Bytes, io::Error>;
type Pool = Arc<Mutex<VecDeque<Idle>>>;
#[derive(PartialEq, Eq)]
struct Key {
    scheme: http::uri::Scheme,
    authority: http::uri::Authority,
    proxy: Option<dialer::Proxy>,
    scope: String,
}
struct Idle {
    key: Key,
    since: Instant,
    conn: Connection,
}
struct Connection {
    tracker: upload::Tracker,
    sender: http1::SendRequest<Body>,
    driver: tokio::task::JoinHandle<()>,
}
impl Drop for Connection {
    fn drop(&mut self) {
        self.driver.abort()
    }
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "PascalCase")]
struct Field {
    name: String,
    value: String,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Head {
    method: String,
    #[serde(rename = "URL")]
    url: String,
    headers: Vec<Field>,
    body: bool,
    #[serde(default)]
    fresh: bool,
    upload_idle: u64,
    connect: u64,
    head: u64,
    send_before_micros: Option<u64>,
    scope: String,
    proxy: Option<dialer::Proxy>,
}
#[derive(Serialize)]
#[serde(rename_all = "PascalCase")]
struct Reply<'a> {
    status: u16,
    headers: Vec<Field>,
    error: &'a str,
}

async fn reply(
    out: &mut OwnedWriteHalf,
    status: u16,
    headers: Vec<Field>,
    error: &str,
) -> io::Result<()> {
    let bytes = serde_json::to_vec(&Reply {
        status,
        headers,
        error,
    })?;
    if bytes.len() > MAX_HEAD {
        return Err(io::Error::other("oversized metadata"));
    }
    frame(out, &bytes).await
}
async fn frame(out: &mut OwnedWriteHalf, bytes: &[u8]) -> io::Result<()> {
    out.write_u32(bytes.len() as u32).await?;
    out.write_all(bytes).await
}

impl Head {
    fn request(self) -> Option<(Key, Request<()>)> {
        let uri = self.url.parse::<Uri>().ok()?;
        let scheme = uri.scheme()?.clone();
        if scheme != http::uri::Scheme::HTTP && scheme != http::uri::Scheme::HTTPS {
            return None;
        }
        let key = Key {
            scheme,
            authority: uri.authority()?.clone(),
            proxy: self.proxy,
            scope: self.scope,
        };
        let target = uri.path_and_query()?.as_str();
        let root_query;
        let target = if target.starts_with('?') {
            root_query = format!("/{target}");
            root_query.as_str()
        } else {
            target
        };
        let mut req = Request::builder()
            .method(self.method.as_str())
            .uri(target)
            .body(())
            .ok()?;
        for field in self.headers {
            let name = HeaderName::from_bytes(field.name.as_bytes()).ok()?;
            let value = HeaderValue::from_bytes(&STANDARD.decode(field.value).ok()?).ok()?;
            req.headers_mut().append(name, value);
        }
        // Hyper otherwise assumes an unknown-length GET has no body.
        if self.body && !req.headers().contains_key(http::header::CONTENT_LENGTH) {
            req.headers_mut().insert(
                http::header::TRANSFER_ENCODING,
                HeaderValue::from_static("chunked"),
            );
        }
        Some((key, req))
    }
}

async fn acquire(
    pool: &Pool,
    key: &Key,
    limit: Duration,
    fresh: bool,
) -> Result<Connection, dialer::DialError> {
    if !fresh {
        let mut idle = pool.lock().unwrap();
        idle.retain(|e| e.since.elapsed() < IDLE_TIMEOUT && !e.conn.sender.is_closed());
        if let Some(i) = idle
            .iter()
            .rposition(|entry| entry.key == *key && entry.conn.sender.is_ready())
        {
            return Ok(idle.remove(i).unwrap().conn);
        }
    }
    let tls = key.scheme == http::uri::Scheme::HTTPS;
    let port = key
        .authority
        .port_u16()
        .unwrap_or(if tls { 443 } else { 80 });
    let io = dialer::connect(key.authority.host(), port, tls, key.proxy.as_ref(), limit).await?;
    let tracker = upload::Tracker::default();
    let io = upload::TrackedIo(io, tracker.clone());
    let (sender, driver) = http1::handshake(TokioIo::new(io))
        .await
        .map_err(|_| dialer::DialError::Network)?;
    let driver = tokio::spawn(async move {
        let _ = driver.with_upgrades().await;
    });
    Ok(Connection {
        sender,
        driver,
        tracker,
    })
}

async fn exchange(
    head: Head,
    input: OwnedReadHalf,
    mut output: OwnedWriteHalf,
    pool: Pool,
    responded: &AtomicBool,
) -> io::Result<()> {
    let connect = Duration::from_nanos(head.connect);
    let wait = Duration::from_nanos(head.head);
    let send_before = head.send_before_micros;
    let fresh = head.fresh;
    let idle = Duration::from_nanos(head.upload_idle);
    let has_body = head.body;
    let Some((key, req)) = head.request() else {
        return reply(&mut output, 0, vec![], "not_sent").await;
    };
    frame(&mut output, b"c").await?;
    let mut conn = match timeout(connect, acquire(&pool, &key, connect, fresh)).await {
        Ok(Ok(conn)) => conn,
        Err(_) | Ok(Err(dialer::DialError::ConnectTimeout)) => {
            return reply(&mut output, 0, vec![], "connect_timeout").await;
        }
        Ok(Err(_)) => return reply(&mut output, 0, vec![], "connect_failed").await,
    };
    let mut reader = Some(input);
    let (done, mut flushed) = tokio::sync::oneshot::channel();
    *conn.tracker.lock().unwrap() = upload::Progress {
        end: !has_body,
        last: None,
        done: Some(done),
    };
    let body = if has_body {
        let length = req
            .headers()
            .get(http::header::CONTENT_LENGTH)
            .and_then(|v| v.to_str().ok()?.parse().ok());
        upload::body(reader.take().unwrap(), conn.tracker.clone(), length)
    } else {
        Empty::new().map_err(|never| match never {}).boxed_unsync()
    };
    let req = req.map(|_| body);
    if send_before.is_some_and(|micros| {
        SystemTime::now() >= SystemTime::UNIX_EPOCH + Duration::from_micros(micros)
    }) {
        return reply(&mut output, 0, vec![], "expired").await;
    }
    let send = conn.sender.send_request(req);
    tokio::pin!(send);
    let mut deadline = Instant::now() + idle;
    let (response, upload_complete) = loop {
        tokio::select! {
            biased;
            response = &mut send => break (response, flushed.try_recv().is_ok()),
            result = &mut flushed => {
                let Ok(at) = result else {
                    let Some(response) = send.now_or_never() else { return Ok(()) };
                    break (response, false)
                };
                frame(&mut output, &[]).await?;
                if wait.is_zero() { break (send.await, true); }
                match tokio::time::timeout_at(at + wait, send).await {
                    Ok(response) => break (response, true),
                    Err(_) => return reply(&mut output, 0, vec![], "timeout").await,
                }
            }
            _ = tokio::time::sleep_until(deadline) => {
                let last = conn.tracker.lock().unwrap().last;
                let Some(next) = last.map(|at| at + idle).filter(|at| *at > Instant::now()) else {
                    return reply(&mut output, 0, vec![], "upload_timeout").await;
                };
                deadline = next;
                frame(&mut output, b"u").await?;
            }
        }
    };
    let mut response = match response {
        Ok(response) => response,
        Err(err) => {
            let upstream = err.is_parse()
                || err.is_incomplete_message()
                || (!err.is_user()
                    && std::error::Error::source(&err)
                        .is_some_and(|source| source.is::<io::Error>()));
            let code = if upstream {
                "upstream_response_failed"
            } else {
                "uncertain"
            };
            return reply(&mut output, 0, vec![], code).await;
        }
    };
    responded.store(reader.is_none(), Ordering::Relaxed);
    let headers = response
        .headers()
        .iter()
        .map(|(k, v)| Field {
            name: k.to_string(),
            value: STANDARD.encode(v.as_bytes()),
        })
        .collect();
    reply(&mut output, response.status().as_u16(), headers, "").await?;
    if response.status() == StatusCode::SWITCHING_PROTOCOLS {
        let Some(input) = reader else { return Ok(()) };
        let mut socket = input.reunite(output).map_err(io::Error::other)?;
        let upgraded = hyper::upgrade::on(response)
            .await
            .map_err(io::Error::other)?;
        tokio::io::copy_bidirectional(&mut socket, &mut TokioIo::new(upgraded)).await?;
        return Ok(());
    }
    while let Some(part) = response.body_mut().frame().await {
        if let Ok(bytes) = part.map_err(io::Error::other)?.into_data()
            && !bytes.is_empty()
        {
            frame(&mut output, &bytes).await?
        }
    }
    frame(&mut output, &[]).await?;
    if upload_complete && conn.sender.ready().await.is_ok() {
        let mut idle = pool.lock().unwrap();
        if idle.len() >= 256 {
            idle.pop_front();
        }
        idle.push_back(Idle {
            key,
            since: Instant::now(),
            conn,
        });
    }
    Ok(())
}

// A full upload buffer must not hide peer cancellation behind unread data.
async fn disconnected(fd: std::os::fd::OwnedFd, responded: &AtomicBool) {
    loop {
        let events = if responded.load(Ordering::Relaxed) {
            PollFlags::HUP
        } else {
            PollFlags::RDHUP
        };
        if !matches!(
            poll(&mut [PollFd::new(&fd, events)], Some(&Timespec::default())),
            Ok(0)
        ) {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
}
async fn serve(mut socket: UnixStream, pool: Pool) -> io::Result<()> {
    let size = socket.read_u32().await? as usize;
    if size > MAX_HEAD {
        return Ok(());
    }
    let mut data = vec![0; size];
    socket.read_exact(&mut data).await?;
    let fd = rustix::io::dup(&socket)?;
    let (input, mut output) = socket.into_split();
    let Ok(head) = serde_json::from_slice(&data) else {
        return reply(&mut output, 0, vec![], "not_sent").await;
    };
    let responded = AtomicBool::new(false);
    tokio::select! {
        biased;
        result = exchange(head, input, output, pool, &responded) => result,
        _ = disconnected(fd, &responded) => Ok(())
    }
}

#[tokio::main]
async fn main() -> io::Result<()> {
    let path = std::env::args_os()
        .nth(1)
        .unwrap_or_else(|| "/run/ai-gateway/transport.sock".into());
    let listener = UnixListener::bind(&path)?;
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600))?;
    let pool = Pool::default();
    let mut reap = tokio::time::interval(Duration::from_secs(5));
    let mut term = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())?;
    loop {
        tokio::select! {
            accepted = listener.accept() => {
                let (socket, _) = accepted?;
                tokio::spawn(serve(socket, pool.clone()));
            },
            _ = reap.tick() => pool.lock().unwrap().retain(|e| {
                e.since.elapsed() < IDLE_TIMEOUT && !e.conn.sender.is_closed()
            }),
            _ = term.recv() => break,
            _ = tokio::signal::ctrl_c() => break,
        }
    }
    std::fs::remove_file(path)
}

#[tokio::test]
async fn expired_connection_is_not_borrowed_between_sweeps() {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let key = Key {
        scheme: http::uri::Scheme::HTTP,
        authority: listener.local_addr().unwrap().to_string().parse().unwrap(),
        proxy: None,
        scope: "fixture".into(),
    };
    let pool = Pool::default();
    let limit = Duration::from_secs(2);
    let mut conn = acquire(&pool, &key, limit, false).await.unwrap();
    let (_peer, _) = listener.accept().await.unwrap();
    drop(listener);
    conn.sender.ready().await.unwrap();
    pool.lock().unwrap().push_back(Idle {
        key: Key {
            scheme: key.scheme.clone(),
            authority: key.authority.clone(),
            proxy: None,
            scope: key.scope.clone(),
        },
        since: Instant::now() - Duration::from_secs(90),
        conn,
    });
    assert!(acquire(&pool, &key, limit, false).await.is_err());
    assert!(pool.lock().unwrap().is_empty());
}
