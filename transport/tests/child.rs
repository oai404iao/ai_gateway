use base64::{Engine as _, engine::general_purpose::STANDARD};
use serde_json::json;
use std::{
    io::{Read, Write},
    net::TcpListener,
    os::unix::net::UnixStream,
    process::{Child, Command},
    thread,
    time::Duration,
};
struct Server(Child);
impl Drop for Server {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}
fn frame(s: &mut UnixStream) -> Vec<u8> {
    let mut n = [0; 4];
    s.read_exact(&mut n).unwrap();
    let mut buf = vec![0; u32::from_be_bytes(n) as usize];
    s.read_exact(&mut buf).unwrap();
    buf
}
#[test]
fn local_http() {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let addr = listener.local_addr().unwrap();
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("t.sock");
    let bin = std::env::var_os("GATEWAY_TRANSPORT_BIN")
        .unwrap_or_else(|| env!("CARGO_BIN_EXE_gateway-transport").into());
    let _server = Server(Command::new(bin).arg(&path).spawn().unwrap());
    let mut socket = (0..200)
        .find_map(|_| {
            thread::sleep(Duration::from_millis(10));
            UnixStream::connect(&path).ok()
        })
        .unwrap();
    std::fs::remove_file(&path).unwrap();
    socket
        .set_read_timeout(Some(Duration::from_secs(5)))
        .unwrap();
    let upstream = thread::spawn(move || {
        let (mut tcp, _) = listener.accept().unwrap();
        let mut request = vec![];
        let mut byte = [0];
        while !request.ends_with(b"\r\n\r\n") {
            tcp.read_exact(&mut byte).unwrap();
            request.push(byte[0]);
        }
        assert_eq!(
            String::from_utf8(request).unwrap(),
            format!("GET /opaque HTTP/1.1\r\nhost: {addr}\r\n\r\n")
        );
        tcp.write_all(b"HTTP/1.1 307 Temporary Redirect\r\nLocation: /no\r\nContent-Length: 3\r\n\r\n\x00\xffX").unwrap();
    });
    let data = json!({
        "URL": format!("http://{addr}/opaque"), "Method": "GET", "Scope": "test",
        "Body": false, "Headers": [{"Name": "Host", "Value": STANDARD.encode(addr.to_string())}],
        "Connect": 1_000_000_000, "Head": 1_000_000_000,"UploadIdle":1_000_000_000
    })
    .to_string();
    socket
        .write_all(&(data.len() as u32).to_be_bytes())
        .unwrap();
    socket.write_all(data.as_bytes()).unwrap();
    assert_eq!(frame(&mut socket), b"c");
    let mut response = frame(&mut socket);
    if response.is_empty() {
        response = frame(&mut socket);
    }
    let reply: serde_json::Value = serde_json::from_slice(&response).unwrap();
    assert_eq!(reply["Status"], 307);
    let body: Vec<u8> = std::iter::from_fn(|| Some(frame(&mut socket)))
        .take_while(|f| !f.is_empty())
        .flatten()
        .collect();
    assert_eq!(body, b"\x00\xffX");
    upstream.join().unwrap();
}
