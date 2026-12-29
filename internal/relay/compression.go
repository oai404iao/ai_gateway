package relay

import (
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

var quality = regexp.MustCompile(`^[qQ]=(0(?:\.[0-9]{0,3})?|1(?:\.0{0,3})?)$`)

func acceptedCoding(values []string) string {
	weights := make(map[string]float64)
	for _, line := range values {
		for item := range strings.SplitSeq(line, ",") {
			coding, param, hasParam := strings.Cut(item, ";")
			coding = strings.ToLower(strings.TrimSpace(coding))
			if coding == "x-gzip" {
				coding = "gzip"
			}
			weight := 1.0
			if hasParam {
				param = strings.TrimSpace(param)
				if !quality.MatchString(param) {
					continue
				}
				weight, _ = strconv.ParseFloat(param[2:], 64)
			}
			weights[coding] = weight
		}
	}
	var best string
	var score float64
	for _, name := range []string{"zstd", "br", "gzip", "deflate", "identity"} {
		q, ok := weights[name]
		if !ok {
			q = weights["*"]
		}
		if q > score {
			best, score = name, q
		}
	}
	if best == "" {
		_, wild := weights["*"]
		_, identity := weights["identity"]
		if !wild && !identity {
			return "identity"
		}
	}
	return best
}

func compression(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" && r.URL.Path != "/v1/models" || r.Method == "HEAD" || r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		coding := acceptedCoding(r.Header.Values("Accept-Encoding"))
		if coding == "" {
			w.Header().Set("Vary", "Accept-Encoding")
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		out := &encodedResponse{ResponseWriter: w, coding: coding}
		next.ServeHTTP(out, r)
		if r.Context().Err() != nil {
			return
		}
		if err := out.finish(); err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}

func (w *encodedResponse) finish() error {
	if w.encoder != nil {
		enc := w.encoder
		w.encoder = nil
		return enc.Close()
	}
	if !w.sent {
		w.send()
		if len(w.prefix) > 0 {
			n, err := w.ResponseWriter.Write(w.prefix)
			if err == nil && n != len(w.prefix) {
				return io.ErrShortWrite
			}
			return err
		}
	}
	return nil
}

// Keep only the first KiB until we know whether compression is worthwhile.
type encodedResponse struct {
	http.ResponseWriter
	coding  string
	status  int
	sent    bool
	prefix  []byte
	encoder io.WriteCloser
}

func (w *encodedResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *encodedResponse) send() {
	w.sent = true
	if w.status == 0 {
		w.status = 200
	}
	w.ResponseWriter.WriteHeader(w.status)
}
func (w *encodedResponse) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status < 200 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.status = status
	h := w.Header()
	media := strings.ToLower(strings.TrimSpace(strings.SplitN(h.Get("Content-Type"), ";", 2)[0]))
	if status == 204 || status == 304 || status == 206 || h.Get("Content-Range") != "" || h.Get("Content-Encoding") != "" || media == "text/event-stream" || strings.HasPrefix(media, "image/") || strings.HasPrefix(media, "application/grpc") {
		w.send()
		return
	}
	h.Add("Vary", "Accept-Encoding")
	if w.coding == "identity" {
		w.send()
	}
}
func (w *encodedResponse) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	if w.encoder != nil {
		return w.encoder.Write(b)
	}
	if w.sent {
		return w.ResponseWriter.Write(b)
	}
	if len(w.prefix)+len(b) < 1024 {
		w.prefix = append(w.prefix, b...)
		return len(b), nil
	}
	var err error
	switch w.coding {
	case "gzip":
		w.encoder, err = gzip.NewWriterLevel(w.ResponseWriter, gzip.BestSpeed)
	case "deflate":
		w.encoder, err = zlib.NewWriterLevel(w.ResponseWriter, zlib.BestSpeed)
	case "br":
		w.encoder = brotli.NewWriterLevel(w.ResponseWriter, 1)
	case "zstd":
		w.encoder, err = zstd.NewWriter(w.ResponseWriter, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest))
	}
	if err != nil {
		return 0, err
	}
	h := w.Header()
	h.Set("Content-Encoding", w.coding)
	for _, name := range []string{"Content-Length", "Accept-Ranges", "ETag", "Content-MD5", "Digest", "Content-Digest", "Repr-Digest"} {
		h.Del(name)
	}
	w.send()
	if len(w.prefix) > 0 {
		if _, err = w.encoder.Write(w.prefix); err != nil {
			return 0, err
		}
		w.prefix = nil
	}
	return w.encoder.Write(b)
}
