//! Proxy-aware TCP/TLS setup for upstream HTTP connections.

use std::{
    borrow::Cow,
    collections::VecDeque,
    io,
    net::SocketAddr,
    pin::Pin,
    sync::{Arc, OnceLock},
    task::{Context, Poll},
    time::Duration,
};

use base64::{Engine as _, engine::general_purpose::STANDARD};
use futures_util::{StreamExt, stream::FuturesUnordered};
use rustls::{ClientConfig, RootCertStore, pki_types::ServerName};
use tokio::{
    io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadBuf},
    net::TcpStream,
    time::sleep,
};
use tokio_rustls::TlsConnector;
use tokio_socks::{
    TargetAddr,
    tcp::{Socks4Stream, Socks5Stream},
};
use url::Url;
use zeroize::Zeroizing;

#[derive(serde::Deserialize, Clone, PartialEq, Eq)]
#[serde(rename_all = "PascalCase")]
pub struct Proxy {
    #[serde(rename = "URL")]
    url: Url,
    username: Option<String>,
    password: Option<String>,
}

#[derive(Debug)]
pub(super) enum DialError {
    InvalidConfiguration,
    Network,
}

const HAPPY_EYEBALLS_DELAY: Duration = Duration::from_millis(250);
const MAX_PROXY_RESPONSE_HEADER_BYTES: usize = 16 * 1024;

pub async fn connect(
    host: &str,
    port: u16,
    tls: bool,
    proxy: Option<&Proxy>,
) -> Result<Box<dyn AsyncIo>, DialError> {
    let stream = match proxy {
        Some(proxy) => connect_via_proxy(proxy, host, port).await?,
        None => Box::new(connect_tcp(host, port).await?) as Box<dyn AsyncIo>,
    };

    if !tls {
        return Ok(stream);
    }
    let name = ServerName::try_from(host.trim_matches(['[', ']']).to_owned())
        .map_err(|_| DialError::InvalidConfiguration)?;
    let stream = TlsConnector::from(tls_config())
        .connect(name, stream)
        .await
        .map_err(|_| DialError::Network)?;
    Ok(Box::new(stream))
}

async fn connect_via_proxy(
    proxy: &Proxy,
    target_host: &str,
    target_port: u16,
) -> Result<Box<dyn AsyncIo>, DialError> {
    let proxy_host = proxy
        .url
        .host_str()
        .ok_or(DialError::InvalidConfiguration)?;
    let proxy_port = proxy
        .url
        .port_or_known_default()
        .ok_or(DialError::InvalidConfiguration)?;
    let socket = connect_tcp(proxy_host, proxy_port);
    let stream: Box<dyn AsyncIo> = match proxy.url.scheme() {
        "http" => Box::new(socket.await?),
        "https" => {
            let stream = socket.await?;
            let server_name = ServerName::try_from(unbracket(proxy_host).to_owned())
                .map_err(|_| DialError::InvalidConfiguration)?;
            let tls = TlsConnector::from(tls_config())
                .connect(server_name, stream)
                .await
                .map_err(|_| DialError::Network)?;
            Box::new(tls)
        }
        "socks4" | "socks4a" | "socks5" | "socks5h" => {
            return connect_socks_proxy(socket.await?, proxy, target_host, target_port).await;
        }
        _ => return Err(DialError::InvalidConfiguration),
    };
    establish_http_tunnel(stream, proxy, target_host, target_port).await
}

