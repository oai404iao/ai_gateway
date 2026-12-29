package relay_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"golang.org/x/sys/unix"
)

func editService(t *testing.T, up http.Handler) *relay.Service {
	t.Helper()
	mock := httptest.NewServer(up)
	t.Cleanup(mock.Close)
	s := publicationOperation(t, mock.URL, "images_edit")
	check(t, s.Runtime.Reload(t.Context(), s.DB, s.SQLite))
	snap := s.Runtime.Current()
	snap.Settings.Health.Threshold = 1
	snap.Settings.Retry.Enabled = true
	snap.Settings.Retry.Max = 1
	route := snap.Routes[[2]string{"images_edit", "client-model"}]
	c := route.Candidates[0]
	backup := *c
	backup.Priority, backup.Model = 1, "backup"
	route.Candidates = append(route.Candidates, &backup)
	c.Provider, c.Auth, c.Settings, c.Data = "codex", "oauth", nil, codex.CredentialData{AccountID: "mock-account"}
	s.ImageMemory = 1 << 20
	s.ImageSpool.MaxBytes = 1 << 30
	if os.Getenv("GATEWAY_TEST_SPOOL_VOLUME") != "" {
		s.ImageSpool.MinFreeBytes = 5 << 30
	}
	dir, err := os.MkdirTemp(os.Getenv("GATEWAY_TEST_SPOOL_VOLUME"), "spool-")
	check(t, err)
	t.Cleanup(func() { check(t, os.Remove(dir)) })
	s.ImageDir = dir
	t.Logf("transport=%s spool=%s", c.Transport, dir)
	t.Cleanup(s.Close)
	return s
}

const editHeader = "--abc\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nclient-model\r\n--abc\r\nContent-Disposition: form-data; name=\"prompt\"\r\n\r\nhello\r\n--abc\r\nContent-Disposition: form-data; name=\"image\"; filename=\"one.png\"\r\nContent-Type: image/png\r\n\r\n"
const editTail = "\r\n--abc--\r\n"

func editRequest(t *testing.T, n int64) *http.Request {
	src, err := os.Open("/dev/zero")
	check(t, err)
	t.Cleanup(func() { src.Close() })
	req := httptest.NewRequest("POST", "/v1/images/edits", io.MultiReader(strings.NewReader(editHeader), io.LimitReader(src, n), strings.NewReader(editTail)))
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "multipart/form-data; boundary=abc")
	return req
}

