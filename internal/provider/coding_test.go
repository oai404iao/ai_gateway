package provider

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func TestStackedContentCoding(t *testing.T) {
	const event = "data: [DONE]\n\n"
	var buf bytes.Buffer
	z, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	b := brotli.NewWriter(z)
	d := zlib.NewWriter(b)
	g := gzip.NewWriter(d)
	if _, err := io.WriteString(g, event); err != nil {
		t.Fatal(err)
	}
	for _, w := range []io.Closer{g, d, b, z} {
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	r, done, err := DecodeResponse(&buf, http.Header{"Content-Encoding": {"X-Gzip, deflate", "identity, br, zstd"}})
	defer done()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || string(got) != event {
		t.Fatalf("%q %v", got, err)
	}
	for _, v := range []string{"gzip,br,zstd,gzip,br", "bogus", "gzip"} {
		_, done, err := DecodeResponse(bytes.NewReader(nil), http.Header{"Content-Encoding": {v}})
		done()
		if err == nil {
			t.Error(v)
		}
	}
}
