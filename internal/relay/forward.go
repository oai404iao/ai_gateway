package relay

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func requestCoding(r *http.Request) string {
	coding := "identity"
	if values := r.Header.Values("Content-Encoding"); len(values) > 0 {
		coding = strings.TrimSpace(strings.Join(values, ","))
	}
	return coding
}

func readJSON(r *http.Request, op, coding string, max int64, input *routing.Input) ([]byte, *ws.Error) {
	if coding != "identity" && (op != "responses" || coding != "zstd") {
		return nil, failure(415, "request_content_encoding_unsupported", "content_encoding", "Request body content encoding is unsupported. POST /v1/responses accepts identity or zstd; other JSON endpoints accept identity only.")
	}
	encoded := &io.LimitedReader{R: r.Body, N: max + 1}
	var source io.Reader = encoded
	if coding == "zstd" {
		z, err := zstd.NewReader(encoded, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max)+1<<20))
		if err != nil {
			return nil, invalidEncoding()
		}
		defer z.Close()
		source = z
	}
	var block [32 << 10]byte
	var b []byte
	decoded := io.LimitReader(source, max+1)
	for {
		n, err := decoded.Read(block[:])
		if encoded.N == 0 || int64(n) > max-int64(len(b)) {
			return nil, problem("request_too_large")
		}
		if n > 0 {
			if !input.Reserve(int64(len(b)) + int64(n)) {
				return nil, problem("gateway_busy")
			}
			b = append(b, block[:n]...)
		}
		if err == io.EOF {
			return b, nil
		}
		if err != nil || r.Context().Err() != nil {
			if coding == "zstd" {
				return nil, invalidEncoding()
			}
			return nil, failure(400, "invalid_request", "body", "Request body could not be read.")
		}
	}
}
func invalidEncoding() *ws.Error {
	return failure(400, "request_content_encoding_invalid", "body", "The zstd-compressed Responses request body could not be decoded.")
}
func parseGeminiTarget(path string) (prefix, model, action string, ok bool) {
	for _, p := range []string{"/v1beta/models/", "/v1/models/"} {
		if rest, found := strings.CutPrefix(path, p); found {
			idx := strings.LastIndexByte(rest, ':')
			if idx <= 0 {
				return "", "", "", false
			}
			model = rest[:idx]
			action = rest[idx+1:]
			if action != "generateContent" && action != "streamGenerateContent" {
				return "", "", "", false
			}
			if strings.TrimSpace(model) == "" || strings.ContainsAny(model, "/\x00") || utf8.RuneCountInString(model) > 300 {
				return "", "", "", false
			}
			return p, model, action, true
		}
	}
	return "", "", "", false
}

func (s *Service) forwardGemini(w http.ResponseWriter, r *http.Request) {
	if _, _, _, ok := parseGeminiTarget(r.URL.Path); !ok {
		http.NotFound(w, r)
		return
	}
	s.forward(w, r, "gemini_generate_content")
}

