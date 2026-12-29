package transport

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

const maxHead = 1 << 20

type field struct {
	Name  string
	Value []byte
}
type requestHead struct {
	Method, URL, Scope string
	Headers            []field
	Body               bool
	UploadIdle         int64
	Fresh              bool `json:",omitempty"`
	Connect, Head      int64
	SendBeforeMicros   int64        `json:",omitempty"`
	Proxy              *proxyConfig `json:",omitempty"`
}
type proxyConfig struct {
	URL                string
	Username, Password *string
}
type responseHead struct {
	Status  int
	Headers []field
	Error   string
}

func (t *Transport) metadata(r *http.Request) requestHead {
	o := t.options
	h := requestHead{
		Method: r.Method, URL: r.URL.String(), Scope: o.PoolScope,
		Connect: o.Connect.Nanoseconds(), Head: max(0, o.Head.Nanoseconds()),
		Fresh: fresh(r.Context()), UploadIdle: o.UploadIdle.Nanoseconds(),
		Body: r.Body != nil && r.Body != http.NoBody,
	}
	if until, _ := r.Context().Value(sendExpiryKey{}).(time.Time); !until.IsZero() {
		h.SendBeforeMicros = until.UnixMicro()
	}
	if h.Method == "" {
		h.Method = http.MethodGet
	}
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	h.Headers = []field{{"Host", []byte(host)}}
	for k, values := range r.Header {
		switch http.CanonicalHeaderKey(k) {
		case "Host", "Content-Length", "Transfer-Encoding":
			continue
		}
		for _, v := range values {
			h.Headers = append(h.Headers, field{k, []byte(v)})
		}
	}
	if h.Body && r.ContentLength > 0 {
		h.Headers = append(h.Headers, field{"Content-Length", []byte(strconv.FormatInt(r.ContentLength, 10))})
	}
	if o.Proxy != nil {
		u := *o.Proxy
		h.Proxy = &proxyConfig{}
		if u.User != nil {
			user := u.User.Username()
			pass, _ := u.User.Password()
			h.Proxy.Username = &user
			h.Proxy.Password = &pass
			u.User = nil
		}
		h.Proxy.URL = u.String()
	}
	return h
}

func writeFrame(w io.Writer, p []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint32(len(p))); err != nil {
		return err
	}
	if len(p) == 0 {
		return nil
	}
	_, err := w.Write(p)
	return err
}

func upload(c net.Conn, body io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if e := writeFrame(c, buf[:n]); e != nil {
				return e
			}
		}
		if err == io.EOF {
			return writeFrame(c, nil)
		}
		if err != nil {
			return err
		}
	}
}