func TestEditSpoolVolume(t *testing.T) {
	t.Parallel()
	var calls, received atomic.Int64
	s := editService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil || r.URL.Path != "/images/edits" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("upstream path=%s error=%v", r.URL.Path, err)
		}
		received.Store(n)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"b64_json":"aA=="}],"usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	if os.Getenv("GATEWAY_TEST_SPOOL_VOLUME") != "" {
		var tmp, disk unix.Statfs_t
		check(t, unix.Statfs(os.TempDir(), &tmp))
		check(t, unix.Statfs(s.ImageDir, &disk))
		if tmp.Blocks*uint64(tmp.Bsize) != 64<<20 || tmp.Fsid == disk.Fsid {
			t.Fatal("expected isolated 64 MiB temporary filesystem")
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, editRequest(t, 49<<20))
	check(t, s.Drain(t.Context()))
	v := s.ImageSpool.Stats(s.ImageDir)
	t.Logf("status=%d calls=%d received=%d stats=%+v response=%s", w.Code, calls.Load(), received.Load(), v, w.Body)
	if w.Code != 200 || calls.Load() != 1 || received.Load() <= 64<<20 || v.Total != 2 || v.Active != 0 || v.Bytes != 0 || v.Written != 49<<20+uint64(len(editHeader+editTail))+uint64(received.Load()) || v.Failures != 0 {
		t.Fatal("expected one complete Codex upload and both files released")
	}
	var paid int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS REAL)>0`).Scan(&paid))
	if paid != 1 {
		t.Fatal(paid)
	}
}

func TestEditSpoolCapture(t *testing.T) {
	t.Parallel()
	s := editService(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") }))
	ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	req := editRequest(t, 2<<20)
	req.Body = io.NopCloser(io.MultiReader(io.LimitReader(req.Body, 2<<20), &heldBody{strings.NewReader(""), ready, resume}))
	w := httptest.NewRecorder()
	h := s.Handler()
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	select {
	case <-ready:
	case <-done:
		t.Fatal(w.Code, w.Body)
	}
	v := s.ImageSpool.Stats(s.ImageDir)
	var size int64
	fds, err := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		path := "/proc/self/fd/" + fd.Name()
		name, _ := os.Readlink(path)
		if strings.HasPrefix(name, s.ImageDir+"/") {
			var info os.FileInfo
			info, err = os.Stat(path)
			if err == nil {
				size = info.Size()
			}
			break
		}
	}
	close(resume)
	<-done
	check(t, err)
	after := s.ImageSpool.Stats(s.ImageDir)
	t.Logf("paused size=%d stats=%+v after=%+v", size, v, after)
	if size != 2<<20 || v.Active != 1 || v.Bytes != size || v.Written != uint64(size) || after.Active != 0 || after.Bytes != 0 || w.Code != 400 {
		t.Fatal("capture accounting mismatch")
	}
}

func TestEditSpoolConversionFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		input, limit, written int64
	}{
		{"directory", 49 << 20, 1 << 30, 0},
		{"write", 2 << 20, 2<<20 + int64(len(editHeader+editTail)) + 80<<10, 64 << 10},
		{"flush", 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := editService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
			s.ImageSpool.MaxBytes = tc.limit
			b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
			s.ProxyLog = slog.New(b)
			w := httptest.NewRecorder()
			h := s.Handler()
			done := make(chan struct{})
			req := editRequest(t, tc.input)
			go func() { defer close(done); h.ServeHTTP(w, req) }()
			select {
			case <-done:
				t.Fatal(w.Code, w.Body)
			case <-b.admitted:
			}
			var id string
			var original uint64
			func() {
				defer close(b.resume)
				check(t, s.DB.QueryRow(`SELECT id FROM request_intents WHERE api_operation='images_edit'`).Scan(&id))
				original = s.ImageSpool.Stats(s.ImageDir).Written
				if tc.name == "directory" {
					check(t, os.Chmod(s.ImageDir, 0777))
				}
			}()
			<-done
			check(t, s.Drain(t.Context()))
			var pending, receipts, facts int
			var code, delivery, model, kind string
			check(t, s.DB.QueryRow(`SELECT error_code,delivery_outcome,upstream_model,provider_kind FROM request_logs WHERE id=$1`, id).Scan(&code, &delivery, &model, &kind))
			t.Logf("log=%s delivery=%s provider=%s model=%s", code, delivery, kind, model)
			if code != "image_body_spool_unavailable" || delivery != "delivered" || kind != "codex" || model != "upstream-alias" {
				t.Error("wrong local failure attribution")
			}
			var cost, balance, used float64
			check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements),
 (SELECT count(*) FROM request_metering_facts WHERE id=$1 AND upstream_outcome='not_started'),
 (SELECT cost_amount FROM request_settlements WHERE request_id=$1),(SELECT balance_amount FROM users WHERE email='parity@example.test'),(SELECT quota_used_amount FROM api_keys)`, id).Scan(&pending, &receipts, &facts, &cost, &balance, &used))
			v := s.ImageSpool.Stats(s.ImageDir)
			l := s.Load()
			t.Logf("status=%d calls=%d pending=%d receipts=%d not_started=%d cost=%g balance=%g used=%g stats=%+v routing=%+v response=%s", w.Code, calls.Load(), pending, receipts, facts, cost, balance, used, v, l.Routing, w.Body)
			if w.Code != 503 || !strings.Contains(w.Body.String(), "image_body_spool_unavailable") || calls.Load() != 0 || pending != 0 || receipts != 1 || facts != 1 || cost != 0 || balance != 10 || used != 0 || v.Active != 0 || v.Bytes != 0 || v.Reserved != 0 || v.Written != original+uint64(tc.written) || v.Failures != 1 || l.Routing.Cooling != 0 || l.Routing.HalfOpen != 0 || l.Routing.InFlight != 0 || l.Routed != 0 {
				t.Fatal("conversion must fail locally without retry or charge")
			}
		})
	}
}

func TestEditSpoolHeadroom(t *testing.T) {
	t.Parallel()
	s := editService(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") }))
	s.ImageDir = t.TempDir()
	s.ImageSpool.MinFreeBytes = 1 << 62
	if os.Getenv("GATEWAY_TEST_SPOOL_VOLUME") != "" {
		s.ImageSpool.MinFreeBytes = 5 << 30
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, editRequest(t, 2<<20))
	check(t, s.Drain(t.Context()))
	var intents, receipts int
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_settlements)`).Scan(&intents, &receipts))
	v := s.ImageSpool.Stats(s.ImageDir)
	t.Logf("status=%d intents=%d receipts=%d available=%d minFree=%d stats=%+v", w.Code, intents, receipts, *v.Available, s.ImageSpool.MinFreeBytes, v)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "image_body_spool_unavailable") || intents != 0 || receipts != 0 || v.Written != 0 || v.Failures != 1 || v.Active != 0 || v.Reserved != 0 || v.Bytes != 0 {
		t.Fatal("insufficient headroom must reject the first spill")
	}
}