func (s *Service) forward(w http.ResponseWriter, r *http.Request, op string) {
	start := time.Now().UTC()
	client, stop := context.WithTimeout(r.Context(), upstream.RequestLimit)
	defer stop()

	r = r.WithContext(client)
	deadlines := &deadlineWriter{ResponseWriter: w}
	if enc, ok := w.(*encodedResponse); ok {
		deadlines.ResponseWriter = enc.Unwrap()
		enc.ResponseWriter = deadlines
	} else {
		w = deadlines
	}
	deadline, _ := client.Deadline()
	done := make(chan struct{})
	shutdown := context.AfterFunc(s.shutdown, func() {
		stop()
		deadlines.interrupt()
		close(done)
	})
	defer func() {
		if !shutdown() {
			<-done
		}
	}()
	snap, key, e := s.authenticate(r)
	if e != nil {
		reject(w, e)
		return
	}
	limits := snap.Settings.Limits
	if op == "images_edit" {
		if r.ContentLength > limits.Edit {
			reject(w, imageError(body.ErrTooLarge))
			return
		}
	} else if r.ContentLength > limits.Body {
		reject(w, problem("request_too_large"))
		return
	}
	coding := requestCoding(r)
	var size int64
	if op != "images_edit" && coding == "identity" && r.ContentLength > 0 {
		size = r.ContentLength
	}
	input, release, e := s.admit(key, op, size)
	if e != nil {
		reject(w, e)
		return
	}
	req := &request{key: key, release: release}
	req.life.AdmittedMS = elapsed(start, time.Now())
	defer req.release()
	defer input.Release()
	wire := &wireUpload{ReadCloser: r.Body, writer: deadlines, hard: deadline, idle: s.UploadIdleTimeout}
	r.Body = wire
	uploadDone := make(chan struct{})
	off := context.AfterFunc(s.accepting, func() { deadlines.stopUpload(); close(uploadDone) })
	endUpload := sync.OnceFunc(func() {
		if !off() {
			<-uploadDone
		}
	})
	defer endUpload()
	rejectUpload := func(p *ws.Error) {
		if s.Runtime.Stopped() {
			reject(w, ws.ShuttingDown())
			if enc, ok := w.(*encodedResponse); ok {
				_ = enc.finish()
			}
			return
		}
		if s.shutdown.Err() != nil || disconnected(wire.readErr) {
			return
		}
		// HTTP/1 cancels the context on read failure, even when a half-closed peer can receive the error.
		h1Failure := r.ProtoMajor == 1 && wire.readErr != nil
		if client.Err() == context.Canceled && !h1Failure {
			return
		}
		// net/http replaces the underlying read error while parsing chunk trailers.
		if isTimeout(wire.readErr) || (h1Failure && wire.expired && client.Err() != nil && slices.Contains(r.TransferEncoding, "chunked")) {
			s.uploadTimeouts.Add(1)
			p = problem("request_body_timeout")
		}
		reject(w, p)
		if enc, ok := w.(*encodedResponse); ok && client.Err() != nil {
			_ = enc.finish()
		}
	}
	req.in.client = clientinfo.FromHeader(r.Header, op)
	// At EOF net/http merges even undeclared fields into r.Trailer.
	if len(r.Trailer) > 0 {
		req.in.declaredTrailers = slices.Sorted(maps.Keys(r.Trailer))
	}
	headers := policy.Header(r.Header)
	var in policy.Request
	var edit *body.Multipart
	var err error
	if op == "images_edit" {
		edit, err = s.ImageSpool.Edit(r, s.ImageDir, s.ImageMemory, limits.Edit, limits.File)
		if err != nil {
			rejectUpload(imageError(err))
			return
		}
		defer edit.Close()
		in.Model = edit.Model
	} else {
		b, p := readJSON(r, op, coding, limits.Body, input)
		if p != nil {
			rejectUpload(p)
			return
		}
		in, err = policy.ParseInbound(op, b, headers, &req.in.client)
		if err == policy.ErrTier {
			in.Tier = "<invalid>"
		} else if err != nil {
			reject(w, invalidRequest(err))
			return
		}
		if op == "gemini_generate_content" {
			_, pathModel, action, ok := parseGeminiTarget(r.URL.Path)
			if !ok {
				http.NotFound(w, r)
				return
			}
			in.Model = pathModel
			in.Stream = action == "streamGenerateContent"
		}
		if profile, ok := continuation.SourceProfile(op, string(req.in.client.Kind)); ok && in.Stream {
			req.in.profile, req.in.received = profile, b
		}
	}
	endUpload()
	if s.Runtime.Stopped() {
		rejectUpload(ws.ShuttingDown())
		return
	}
	if client.Err() != nil || s.shutdown.Err() != nil {
		return
	}
	snap = s.Runtime.View()
	if snap == nil {
		if s.Runtime.Stopped() {
			reject(w, ws.ShuttingDown())
			return
		}
		reject(w, problem("configuration_unavailable"))
		return
	}
	req.key = snap.Resolve(key)
	if req.key == nil {
		reject(w, problem("invalid_api_key"))
		return
	}
	req.in.Request, req.in.edit, req.in.headers = in, edit, headers
	retry, e := s.prepare(snap, req, op, r, ws.Route{}, start)
	if e != nil {
		writeProblem(w, op, e)
		return
	}
	defer func() {
		q := retry.current
		if prior := retry.lastResponse; prior != nil && q != prior && s.Runtime.Stopped() && (q.stage == prepareFailed || q.stage == transport.NotSent) {
			q.releaseAttempt()
			prior.ev.DeliveryOutcome = q.ev.DeliveryOutcome
			q = prior
		}
		s.finish(q, r)
	}()
	for s.httpAttempt(w, r, retry) {
	}
}
