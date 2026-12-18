package connector

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/oai404iao/ai_gateway/internal/upstream"
	"golang.org/x/sys/unix"
)

const (
	hello byte = iota + 1
	ready
	begin
	body
	endBody
	head
	observation
	data
	end
	failure
	eventEnd
	interrupt
)

var ErrProtocol = errors.New("invalid connector response")
var ErrUnavailable = errors.New("connector unavailable")
var errInvalidAttempt = errors.New("connector rejected attempt")
var ErrConnect = errors.New("connector upstream connection failed")
var ErrHandshake = errors.New("upstream rejected WebSocket handshake")
var ErrUncertain = errors.New("connector dispatch uncertain")

func write(w io.Writer, k byte, p []byte) error {
	if len(p) > 256<<10 || ((k == body || k == data) && len(p) > 64<<10) {
		return ErrProtocol
	}
	var h [5]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(p)+1))
	h[4] = k
	if _, e := w.Write(h[:]); e != nil {
		return e
	}
	if len(p) == 0 {
		return nil
	}
	_, e := w.Write(p)
	return e
}
func read(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return 0, nil, ErrUncertain
	}
	n := binary.BigEndian.Uint32(h[:])
	k := h[4]
	if n < 1 || n > 1+256<<10 || (k == data || k == body) && n > 1+64<<10 {
		return 0, nil, ErrProtocol
	}
	v := make([]byte, n-1)
	if _, e := io.ReadFull(r, v); e != nil {
		return 0, nil, ErrUncertain
	}
	if k == failure {
		var f struct{ Phase, Code string }
		if json.Unmarshal(v, &f) == nil {
			switch f.Phase {
			case "prepare":
				switch f.Code {
				case "invalid_credential", "invalid_context", "invalid_settings":
					return 0, nil, ErrUnavailable
				}
				return 0, nil, errInvalidAttempt
			case "connect":
				switch f.Code {
				case "connect_failed":
					return 0, nil, ErrConnect
				case "ws_handshake_rejected", "ws_unauthorized":
					return 0, nil, ErrHandshake
				}
			}
		}
		return 0, nil, ErrUncertain
	}
	return k, v, nil
}

type Client struct {
	mu                sync.Mutex
	path, digest, dir string
	cmd               *exec.Cmd
	done              chan struct{}
	closed            bool
	retry             time.Time
}

func New(ctx context.Context, path, digest string) (*Client, error) {
	if !filepath.IsAbs(path) || len(digest) != 64 {
		return nil, ErrUnavailable
	}
	dir, e := os.MkdirTemp("", "gateway-")
	if e != nil {
		return nil, e
	}
	c := &Client{path: path, digest: digest, dir: dir}
	conn, e := c.dial(ctx)
	if e != nil {
		c.Close()
		return nil, e
	}
	conn.Close()
	return c, nil
}
func (c *Client) connect(ctx context.Context) (net.Conn, error) {
	conn, e := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.dir, "ipc"))
	if e != nil {
		return nil, e
	}
	raw, e := conn.(*net.UnixConn).SyscallConn()
	ok := false
	if e == nil {
		e = raw.Control(func(fd uintptr) {
			peer, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
			ok = err == nil && int(peer.Uid) == os.Geteuid() && int(peer.Pid) == c.cmd.Process.Pid
		})
	}
	if e != nil || !ok {
		conn.Close()
		return nil, ErrUnavailable
	}
	return conn, nil
}
func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrUnavailable
	}
	if c.cmd != nil {
		select {
		case <-c.done:
			c.cmd = nil
		default:
			return c.connect(ctx)
		}
	}
	if time.Now().Before(c.retry) {
		return nil, ErrUnavailable
	}
	c.retry = time.Now().Add(time.Second)
	f, e := os.OpenFile(c.path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return nil, ErrUnavailable
	}
	uid := info.Sys().(*syscall.Stat_t).Uid
	if uid != 0 && int(uid) != os.Geteuid() {
		return nil, ErrUnavailable
	}
	hash := sha256.New()
	if _, e = io.Copy(hash, f); e != nil || hex.EncodeToString(hash.Sum(nil)) != c.digest {
		return nil, ErrUnavailable
	}
	sock := filepath.Join(c.dir, "ipc")
	_ = os.Remove(sock)
	cmd := exec.Command("/proc/self/fd/3", "--socket", sock)
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = []string{"RUST_BACKTRACE=0"}
	cmd.Dir = c.dir
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	done := make(chan struct{})
	c.cmd = cmd
	c.done = done
	go func() { _ = cmd.Wait(); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := c.connect(ctx)
		if err == nil {
			conn.SetDeadline(deadline)
			err = write(conn, hello, []byte(`{"version":1}`))
			kind, b, re := read(conn)
			conn.Close()
			var v struct {
				Version    int
				Operations []string
			}
			if err == nil && re == nil && kind == ready && json.Unmarshal(b, &v) == nil && v.Version == 1 {
				slices.Sort(v.Operations)
				if slices.Equal(v.Operations, []string{"images_edit", "images_generation", "responses", "responses-ws", "web_search"}) {
					return c.connect(ctx)
				}
			}
			break
		}
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return nil, ctx.Err()
		case <-done:
			return nil, ErrUnavailable
		case <-time.After(20 * time.Millisecond):
		}
	}
	_ = cmd.Process.Kill()
	return nil, ErrUnavailable
}
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	if c.cmd != nil {
		_ = c.cmd.Process.Kill()
		<-c.done
	}
	_ = os.Remove(filepath.Join(c.dir, "ipc"))
	_ = os.Remove(c.dir)
}