func (t *Transport) remote(r *http.Request, dispatched *time.Time) (*http.Response, error) {
	closeBody := sync.OnceFunc(func() {
		if r.Body != nil {
			r.Body.Close()
		}
	})
	ctx := r.Context()
	head := t.metadata(r)
	data, err := json.Marshal(head)
	if err != nil || len(data) > maxHead {
		closeBody()
		return nil, &failure{NotSent, errors.New("invalid request metadata")}
	}
	c, err := (&net.Dialer{Timeout: t.options.Connect}).DialContext(ctx, "unix", t.options.Socket)
	if err != nil {
		closeBody()
		return nil, &failure{NotSent, err}
	}
	closeAll := sync.OnceFunc(func() { c.Close(); closeBody() })
	stop := context.AfterFunc(ctx, closeAll)
	source := requestBody{ReadCloser: r.Body}
	fail := func(state State, e error) (*http.Response, error) {
		_, cause, _ := source.result()
		stop()
		closeAll()
		if cause != nil && state != Responded {
			e = cause
		} else if ctx.Err() != nil {
			e = ctx.Err()
		}
		return nil, &failure{state, e}
	}
	// An admitted request can outlive its scope while dialing the child.
	if retired := t.options.ScopeRetired; retired != nil && retired.Load() {
		head.Scope = uuid.NewString()
		data, err = json.Marshal(head)
		if err != nil || len(data) > maxHead {
			return fail(NotSent, errors.New("invalid request metadata"))
		}
	}
	if err := checkSend(ctx); err != nil {
		return fail(NotSent, err)
	}
	if dispatched != nil {
		*dispatched = time.Now()
	}
	if err = c.SetWriteDeadline(time.Now().Add(t.options.Connect)); err != nil {
		return fail(Uncertain, err)
	}
	if err = writeFrame(c, data); err != nil {
		return fail(Uncertain, err)
	}
	if err = c.SetWriteDeadline(time.Time{}); err != nil {
		return fail(Uncertain, err)
	}
	var responded atomic.Bool
	if head.Body {
		go func() {
			defer closeBody()
			if upload(c, &source) != nil && !responded.Load() {
				// The child can already have a response in flight.
				_ = c.(*net.UnixConn).CloseWrite()
			}
		}()
	} else {
		closeBody()
	}
	size, err := t.readReplySize(c)
	if err != nil {
		return fail(Uncertain, err)
	}
	if size > maxHead {
		return fail(Uncertain, errors.New("oversized response metadata"))
	}
	if t.testBeforeResponse != nil {
		t.testBeforeResponse()
	}
	responded.Store(true)
	data = make([]byte, size)
	if _, err = io.ReadFull(c, data); err != nil {
		return fail(Uncertain, err)
	}
	if err = c.SetReadDeadline(time.Time{}); err != nil {
		return fail(Uncertain, err)
	}
	var h responseHead
	if err = json.Unmarshal(data, &h); err != nil {
		return fail(Uncertain, err)
	}
	switch h.Error {
	case "not_sent":
		return fail(NotSent, errors.New("transport did not send request"))
	case "expired":
		if dispatched != nil {
			*dispatched = time.Time{}
		}
		return fail(NotSent, ErrExpired)
	case "connect_failed":
		return fail(NotSent, ErrConnection)
	case "connect_timeout":
		return fail(NotSent, errors.Join(ErrConnection, context.DeadlineExceeded))
	case "upload_timeout":
		return fail(Uncertain, ErrUploadTimeout)
	case "timeout":
		return fail(Uncertain, errors.Join(ErrUpstreamResponse, ErrHeaderTimeout, context.DeadlineExceeded))
	case "upstream_response_failed":
		return fail(Uncertain, ErrUpstreamResponse)
	case "":
	default:
		return fail(Uncertain, errors.New("transport failed before response"))
	}
	if h.Status < 100 || h.Status > 999 {
		return fail(Uncertain, errors.New("invalid response metadata"))
	}
	if !validFinalStatus(r, h.Status) {
		return fail(Responded, errInvalidStatus)
	}
	resp := &http.Response{
		Request: r, StatusCode: h.Status, Status: fmt.Sprintf("%d %s", h.Status, http.StatusText(h.Status)),
		Header: make(http.Header), ContentLength: -1, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
	}
	for _, f := range h.Headers {
		resp.Header.Add(f.Name, string(f.Value))
	}
	if n, e := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); e == nil {
		resp.ContentLength = n
	}
	if h.Status == http.StatusSwitchingProtocols {
		if !stop() {
			return fail(Responded, ctx.Err())
		}
		resp.Body = c
	} else {
		resp.Body = observedBody{&framedBody{conn: c, ctx: ctx, close: func() { stop(); closeAll() }}}
	}
	return resp, nil
}

func (t *Transport) readReplySize(c net.Conn) (uint32, error) {
	o := t.options
	budget := o.Connect
	for {
		if err := c.SetReadDeadline(time.Now().Add(budget)); err != nil {
			return 0, err
		}
		var size uint32
		if err := binary.Read(c, binary.BigEndian, &size); err != nil {
			return 0, err
		}
		switch size {
		case 0:
			budget = o.Head + o.UploadIdle
		case 1:
			var stage [1]byte
			if _, err := io.ReadFull(c, stage[:]); err != nil {
				return 0, err
			}
			// The child reports progress at most one upload window apart. Allow another for IPC.
			switch stage[0] {
			case 'c':
				budget = o.Connect + 2*o.UploadIdle
			case 'u':
				budget = 2 * o.UploadIdle
			default:
				return 0, errors.New("invalid transport stage")
			}
		default:
			return size, nil
		}
	}
}

type framedBody struct {
	conn  net.Conn
	ctx   context.Context
	close func()
	left  uint32
	done  bool
}

func (b *framedBody) Close() error { b.close(); return nil }
func (b *framedBody) Read(p []byte) (int, error) {
	if b.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		if err := binary.Read(b.conn, binary.BigEndian, &b.left); err != nil {
			return 0, b.failed(err)
		}
		if b.left == 0 {
			b.done = true
			b.close()
			return 0, io.EOF
		}
	}
	n, err := b.conn.Read(p[:min(len(p), int(b.left))])
	b.left -= uint32(n)
	if err != nil {
		return n, b.failed(err)
	}
	return n, nil
}

func (b *framedBody) failed(err error) error {
	b.close()
	if b.ctx.Err() != nil {
		return b.ctx.Err()
	}
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
