use crate::{Body, dialer::AsyncIo};
use bytes::Bytes;
use futures_util::stream;
use http_body_util::{BodyExt, StreamBody};
use hyper::body::Frame;
use std::{
    io,
    pin::Pin,
    sync::{Arc, Mutex},
    task::{Context, Poll, ready},
};
use tokio::{
    io::{AsyncRead, AsyncReadExt, AsyncWrite, ReadBuf},
    net::unix::OwnedReadHalf,
    sync::oneshot,
    time::Instant,
};

pub type Tracker = Arc<Mutex<Progress>>;
#[derive(Default)]
pub struct Progress {
    pub last: Option<Instant>,
    pub end: bool,
    pub done: Option<oneshot::Sender<Instant>>,
}

pub struct TrackedIo(pub Box<dyn AsyncIo>, pub Tracker);

impl AsyncRead for TrackedIo {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        Pin::new(&mut self.0).poll_read(cx, buf)
    }
}
impl TrackedIo {
    fn wrote(&self, n: usize) -> Poll<io::Result<usize>> {
        if n > 0 {
            self.1.lock().unwrap().last = Some(Instant::now());
        }
        Poll::Ready(Ok(n))
    }
}
impl AsyncWrite for TrackedIo {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        let n = ready!(Pin::new(&mut self.0).poll_write(cx, buf))?;
        self.wrote(n)
    }
    fn is_write_vectored(&self) -> bool {
        self.0.is_write_vectored()
    }
    fn poll_write_vectored(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[io::IoSlice<'_>],
    ) -> Poll<io::Result<usize>> {
        let n = ready!(Pin::new(&mut self.0).poll_write_vectored(cx, buf))?;
        self.wrote(n)
    }
    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        ready!(Pin::new(&mut self.0).poll_flush(cx))?;
        let mut p = self.1.lock().unwrap();
        if p.end
            && p.last.is_some()
            && let Some(done) = p.done.take()
        {
            let _ = done.send(Instant::now());
        }
        Poll::Ready(Ok(()))
    }
    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.0).poll_shutdown(cx)
    }
}

pub fn body(input: OwnedReadHalf, tracker: Tracker, remaining: Option<u64>) -> Body {
    let chunks = stream::try_unfold(
        (input, tracker, remaining),
        |(mut input, tracker, mut remaining)| async move {
            let size = match input.read_u32().await {
                Ok(size) => size as usize,
                Err(err) if err.kind() == io::ErrorKind::UnexpectedEof => {
                    tracker.lock().unwrap().done.take();
                    return std::future::pending().await;
                }
                Err(err) => return Err(err),
            };
            if size == 0 {
                tracker.lock().unwrap().end = remaining.is_none();
                return Ok(None);
            }
            if size > 32768 {
                return Err(io::Error::other("oversized upload chunk"));
            }
            let mut bytes = vec![0; size];
            input.read_exact(&mut bytes).await?;
            // Hyper can consume Content-Length without polling the stream again.
            if let Some(left) = remaining.as_mut() {
                *left = left.saturating_sub(size as u64);
                if *left == 0 {
                    tracker.lock().unwrap().end = true;
                }
            }
            Ok(Some((
                Frame::data(Bytes::from(bytes)),
                (input, tracker, remaining),
            )))
        },
    );
    StreamBody::new(chunks).boxed_unsync()
}
