package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (s *Service) client(c *routing.Candidate) *http.Client {
	var u *url.URL
	if p := c.Proxy; p != nil {
		u = proxy.WithCredentials(proxy.Endpoint(p.URL), p.Username, p.Password)
		if u == nil {
			tr := new(http.Transport)
			proxy.Configure(tr, nil, c.Connect)
			return &http.Client{Transport: tr}
		}
	}
	key := struct {
		connect, head time.Duration
		proxy         [32]byte
	}{connect: c.Connect, head: c.Head}
	if u != nil {
		key.proxy = sha256.Sum256([]byte(u.String()))
	}
	if v, ok := s.clients.Load(key); ok {
		return v.(*http.Client)
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: c.Connect, KeepAlive: 30 * time.Second}).DialContext, DisableCompression: true, ForceAttemptHTTP2: true, TLSHandshakeTimeout: c.Connect, ResponseHeaderTimeout: c.Head, IdleConnTimeout: 90 * time.Second, MaxIdleConns: 256, MaxIdleConnsPerHost: 64}
	if u != nil {
		proxy.Configure(tr, u, c.Connect)
	}
	v, _ := s.clients.LoadOrStore(key, &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	return v.(*http.Client)
}
func readJSON(r *http.Request, max int64) ([]byte, *ws.Error) {
	var source io.Reader = &io.LimitedReader{R: r.Body, N: max + 1}
	switch strings.ToLower(strings.Join(r.Header.Values("Content-Encoding"), ",")) {
	case "", "identity":
	case "zstd":
		z, e := zstd.NewReader(source, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max)+1<<20))
		if e != nil {
			return nil, problem(400, "invalid_encoding")
		}
		defer z.Close()
		source = z
	default:
		return nil, problem(415, "unsupported_content_encoding")
	}
	b, e := io.ReadAll(io.LimitReader(source, max+1))
	if int64(len(b)) > max {
		return nil, problem(413, "request_too_large")
	}
	if e != nil {
		return nil, problem(400, "invalid_body")
	}
	return b, nil
}
func (s *Service) forward(w http.ResponseWriter, r *http.Request, op string) {
	start := time.Now().UTC()
	snap := s.Runtime.Current()
	key, e := authenticate(snap, r)
	if e != nil {
		reject(w, e)
		return
	}
	release, code := s.State.Admit(key)
	if code != "" {
		reject(w, problem(429, code))
		return
	}
	defer release()
	var in policy.Request
	var edit *body.Multipart
	var err error
	limits := snap.Settings.Limits
	if op == "images_edit" {
		edit, err = s.ImageSpool.Edit(r, s.ImageDir, s.ImageMemory, limits.Edit, limits.File)
		if err != nil {
			if errors.Is(err, body.ErrStorage) {
				reject(w, problem(503, "image_spool_unavailable"))
				return
			}
			status := 400
			if errors.Is(err, body.ErrTooLarge) {
				status = 413
			} else if errors.Is(err, body.ErrUnsupported) {
				status = 415
			}
			reject(w, problem(status, "invalid_image_edit"))
			return
		}
		defer edit.Close()
		in.Model = edit.Model
	} else {
		b, p := readJSON(r, limits.Body)
		if p != nil {
			reject(w, p)
			return
		}
		in, err = policy.Parse(op, b, r.Header)
		if err != nil {
			reject(w, problem(400, "invalid_body"))
			return
		}
	}
	q, e := s.prepare(snap, key, op, in, r.Header, "", start)
	if e != nil {
		reject(w, e)
		return
	}
	q.edit = edit
	defer s.finish(q)
	retry := snap.Settings.Retry
	exclude := map[string]bool{}
	for attempt := 1; ; attempt++ {
		c := q.candidate
		exclude[c.ID] = true
		ctx, cancel := context.WithCancel(r.Context())
		timer := time.AfterFunc(c.Head, cancel)
		res, err := s.dispatch(ctx, r, q, attempt)
		timer.Stop()
		if r.Context().Err() != nil {
			cancel()
			if res != nil {
				res.Body.Close()
			}
			q.ev.Outcome = "cancelled"
			return
		}
		var dialErr *net.OpError
		canRetry := errors.As(err, &dialErr) && dialErr.Op == "dial"
		if canRetry {
			s.State.Report(c.ID, false, snap.Settings)
		}
		if err == nil {
			canRetry = slices.Contains(retry.Status, res.StatusCode)
			s.State.Report(c.ID, true, snap.Settings)
		}
		if canRetry && retry.Enabled && attempt <= retry.Max && !strings.HasPrefix(op, "images_") && c.Connector == "general" {
			if next := s.State.Pick(q.route, key, exclude, ""); next != nil {
				cancel()
				if res != nil {
					if s.ReportFailure != nil {
						s.ReportFailure(c.ID, res.StatusCode, nil)
					}
					res.Body.Close()
				}
				q.candidate = next
				continue
			}
		}
		defer cancel()
		if err != nil {
			q.uncertain = errors.Is(err, connector.ErrUncertain) || errors.Is(err, connector.ErrProtocol)
			q.ev.ErrorCode = "upstream_unavailable"
			q.ev.StatusCode = 502
			reject(w, problem(502, q.ev.ErrorCode))
			return
		}
		defer res.Body.Close()
		s.copyResponse(w, r, res, q, cancel)
		return
	}
}
func (q *request) headers(r *http.Request) http.Header {
	h := policy.Header(r.Header)
	if q.candidate.Plan.RequestHeaders(h) != nil {
		return nil
	}
	if q.edit == nil {
		h.Set("Content-Type", "application/json")
	}
	switch q.candidate.Auth {
	case "bearer":
		h.Set("Authorization", "Bearer "+q.candidate.Secret)
	case "header":
		h.Set(q.candidate.Header, q.candidate.Secret)
	}
	return h
}
func (q *request) command(r *http.Request, attempt int, h http.Header) connector.Request {
	c := q.candidate
	v := connector.Request{ID: q.ev.ID, Attempt: attempt, Operation: q.ev.Operation, Base: c.Base, Token: c.Secret, Body: q.out, Metadata: map[string]any{"credential_id": c.Credential, "account_id": c.Account, "is_fedramp": c.Fedramp, "query": r.URL.RawQuery}}
	if q.session != nil {
		v.Metadata["affinity_hash"] = q.session.digest
	}
	if len(c.Settings) > 0 {
		v.Metadata["settings"] = c.Settings
	}
	if c.Proxy != nil {
		v.Proxy = c.Proxy
	}
	v.Metadata["compression"] = c.Compression
	v.Metadata["connect_ms"] = c.Connect.Milliseconds()
	v.Metadata["header_ms"] = c.Head.Milliseconds()
	v.Metadata["idle_ms"] = c.Idle.Milliseconds()
	for k, vs := range h {
		for _, x := range vs {
			v.Headers = append(v.Headers, [2]string{strings.ToLower(k), x})
		}
	}
	return v
}
func (q *request) target(r *http.Request) string {
	v := strings.TrimRight(q.candidate.Base, "/") + r.URL.Path
	if r.URL.RawQuery != "" {
		v += "?" + r.URL.RawQuery
	}
	return v
}
func (s *Service) dispatch(ctx context.Context, r *http.Request, q *request, attempt int) (*http.Response, error) {
	c := q.candidate
	h := q.headers(r)
	if h == nil {
		return nil, errors.New("invalid request headers")
	}
	var reader io.Reader
	if q.edit != nil {
		upload, t, err := q.edit.Open(c.Model)
		reader = upload
		if err != nil {
			return nil, err
		}
		h.Set("Content-Type", t)
		if c.Connector == "codex" {
			defer upload.Close()
			if s.Connector == nil {
				return nil, connector.ErrUnavailable
			}
			cmd := q.command(r, attempt, h)
			cmd.Upload = upload
			return s.Connector.Do(ctx, cmd)
		}
	} else {
		var err error
		q.out, err = q.in.ForModel(c.Model)
		if err == nil {
			q.out, err = c.Plan.RequestJSON(q.out)
		}
		if err != nil {
			return nil, err
		}
		if c.Connector == "codex" {
			if s.Connector == nil {
				return nil, connector.ErrUnavailable
			}
			return s.Connector.Do(ctx, q.command(r, attempt, h))
		}
		b := q.out
		if c.Compression == "zstd" {
			z, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
			if e != nil {
				return nil, e
			}
			b = z.EncodeAll(b, nil)
			z.Close()
			h.Set("Content-Encoding", "zstd")
		}
		reader = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, "POST", q.target(r), reader)
	if e != nil {
		if closer, ok := reader.(io.Closer); ok {
			closer.Close()
		}
		return nil, e
	}
	h.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	req.GetBody = nil
	req.Header = h
	return s.client(c).Do(req)
}

