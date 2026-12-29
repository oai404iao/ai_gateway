package provider

import (
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func DecodeResponse(src io.Reader, h http.Header) (io.Reader, func(), error) {
	var stack []string
	var closers []io.Closer
	closeAll := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i].Close()
		}
	}
	for _, line := range h.Values("Content-Encoding") {
		for token := range strings.SplitSeq(line, ",") {
			code := strings.ToLower(strings.TrimSpace(token))
			if code == "" || code == "identity" {
				continue
			}
			stack = append(stack, code)
			if len(stack) > 4 {
				return nil, closeAll, errors.New("excessive coding depth")
			}
		}
	}
	for i := len(stack) - 1; i >= 0; i-- {
		var r io.ReadCloser
		var err error
		switch stack[i] {
		case "gzip", "x-gzip":
			r, err = gzip.NewReader(src)
		case "deflate":
			r, err = zlib.NewReader(src)
		case "br":
			src = brotli.NewReader(src)
			continue
		case "zstd":
			z, e := zstd.NewReader(src, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
			if e != nil {
				return nil, closeAll, e
			}
			r = z.IOReadCloser()
		default:
			return nil, closeAll, errors.New("unsupported content coding")
		}
		if err != nil {
			return nil, closeAll, err
		}
		closers = append(closers, r)
		src = r
	}
	return src, closeAll, nil
}
