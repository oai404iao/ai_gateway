package relay

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestNegotiatedCompression(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		accept, want string
		status       int
	}{
		{"gzip", "gzip", 200}, {"gzip;q=0.2, br;q=1, zstd;q=0.5, identity;q=0.1", "br", 200}, {"deflate", "deflate", 200}, {"gzip,br,zstd", "zstd", 200}, {"br;q=0, *;q=0.5", "zstd", 200}, {"gzip;q=0", "", 200}, {"br;q=0.5,identity", "", 200}, {"gzip;q=0, *;q=0", "", 406}, {"unknown", "", 200},
	} {
		t.Run(tc.accept, func(t *testing.T) {
			payload := strings.Repeat("中文", 2048)
			called := false
			h := compression(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Digest", "obsolete")
				w.Header().Set("Vary", "Origin")
				w.WriteHeader(200)
				for i := 0; i < len(payload); i += 17 {
					io.WriteString(w, payload[i:min(i+17, len(payload))])
				}
			}))
			req := httptest.NewRequest("POST", "/v1/responses", nil)
			req.Header.Set("Accept-Encoding", tc.accept)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			res := w.Result()
			defer res.Body.Close()
			if res.StatusCode != tc.status || res.Header.Get("Content-Encoding") != tc.want {
				t.Fatal(res.Status, res.Header)
			}
			if tc.status == 406 {
				if called {
					t.Fatal("dispatched unacceptable request")
				}
				return
			}
			if tc.want != "" && res.Header.Get("Digest") != "" {
				t.Fatal("stale digest")
			}
			vary := strings.Join(res.Header.Values("Vary"), ",")
			if !strings.Contains(vary, "Origin") || !strings.Contains(vary, "Accept-Encoding") {
				t.Fatal(vary)
			}
			reader, closeAll, err := provider.DecodeResponse(res.Body, res.Header)
			defer closeAll()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(reader)
			if err != nil || !bytes.Equal(raw, []byte(payload)) {
				t.Fatalf("bytes=%d err=%v", len(raw), err)
			}
		})
	}
}

func TestCompressionBypass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		media, rangeHeader string
		size               int
	}{{"text/event-stream; charset=utf-8", "", 2048}, {"application/json", "bytes=0-2047", 2048}, {"application/json", "", 1023}, {"image/png", "", 2048}} {
		payload := strings.Repeat("x", tc.size)
		r := httptest.NewRequest("POST", "/v1/responses", nil)
		r.Header.Set("Accept-Encoding", "gzip")
		r.Header.Set("Range", tc.rangeHeader)
		w := httptest.NewRecorder()
		compression(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.media)
			io.WriteString(w, payload)
		})).ServeHTTP(w, r)
		if w.Body.String() != payload || w.Header().Get("Content-Encoding") != "" {
			t.Fatal(tc)
		}
	}
}