type Request struct {
	Upload    io.Reader      `json:"-"`
	Proxy     any            `json:"proxy,omitempty"`
	ID        string         `json:"request_id"`
	Attempt   int            `json:"attempt"`
	Operation string         `json:"operation"`
	Base      string         `json:"base_url"`
	Token     string         `json:"access_token"`
	Metadata  map[string]any `json:"metadata"`
	Headers   [][2]string    `json:"headers"`
	Body      []byte         `json:"-"`
}

func (r Request) send(w io.Writer) error {
	meta, e := json.Marshal(r)
	if e != nil {
		return e
	}
	if e = write(w, begin, meta); e != nil {
		return e
	}
	if r.Upload != nil {
		buf := make([]byte, 64<<10)
		for {
			n, err := r.Upload.Read(buf)
			if n > 0 {
				if e = write(w, body, buf[:n]); e != nil {
					return e
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
	}
	for len(r.Body) > 0 {
		n := min(64<<10, len(r.Body))
		if e = write(w, body, r.Body[:n]); e != nil {
			return e
		}
		r.Body = r.Body[n:]
	}
	return write(w, endBody, nil)
}

type Stream struct {
	net.Conn
	stop    func() bool
	pending []byte
	ended   bool
	Facts   upstream.Facts
}

func (s *Stream) Close() error { s.stop(); return s.Conn.Close() }
func (c *Client) Do(ctx context.Context, r Request) (*http.Response, error) {
	conn, e := c.dial(ctx)
	if e != nil {
		return nil, ErrUnavailable
	}
	s := &Stream{Conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}
	if e = r.send(conn); e != nil {
		s.Close()
		return nil, ErrUncertain
	}
	k, v, e := read(conn)
	if e != nil {
		s.Close()
		return nil, e
	}
	var h struct {
		Status  int
		Headers [][]string
	}
	if k != head || json.Unmarshal(v, &h) != nil || h.Status < 200 || h.Status > 599 {
		s.Close()
		return nil, ErrProtocol
	}
	headers := make(http.Header)
	for _, p := range h.Headers {
		if len(p) != 2 || strings.ContainsAny(p[0]+p[1], "\r\n\x00") {
			s.Close()
			return nil, ErrProtocol
		}
		headers.Add(p[0], p[1])
	}
	return &http.Response{StatusCode: h.Status, Header: headers, Body: s}, nil
}
func parse(v []byte) (upstream.Facts, error) {
	var wire struct {
		upstream.Facts
		Error struct{ Code, Summary string }
	}
	if json.Unmarshal(v, &wire) != nil {
		return upstream.Facts{}, ErrProtocol
	}
	f := wire.Facts
	if len(f.TerminalFrame) > 64<<10 {
		f.TerminalFrame = ""
	}
	if len(f.RawUsage) > 64<<10 {
		f.RawUsage = nil
	}
	f.ErrorCode, f.ErrorSummary = wire.Error.Code, wire.Error.Summary
	if len(f.ErrorCode) > 100 || len(f.ErrorSummary) > 16<<10 || strings.IndexFunc(f.ErrorCode, unicode.IsControl) >= 0 || strings.IndexFunc(f.ErrorSummary, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' }) >= 0 {
		return upstream.Facts{}, ErrProtocol
	}
	if f.MissingTerminal && f.Terminal != "" || f.UsageInvalid && f.Usage != nil || len(f.Model) > 1200 || len(f.ServiceTier) > 32 {
		return f, ErrProtocol
	}
	switch f.Terminal {
	case "", "completed", "failed", "interrupted":
	default:
		return f, ErrProtocol
	}
	if u := f.Usage; u != nil && (min(u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens, u.OutputTokens, u.ReasoningTokens) < 0 || u.CachedInputTokens > u.InputTokens || u.ReasoningTokens > u.OutputTokens) {
		return f, ErrProtocol
	}
	return f, nil
}
func (s *Stream) Read(p []byte) (int, error) {
	if s.ended {
		return 0, io.EOF
	}
	for len(s.pending) == 0 {
		k, v, e := read(s.Conn)
		if e != nil {
			return 0, e
		}
		switch k {
		case observation:
			f, e := parse(v)
			if e != nil || f.Terminal == "interrupted" {
				return 0, ErrProtocol
			}
			s.Facts = f
		case data:
			if len(v) == 0 {
				return 0, ErrProtocol
			}
			s.pending = v
		case end:
			if len(v) != 0 {
				return 0, ErrProtocol
			}
			s.ended = true
			return 0, io.EOF
		default:
			return 0, ErrProtocol
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}
func (c *Client) Digest() string { return c.digest }