async fn establish_http_tunnel(
    mut stream: Box<dyn AsyncIo>,
    proxy: &Proxy,
    target_host: &str,
    target_port: u16,
) -> Result<Box<dyn AsyncIo>, DialError> {
    let authority = host_port(target_host, target_port);
    let mut request = Zeroizing::new(format!(
        "CONNECT {authority} HTTP/1.1\r\nHost: {authority}\r\nProxy-Connection: Keep-Alive\r\n"
    ));
    if proxy.username.is_some() || proxy.password.is_some() {
        let credentials = Zeroizing::new(format!(
            "{}:{}",
            proxy.username.as_deref().unwrap_or_default(),
            proxy.password.as_deref().unwrap_or_default()
        ));
        let encoded = Zeroizing::new(STANDARD.encode(credentials.as_bytes()));
        request.push_str("Proxy-Authorization: Basic ");
        request.push_str(&encoded);
        request.push_str("\r\n");
    }
    request.push_str("\r\n");
    stream
        .write_all(request.as_bytes())
        .await
        .map_err(|_| DialError::Network)?;
    stream.flush().await.map_err(|_| DialError::Network)?;

    let mut received = Vec::with_capacity(1024);
    let header_end = loop {
        if received.len() >= MAX_PROXY_RESPONSE_HEADER_BYTES {
            return Err(DialError::Network);
        }
        let mut chunk = [0_u8; 1024];
        let read = stream
            .read(&mut chunk)
            .await
            .map_err(|_| DialError::Network)?;
        if read == 0 {
            return Err(DialError::Network);
        }
        received.extend_from_slice(&chunk[..read]);
        if let Some(end) = received
            .windows(4)
            .position(|window| window == b"\r\n\r\n")
            .map(|index| index + 4)
        {
            break end;
        }
    };
    let status_line_end = received
        .windows(2)
        .position(|window| window == b"\r\n")
        .ok_or(DialError::Network)?;
    let status_line =
        std::str::from_utf8(&received[..status_line_end]).map_err(|_| DialError::Network)?;
    let status = status_line
        .split_ascii_whitespace()
        .nth(1)
        .and_then(|status| status.parse::<u16>().ok())
        .ok_or(DialError::Network)?;
    if status != 200 {
        return Err(DialError::Network);
    }
    let prefix = received.split_off(header_end);
    if prefix.is_empty() {
        Ok(stream)
    } else {
        Ok(Box::new(PrefixedIo::new(prefix, stream)))
    }
}

async fn connect_socks_proxy(
    socket: TcpStream,
    proxy: &Proxy,
    target_host: &str,
    target_port: u16,
) -> Result<Box<dyn AsyncIo>, DialError> {
    let remote_dns = matches!(proxy.url.scheme(), "socks4a" | "socks5h");
    let target = if let Ok(address) = unbracket(target_host).parse() {
        TargetAddr::Ip(SocketAddr::new(address, target_port))
    } else if remote_dns {
        TargetAddr::Domain(Cow::Owned(target_host.to_owned()), target_port)
    } else {
        TargetAddr::Ip(resolve_target(target_host, target_port).await?)
    };

    match proxy.url.scheme() {
        "socks4" | "socks4a" => {
            if proxy.username.is_some() || proxy.password.is_some() {
                return Err(DialError::InvalidConfiguration);
            }
            Socks4Stream::connect_with_socket(socket, target)
                .await
                .map(|stream| Box::new(stream) as Box<dyn AsyncIo>)
                .map_err(|_| DialError::Network)
        }
        "socks5" | "socks5h" => match (proxy.username.as_deref(), proxy.password.as_deref()) {
            (None, None) => Socks5Stream::connect_with_socket(socket, target)
                .await
                .map(|stream| Box::new(stream) as Box<dyn AsyncIo>)
                .map_err(|_| DialError::Network),
            (Some(username), Some(password)) => {
                Socks5Stream::connect_with_password_and_socket(socket, target, username, password)
                    .await
                    .map(|stream| Box::new(stream) as Box<dyn AsyncIo>)
                    .map_err(|_| DialError::Network)
            }
            _ => Err(DialError::InvalidConfiguration),
        },
        _ => Err(DialError::InvalidConfiguration),
    }
}

async fn resolve_target(host: &str, port: u16) -> Result<SocketAddr, DialError> {
    tokio::net::lookup_host(host_port(host, port))
        .await
        .map_err(|_| DialError::Network)?
        .next()
        .ok_or(DialError::Network)
}

