package relay

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/pipeline"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

type streamWriter struct {
	http.ResponseWriter
	client    context.Context
	sse       bool
	timeout   time.Duration
	delivered *upstream.Presentation
}

func (q *attempt) streamWriter(w http.ResponseWriter, client context.Context, sse bool) streamWriter {
	if enc, ok := w.(*encodedResponse); ok {
		enc.ResponseWriter = timedWriter{enc.ResponseWriter, &q.timing.FirstWrite}
	} else {
		w = timedWriter{w, &q.timing.FirstWrite}
	}
	return streamWriter{w, client, sse, q.candidate.Idle, q.delivered}
}

type jsonCommitWriter struct {
	http.ResponseWriter
	commit func()
}

func (w jsonCommitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w jsonCommitWriter) Write(body []byte) (int, error) {
	w.commit()
	return w.ResponseWriter.Write(body)
}

func (w streamWriter) flush() error {
	// A buffered Write can succeed after disconnect. A successful flush ends delivery.
	if err := w.client.Err(); err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w streamWriter) writeDeadline() time.Time {
	limit := time.Now().Add(w.timeout)
	if hard, ok := w.client.Deadline(); ok && hard.Before(limit) {
		return hard
	}
	return limit
}

func (w streamWriter) Write(b []byte) (int, error) {
	if err := w.client.Err(); err != nil {
		return 0, err
	}
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetWriteDeadline(w.writeDeadline())
	n, e := w.ResponseWriter.Write(b)
	if e == nil && n != len(b) {
		e = io.ErrShortWrite
	}
	if e == nil && w.sse {
		e = w.flush()
		if e == nil && w.delivered != nil {
			_, _ = w.delivered.Write(b)
		}
	}
	return n, e
}

// A blocking decoder read cannot be polled. Keep exactly one reader, and join it
// before the handler reuses the buffer or closes the decoder.
func readBefore(deadline *time.Timer, read func(), onTimeout func() bool, cancel context.CancelFunc) bool {
	done := make(chan struct{})
	go func() { read(); close(done) }()
	select {
	case <-done:
		return true
	case <-deadline.C:
		ok := onTimeout()
		if !ok {
			cancel()
		}
		<-done
		return ok
	}
}