type streamWriter struct {
	http.ResponseWriter
	sse     bool
	timeout time.Duration
}

func (w streamWriter) Write(b []byte) (int, error) {
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetWriteDeadline(time.Now().Add(w.timeout))
	n, e := w.ResponseWriter.Write(b)
	if e == nil && w.sse {
		e = rc.Flush()
	}
	return n, e
}
func (s *Service) copyResponse(w http.ResponseWriter, r *http.Request, res *http.Response, q *request, cancel context.CancelFunc) {
	status := res.StatusCode
	q.ev.StatusCode = status
	success := status >= 200 && status < 300
	var sample []byte
	if !success && s.ReportFailure != nil {
		defer func() { s.ReportFailure(q.candidate.ID, status, sample) }()
	}
	idle := time.AfterFunc(q.candidate.Idle, cancel)
	defer idle.Stop()
	source, closeDecoders, decodeErr := decodeResponse(res.Body, res.Header)
	defer closeDecoders()
	if decodeErr != nil {
		q.ev.StatusCode = 502
		q.ev.ErrorCode = "unsupported_upstream_content_encoding"
		reject(w, problem(502, q.ev.ErrorCode))
		return
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	sse := media == "text/event-stream" || success && q.candidate.Connector == "codex" && q.ev.Operation == "responses"
	for _, line := range res.Header.Values("Connection") {
		for _, n := range strings.Split(line, ",") {
			res.Header.Del(strings.TrimSpace(n))
		}
	}
	for _, k := range []string{"Connection", "Upgrade", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Keep-Alive", "Transfer-Encoding", "Content-Length", "Content-Encoding", "ETag", "Content-Range", "Accept-Ranges", "Set-Cookie"} {
		res.Header.Del(k)
	}
	if err := q.candidate.Plan.ResponseHeaders(res.Header); err != nil {
		reject(w, problem(502, "response_transform_failed"))
		return
	}
	for k, v := range res.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(status)
	remote, external := res.Body.(*connector.Stream)
	var obs *upstream.Observer
	if !external {
		obs = upstream.NewObserver(q.ev.Operation, sse)
		obs.SetStatus(status)
	}
	var out io.Writer = streamWriter{w, sse, q.candidate.Idle}
	defer http.NewResponseController(w).SetWriteDeadline(time.Time{})
	var presentation *upstream.Presentation
	if success && (q.ev.Operation == "responses" || q.ev.Operation == "web_search") && (sse || media == "application/json" || strings.HasSuffix(media, "+json")) {
		presentation = upstream.NewPresentation(out, sse)
		out = presentation
	}
	if sse && q.candidate.Plan.HasEvents() {
		if presentation == nil {
			presentation = upstream.NewPresentation(out, true)
			out = presentation
		}
		presentation.Transform = q.candidate.Plan.SSEFrame
		presentation.SkipStrip = q.ev.Operation == "chat_completion"
	}
	buf := make([]byte, 64<<10)
	for {
		n, err := source.Read(buf)
		if n > 0 {
			idle.Reset(q.candidate.Idle)
			if !success && s.ReportFailure != nil && len(sample) < 64<<10 {
				sample = append(sample, buf[:min(n, (64<<10)-len(sample))]...)
			}
			if q.ev.TTFTMS == nil {
				ms := int(time.Since(q.ev.StartedAt).Milliseconds())
				q.ev.TTFTMS = &ms
			}
			if external {
				q.facts = remote.Facts
			} else {
				obs.Push(buf[:n])
				q.facts = obs.Snapshot()
			}
			if _, e := out.Write(buf[:n]); e != nil {
				if !q.finalized {
					q.ev.Outcome = "cancelled"
				}
				return
			}
			if sse && success && !q.finalized && q.facts.Terminal != "" {
				if q.facts.Terminal == "completed" {
					q.ev.Outcome = "succeeded"
				} else {
					q.ev.ErrorCode = "upstream_error"
				}
				s.finish(q)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if q.finalized {
				return
			}
			if r.Context().Err() != nil {
				q.ev.Outcome = "cancelled"
			} else {
				q.uncertain = external
				q.ev.ErrorCode = "upstream_body_error"
			}
			panic(http.ErrAbortHandler)
		}
	}
	if q.finalized {
		return
	}
	if external {
		q.facts = remote.Facts
	} else {
		q.facts = obs.Finish()
	}
	if presentation != nil && presentation.Finish() != nil {
		q.ev.Outcome = "cancelled"
		return
	}
	if success && !q.facts.MissingTerminal && q.facts.Terminal != "failed" {
		q.ev.Outcome = "succeeded"
	} else {
		q.ev.ErrorCode = "upstream_error"
	}
}
