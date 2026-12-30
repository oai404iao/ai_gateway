package transport

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"golang.org/x/net/http2"
)

const (
	Go            = "go"
	Rust          = "rust"
	DefaultSocket = "/run/ai-gateway/transport.sock"
)

func ValidKind(kind string) bool { return kind == Go || kind == Rust }

type State int

const (
	Uncertain State = iota
	NotSent
	Responded
)

var ErrExpired = errors.New("upstream request expired before send")

type sendExpiryKey struct{}
type freshKey struct{}

func WithFreshConnection(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshKey{}, true)
}
func fresh(ctx context.Context) bool { return ctx.Value(freshKey{}) == true }

// The cutoff applies to starting a send, never to an in-flight response.
func WithSendExpiry(ctx context.Context, until time.Time) context.Context {
	return context.WithValue(ctx, sendExpiryKey{}, until)
}

func checkSend(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	until, _ := ctx.Value(sendExpiryKey{}).(time.Time)
	if !until.IsZero() && !time.Now().Before(until) {
		return ErrExpired
	}
	return nil
}

var ErrConnection = errors.New("upstream connection failed")
var ErrHeaderTimeout = errors.New("upstream header wait expired")
var ErrUploadTimeout = errors.New("upstream upload idle timeout")
var ErrUpstreamResponse = errors.New("upstream failed before response headers")

var errInvalidStatus = errors.New("invalid upstream response status")

func validFinalStatus(r *http.Request, status int) bool {
	return status >= 200 && status <= 599 ||
		status == http.StatusSwitchingProtocols && strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

type failure struct {
	state State
	cause error
}

func (e *failure) Error() string { return e.cause.Error() }
func (e *failure) Unwrap() error { return e.cause }
func Classify(err error) State {
	var f *failure
	if errors.As(err, &f) {
		return f.state
	}
	return Uncertain
}

type Options struct {
	WSCompression             websocket.CompressionMode
	Kind, Socket, PoolScope   string
	ScopeRetired              *atomic.Bool
	Proxy                     *url.URL
	Connect, Head, UploadIdle time.Duration
}

type Transport struct {
	options            Options
	native, upgrade    *http.Transport
	pool               connPool
	testBeforeResponse func()
	testUploadWait     func()
}

func New(o Options) *Transport {
	if o.Connect <= 0 {
		o.Connect = 30 * time.Second
	}
	if o.UploadIdle <= 0 {
		o.UploadIdle = 30 * time.Second
	}
	if o.Socket == "" {
		o.Socket = DefaultSocket
	}
	t := &Transport{options: o}
	if o.Kind == Go || o.Kind == "" {
		tr := &http.Transport{
			DialContext:        (&net.Dialer{Timeout: o.Connect, KeepAlive: 30 * time.Second}).DialContext,
			DisableCompression: true, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: o.Connect, ResponseHeaderTimeout: o.Head,
			IdleConnTimeout: idleTimeout,
		}
		if o.Proxy != nil {
			proxy.Configure(tr, o.Proxy, o.Connect)
		}
		dial := tr.DialContext
		tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return uploadConn{c, &ctx.Value(entryKey{}).(*poolEntry).active}, nil
		}
		t.native = tr
		t.upgrade = tr.Clone()
		t.upgrade.TLSClientConfig = nil
		t.upgrade.Protocols = new(http.Protocols)
		t.upgrade.Protocols.SetHTTP1(true)
		t.pool = connPool{entries: make(map[*http.ClientConn]*poolEntry)}
	}
	return t
}

func (t *Transport) CloseIdleConnections() {
	t.pool.closeIdle()
}

func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.RoundTripTimed(r, nil, nil)
}

func (t *Transport) RoundTripTimed(r *http.Request, dispatched, firstByte *time.Time) (*http.Response, error) {
	if r.URL == nil || r.URL.Host == "" || r.URL.User != nil || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || (t.native == nil && t.options.Kind != Rust) {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, &failure{NotSent, errors.New("invalid transport or destination")}
	}
	if t.native == nil {
		return t.remote(r, dispatched)
	}
	req := r.Clone(r.Context())
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = nil
	}
	conn, entry, err := t.acquire(req)
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, &failure{NotSent, errors.Join(ErrConnection, err)}
	}
	if err := checkSend(req.Context()); err != nil {
		t.pool.release(conn, true)
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, &failure{NotSent, err}
	}
	// Trace only the reserved connection, not proxy setup. Callbacks can outlive RoundTrip.
	h2 := entry.h2
	var upload requestBody
	if req.Body != nil && req.Body != http.NoBody {
		upload.ReadCloser = req.Body
		upload.h2 = h2
		upload.closeSource = sync.OnceValue(req.Body.Close)
		upload.done = make(chan struct{})
		upload.testUploadWait = t.testUploadWait
		req.Body = &upload
	}
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				upload.wroteRequest()
			} else if !h2 {
				upload.writerFailed()
			}
		},
		GotFirstResponseByte: upload.observe,
	}
	ctx := upload.watch(req.Context(), t.options.UploadIdle)
	upload.cancelled = ctx.Done()
	if !h2 && upload.closeSource != nil {
		context.AfterFunc(ctx, func() { upload.closeSource() })
	}
	req = req.WithContext(httptrace.WithClientTrace(ctx, trace))
	if !h2 {
		entry.active.Store(&upload)
	}
	if dispatched != nil {
		*dispatched = time.Now()
	}
	resp, err := conn.RoundTrip(req)
	if !h2 {
		entry.active.CompareAndSwap(&upload, nil)
	}
	written := upload.stopWatch()
	if resp != nil && t.testBeforeResponse != nil {
		t.testBeforeResponse()
	}
	observed, cause, aborted := upload.result()
	if !observed.IsZero() && firstByte != nil {
		*firstByte = observed
	}
	if aborted && resp != nil {
		// net/http can return headers while its failed writer closes the socket.
		resp.Body.Close()
		err = cause
	}
	if err != nil {
		upload.release()
		t.pool.release(conn, true)
		defer upload.cancel(nil)
		if context.Cause(ctx) == ErrUploadTimeout {
			return nil, &failure{Uncertain, ErrUploadTimeout}
		}
		if cause != nil {
			return nil, &failure{Uncertain, cause}
		}
		var network *net.OpError
		peerFailure := written || !observed.IsZero() || errors.As(err, &network) || peerReset(err) ||
			errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if ctx.Err() == nil && peerFailure {
			var timeout net.Error
			if written && errors.As(err, &timeout) && timeout.Timeout() && !errors.As(err, &network) {
				err = errors.Join(ErrHeaderTimeout, err)
			}
			err = errors.Join(ErrUpstreamResponse, err)
		}
		return nil, &failure{Uncertain, err}
	}
	if !validFinalStatus(req, resp.StatusCode) {
		upload.finish()
		resp.Body.Close()
		t.pool.release(conn, true)
		return nil, &failure{Responded, errInvalidStatus}
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		upload.finish()
		t.pool.detach(conn)
	} else {
		resp.Body = observedBody{&leasedBody{
			ReadCloser: resp.Body, beforeClose: upload.release,
			release: sync.OnceFunc(func() {
				upload.finish()
				t.pool.release(conn, false)
			}),
		}}
	}
	return resp, nil
}