func (s *Service) copyResponse(w http.ResponseWriter, r *http.Request, res *http.Response, q *attempt, ctx context.Context, cancel context.CancelFunc, stopClient func() bool, cfg *routing.Settings) {
	status := res.StatusCode
	q.ev.StatusCode = status
	success := status >= 200 && status < 300
	q.upstreamHeaders = res.Header.Clone()
	feedbackSent := false
	handled := false
	if success {
		defer func() {
			if !feedbackSent && (q.facts.FailureCode() != "" || q.facts.Terminal == "failed") {
				handled = s.observeFailure(ctx, q, status, q.facts.FailureCode(), q.upstreamHeaders)
			}
			if !handled {
				q.executionFeedback(cfg, r.Context().Err() == nil && s.shutdown.Err() == nil && q.phase != draining)
			}
		}()
	}
	idle := time.AfterFunc(q.candidate.Idle, cancel)
	defer idle.Stop()
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	sse := media == "text/event-stream" || success && q.spec().Stream == provider.Required
	q.source = "json"
	if sse {
		q.source = "sse"
	}
	canDrain := success && sse && s.CancelDrainTimeout > 0 && (q.ev.Operation == "responses" || q.ev.Operation == "chat_completion" || q.ev.Operation == "anthropic_messages" || q.ev.Operation == "gemini_generate_content") && stopClient()
	var startDrain func() time.Time
	if canDrain {
		var stop func()
		startDrain, stop = s.drainClock(ctx, r.Context(), cancel, q)
		defer stop()
	}
	q.capture.Response(status, res.Header, sse)
	var source io.Reader
	var closeDecoders func()
	var decodeErr error
	defer func() {
		if closeDecoders != nil {
			closeDecoders()
		}
	}()
	defer func() { q.timing.DeliveryEnd = time.Now() }()
	// gzip and deflate may read the upstream body while constructing the decoder.
	decode := func() { source, closeDecoders, decodeErr = provider.DecodeResponse(res.Body, q.upstreamHeaders) }
	rejectCoding := func() {
		q.ev.StatusCode = 502
		q.ev.ErrorCode = "upstream_content_encoding_unsupported"
		reject(w, problem(q.ev.ErrorCode))
	}
	if !success || !sse {
		decode()
		if decodeErr != nil {
			rejectCoding()
			return
		}
	}
	if err := q.prepareResponseHeaders(res.Header); err != nil {
		q.ev.DeliveryOutcome = "transform_failed"
		q.ev.ErrorCode, q.ev.StatusCode = "response_transform_failed", 502
		reject(w, problem(q.ev.ErrorCode))
		return
	}
	convertedJSON := !sse && q.ev.TargetOperation != q.ev.Operation
	commit := func() {
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		if sse && (media != "text/event-stream" || res.Header.Get("Content-Type") == "") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else if convertedJSON {
			w.Header().Set("Content-Type", "application/json")
		}
		q.committed = true
		w.WriteHeader(status)
	}
	obs := provider.ResponseObserver(q.provider, q.ev.TargetOperation, sse, status, q.out)
	if q.capture != nil {
		obs.CaptureDiagnostics()
	}
	if success && sse && q.bridge != nil && q.candidate.ResponsesContinuation == "observe" {
		q.beginProof(ctx)
	}
	writer := q.streamWriter(w, r.Context(), sse)
	defer http.NewResponseController(w).SetWriteDeadline(time.Time{})
	var out io.Writer = writer
	presentationWriter := writer
	if convertedJSON {
		presentationWriter.ResponseWriter = jsonCommitWriter{writer.ResponseWriter, commit}
	}
	presentation := q.responsePresentation(ctx, presentationWriter, success, media)
	if presentation != nil {
		defer presentation.Close()
		out = presentation
	}
	buf := make([]byte, 64<<10)
	var deadline *time.Timer
	if success && sse {
		deadline = time.NewTimer(100 * time.Millisecond)
		defer deadline.Stop()
	} else if !convertedJSON {
		commit()
	}
	deliveryError := func(err error) {
		q.deliveryError(r.Context(), err)
		if !q.committed && errors.Is(err, upstream.ErrResponseTransform) {
			q.ev.StatusCode = 502
			writeProblem(w, q.ev.Operation, problem(q.ev.ErrorCode))
		}
	}
	used := 0
	deliver := func() bool {
		if r.Context().Err() != nil {
			q.ev.DeliveryOutcome = "disconnected"
			return false
		}
		if !q.committed && !convertedJSON {
			commit()
			if !q.facts.ProtocolEvent {
				rc := http.NewResponseController(w)
				_ = rc.SetWriteDeadline(writer.writeDeadline())
				if e := rc.Flush(); e != nil && !errors.Is(e, http.ErrNotSupported) {
					q.deliveryError(r.Context(), e)
					return false
				}
			}
		}
		if used > 0 {
			_, err := out.Write(buf[:used:used])
			used = 0
			if err != nil {
				deliveryError(err)
				return false
			}
		}
		return true
	}
	preRead := func(dst []byte) (n int, err error, deliveryOK bool) {
		deliveryOK = readBefore(deadline, func() {
			if source == nil {
				decode()
			}
			if decodeErr != nil {
				err = decodeErr
				return
			}
			n, err = source.Read(dst)
		}, deliver, func() {
			if canDrain && q.ev.DeliveryOutcome == "disconnected" {
				startDrain()
			} else {
				cancel()
			}
		})
		return n, err, deliveryOK
	}
	drain := func(p []byte, n int, err error) {
		if canDrain && q.ev.DeliveryOutcome == "disconnected" {
			s.drainSSE(ctx, q, startDrain(), idle, obs, source, p, n, err)
		}
	}
	var tail *time.Timer
	var tailDeadline time.Time
	defer func() {
		if tail != nil {
			tail.Stop()
		}
	}()
	for reads := 0; ; reads++ {
		if canDrain && source != nil && r.Context().Err() != nil {
			q.ev.DeliveryOutcome = "disconnected"
			drain(buf, 0, nil)
			return
		}
		var n int
		var err error
		deliveryOK := true
		if canDrain && q.committed && q.facts.UsageState == "final" {
			// Only the live client needs the Chat tail. No usage remains to drain.
			stop := context.AfterFunc(r.Context(), cancel)
			n, err = source.Read(buf)
			stop()
		} else if q.committed || convertedJSON {
			n, err = source.Read(buf)
		} else {
			offset := used
			n, err, deliveryOK = preRead(buf[offset:])
			if deliveryOK && decodeErr != nil && !q.committed && r.Context().Err() == nil {
				rejectCoding()
				return
			}
			if used != offset {
				copy(buf, buf[offset:offset+n])
			}
		}
		if canDrain && (deliveryOK && r.Context().Err() != nil || q.ev.DeliveryOutcome == "disconnected") {
			q.ev.DeliveryOutcome = "disconnected"
			drain(buf[used:], n, err)
			return
		}
		chunk := buf[used : used+n]
		consumed, facts := q.observeBodyChunk(obs, chunk, err)
		if q.raw != nil {
			_, _ = q.raw.Write(chunk[:consumed])
		}
		used += consumed
		waitingDone := sse && q.ev.TargetOperation == "chat_completion" && (facts.ChatFinished || facts.ChatSummary)
		if waitingDone && tail == nil {
			tailDeadline = time.Now().Add(2 * time.Second)
			tail = time.AfterFunc(time.Until(tailDeadline), cancel)
		}
		if !waitingDone && tail != nil {
			tail.Stop()
			tail = nil
		}
		if consumed > 0 {
			idle.Reset(q.candidate.Idle)
			q.capture.Push(chunk[:consumed])
		}
		if !deliveryOK {
			return
		}
		if !q.committed && !convertedJSON {
			if q.facts.Terminal == "failed" {
				// Preserve the upstream SSE contract, but apply rejection feedback before exposing the stream.
				handled = s.observeFailure(r.Context(), q, status, q.facts.FailureCode(), q.upstreamHeaders)
				feedbackSent = true
			}
			if !q.facts.ProtocolEvent && !q.facts.Malformed && q.facts.Terminal == "" && err == nil && used < len(buf) && reads < 15 && q.facts.Events < 16 {
				continue
			}
		}
		if !deliver() {
			drain(buf, 0, err)
			return
		}
		if tail != nil && !time.Now().Before(tailDeadline) && facts.Terminal == "" {
			// A tail timeout is neither [DONE] nor clean EOF.
			q.ev.DeliveryOutcome = "delivered"
			q.ev.ErrorCode = "upstream_incomplete"
			return
		}
		if err == io.EOF || facts.Terminal != "" || facts.Malformed {
			break
		}
		if err != nil {
			q.ev.DeliveryOutcome = "delivered"
			switch {
			case r.Context().Err() != nil:
				q.ev.DeliveryOutcome = "disconnected"
			case ctx.Err() != nil:
				q.ev.ErrorCode = "upstream_idle_timeout"
			default:
				q.ev.ErrorCode = "upstream_body_error"
			}
			panic(http.ErrAbortHandler)
		}
	}
	if err := writer.finish(presentation); err != nil {
		deliveryError(err)
		return
	}
	q.ev.DeliveryOutcome = "delivered"
	q.publishProof(r.Context(), presentation)
}