async fn connect_tcp(host: &str, port: u16) -> Result<TcpStream, DialError> {
    let mut addresses = tokio::net::lookup_host(host_port(host, port))
        .await
        .map_err(|_| DialError::Network)?;
    let first_address = addresses.next().ok_or(DialError::Network)?;
    let first_is_ipv4 = first_address.is_ipv4();
    let mut preferred = VecDeque::new();
    let mut alternate = VecDeque::new();
    for address in addresses {
        if address.is_ipv4() == first_is_ipv4 {
            preferred.push_back(address);
        } else {
            alternate.push_back(address);
        }
    }
    let mut addresses = VecDeque::new();
    while !preferred.is_empty() || !alternate.is_empty() {
        if let Some(address) = alternate.pop_front() {
            addresses.push_back(address);
        }
        if let Some(address) = preferred.pop_front() {
            addresses.push_back(address);
        }
    }

    let mut attempts = FuturesUnordered::new();
    attempts.push(TcpStream::connect(first_address));
    let stream = loop {
        tokio::select! {
            result = attempts.next() => {
                if let Some(Ok(stream)) = result {
                    break stream;
                }
            }
            _ = sleep(HAPPY_EYEBALLS_DELAY), if !addresses.is_empty() => {}
        }
        if let Some(next) = addresses.pop_front() {
            attempts.push(TcpStream::connect(next));
        } else if attempts.is_empty() {
            return Err(DialError::Network);
        }
    };
    stream.set_nodelay(true).map_err(|_| DialError::Network)?;
    Ok(stream)
}

fn unbracket(host: &str) -> &str {
    host.strip_prefix('[')
        .and_then(|host| host.strip_suffix(']'))
        .unwrap_or(host)
}

fn host_port(host: &str, port: u16) -> String {
    if host.contains(':') && !host.starts_with('[') {
        format!("[{host}]:{port}")
    } else {
        format!("{host}:{port}")
    }
}

fn tls_config() -> Arc<ClientConfig> {
    static CONFIG: OnceLock<Arc<ClientConfig>> = OnceLock::new();
    Arc::clone(CONFIG.get_or_init(|| {
        let roots = RootCertStore::from_iter(webpki_roots::TLS_SERVER_ROOTS.iter().cloned());
        #[allow(deprecated)]
        // transport pins rustls with the ring provider (no aws-lc-rs C toolchain)
        let provider = Arc::new(rustls::crypto::ring::default_provider());
        Arc::new(
            ClientConfig::builder_with_provider(provider)
                .with_safe_default_protocol_versions()
                .expect("ring default TLS protocol versions")
                .with_root_certificates(roots)
                .with_no_client_auth(),
        )
    }))
}

pub(super) trait AsyncIo: AsyncRead + AsyncWrite + Send + Unpin {}

impl<T> AsyncIo for T where T: AsyncRead + AsyncWrite + Send + Unpin {}

struct PrefixedIo<S> {
    prefix: Vec<u8>,
    offset: usize,
    inner: S,
}

impl<S> PrefixedIo<S> {
    fn new(prefix: Vec<u8>, inner: S) -> Self {
        Self {
            prefix,
            offset: 0,
            inner,
        }
    }
}

impl<S: AsyncRead + Unpin> AsyncRead for PrefixedIo<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        context: &mut Context<'_>,
        buffer: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        if self.offset < self.prefix.len() {
            let available = &self.prefix[self.offset..];
            let length = available.len().min(buffer.remaining());
            buffer.put_slice(&available[..length]);
            self.offset += length;
            return Poll::Ready(Ok(()));
        }
        Pin::new(&mut self.inner).poll_read(context, buffer)
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for PrefixedIo<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        context: &mut Context<'_>,
        buffer: &[u8],
    ) -> Poll<Result<usize, io::Error>> {
        Pin::new(&mut self.inner).poll_write(context, buffer)
    }

    fn poll_flush(
        mut self: Pin<&mut Self>,
        context: &mut Context<'_>,
    ) -> Poll<Result<(), io::Error>> {
        Pin::new(&mut self.inner).poll_flush(context)
    }

    fn poll_shutdown(
        mut self: Pin<&mut Self>,
        context: &mut Context<'_>,
    ) -> Poll<Result<(), io::Error>> {
        Pin::new(&mut self.inner).poll_shutdown(context)
    }
}