func peerReset(err error) bool {
	// net/http exposes the stream error, but not its errFromPeer sentinel.
	stream, ok := errors.AsType[http2.StreamError](err)
	return ok && stream.Cause != nil && stream.Cause.Error() == "received from peer"
}

// A local body can return the same errors as the upstream socket.
type requestBody struct {
	io.ReadCloser
	mu             sync.Mutex
	timer          *time.Timer
	until          time.Time
	idle           time.Duration
	cancel         context.CancelCauseFunc
	written        bool
	failed         error
	h2             bool
	aborted        bool
	observed       time.Time
	closeSource    func() error
	done           chan struct{}
	cancelled      <-chan struct{}
	testUploadWait func()
}

func (b *requestBody) observe() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.observed.IsZero() {
		b.observed = time.Now()
	}
}

func (b *requestBody) result() (time.Time, error, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.observed, b.failed, b.aborted
}

func (b *requestBody) Close() error {
	b.mu.Lock()
	if b.h2 || b.failed == nil {
		b.releaseLocked()
	}
	b.mu.Unlock()
	return b.closeSource()
}

func (b *requestBody) Read(p []byte) (int, error) {
	if b.h2 {
		// net/http can drain one large read across many flow-control windows.
		const defaultFrameSize = 16 << 10
		p = p[:min(len(p), defaultFrameSize)]
	}
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.progress(false)
	}
	if err != nil && err != io.EOF {
		b.mu.Lock()
		b.failed = err
		b.mu.Unlock()
		// HTTP/2 needs the writer to handle stream aborts. Wait here so
		// its Close can unblock Read before the write error is classified.
		if b.h2 {
			b.writerFailed()
		}
	}
	return n, err
}

func (b *requestBody) writerFailed() {
	b.mu.Lock()
	if b.failed == nil || b.done == nil {
		b.mu.Unlock()
		return
	}
	if b.observed.IsZero() {
		b.aborted = true
		b.mu.Unlock()
		return
	}
	done := b.done
	b.mu.Unlock()
	if b.testUploadWait != nil {
		b.testUploadWait()
	}
	select {
	case <-done:
	case <-b.cancelled:
	}
}

func (b *requestBody) finish() { b.release(); b.cancel(nil) }

func (b *requestBody) release() {
	b.mu.Lock()
	b.releaseLocked()
	b.mu.Unlock()
}

func (b *requestBody) releaseLocked() {
	if b.done != nil {
		close(b.done)
		b.done = nil
	}
}

type observedBody struct{ io.ReadCloser }

func (b observedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		return n, &failure{Responded, err}
	}
	return n, err
}

type Dialer interface {
	Dial(context.Context, string, http.Header) (Conn, *http.Response, error)
}
type Conn interface {
	Reader(context.Context) (websocket.MessageType, io.Reader, error)
	Read(context.Context) (websocket.MessageType, []byte, error)
	Write(context.Context, websocket.MessageType, []byte) error
	Close(websocket.StatusCode, string) error
	CloseNow() error
	SetReadLimit(int64)
}

// coder/websocket only returns 1024 bytes on rejection. Leave the body
// with the caller so the same bounded sampler handles HTTP and upgrades.
type handshake struct {
	*Transport
	rejected io.ReadCloser
}

func (h *handshake) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := h.Transport.RoundTrip(req)
	if err == nil && res.StatusCode >= 400 {
		h.rejected, res.Body = res.Body, http.NoBody
	}
	return res, err
}

func (t *Transport) Dial(ctx context.Context, rawURL string, header http.Header) (Conn, *http.Response, error) {
	h := &handshake{Transport: t}
	client := &http.Client{Transport: h, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	conn, resp, err := websocket.Dial(ctx, rawURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header, CompressionMode: t.options.WSCompression})
	if err != nil {
		if resp != nil {
			if h.rejected != nil {
				resp.Body = h.rejected
			}
			err = &failure{Responded, err}
		}
		return nil, resp, err
	}
	return conn, resp, nil
}