func (q *attempt) prepareResponseHeaders(h http.Header) error {
	for _, line := range h.Values("Connection") {
		for _, n := range strings.Split(line, ",") {
			h.Del(strings.TrimSpace(n))
		}
	}
	for _, k := range []string{"Connection", "Upgrade", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Keep-Alive", "Transfer-Encoding", "Content-Length", "Content-Encoding", "ETag", "Content-Range", "Accept-Ranges", "Set-Cookie"} {
		h.Del(k)
	}
	return q.candidate.Plan.ResponseHeaders(h)
}

func (q *attempt) responsePresentation(ctx context.Context, writer streamWriter, success bool, media string) *upstream.Presentation {
	jsonLike := writer.sse || media == "application/json" || strings.HasSuffix(media, "+json")
	plan := q.pipeline()
	cross := plan.Options.Source != plan.Options.Target
	strip := success && (q.ev.Operation == "responses" || q.ev.Operation == "web_search") && jsonLike
	restore := success && q.identityMap != nil && q.ev.Operation == "responses" && jsonLike
	if !cross && !strip && !restore && !(writer.sse && plan.DSL.HasEvents()) && !(success && jsonLike && plan.HasText()) {
		return nil
	}
	if plan.Options.Source == "chat_completion" && cross && writer.sse {
		plan.Options.IncludeUsage = pipeline.IncludeUsage(q.in.Body)
	}
	status := q.ev.UpstreamStatusCode
	if success {
		status = 200
	}
	presentation := plan.Presentation(ctx, writer, writer.sse, status)
	if restore {
		presentation.PostProcess = func(payload []byte) []byte {
			return q.identityMap.RestoreResponseJSON(ctx, payload)
		}
	}
	return presentation
}

func (q *attempt) observeBodyChunk(obs upstream.Observation, chunk []byte, err error) (int, upstream.Facts) {
	if q.observedError {
		return len(chunk), upstream.Facts{}
	}
	used := 0
	for used < len(chunk) {
		size := obs.PushEvent(chunk[used:])
		if size == 0 {
			break
		}
		used += size
		q.timing.Observe(obs.Snapshot())
	}
	facts := obs.Snapshot()
	if err == io.EOF {
		facts = obs.Finish()
		q.timing.Observe(facts)
	}
	// Replay can fail before reaching the EOF already observed during error sampling.
	if q.facts.Terminal == "" || facts.Terminal != "" {
		q.facts = facts
	}
	return used, facts
}

func (w streamWriter) finish(presentation *upstream.Presentation) error {
	if presentation != nil {
		if err := presentation.Finish(); err != nil {
			return err
		}
	}
	if encoded, ok := w.ResponseWriter.(*encodedResponse); ok {
		if err := encoded.finish(); err != nil {
			return err
		}
	}
	if !w.sse {
		if err := w.flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	return nil
}

func (q *attempt) deliveryError(ctx context.Context, err error) {
	var timeout net.Error
	switch {
	case errors.Is(err, upstream.ErrResponseTransform):
		q.ev.DeliveryOutcome, q.ev.ErrorCode = "transform_failed", "response_transform_failed"
	case errors.As(err, &timeout) && timeout.Timeout():
		q.ev.DeliveryOutcome, q.ev.ErrorCode = "write_failed", "downstream_write_timeout"
	case ctx.Err() != nil || disconnected(err):
		q.ev.DeliveryOutcome = "disconnected"
	default:
		q.ev.DeliveryOutcome, q.ev.ErrorCode = "write_failed", "downstream_write_failed"
	}
}
