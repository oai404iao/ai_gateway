package body

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

const ct = `multipart/form-data; boundary="edit-test"`
const finish = "--edit-test--\r\n"

func field(name, value string) string {
	return "--edit-test\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n"
}

func upload(name, data string) string {
	return "--edit-test\r\nContent-Disposition: form-data; name=\"" + name + "\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n" + data + "\r\n"
}

func request(data string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/images/edits", strings.NewReader(data))
	r.Header.Set("Content-Type", ct)
	return r
}

func read(t *testing.T, r io.ReadCloser) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReplayAndAlias(t *testing.T) {
	image := strings.Repeat("\x00\xffx", 65536) + "\r\n"
	model := strings.Replace(field("model", "client"), "\r\n\r\n", "\r\nContent-Length: 6\r\nDigest: stale\r\nContent-MD5: stale\r\nETag: stale\r\nX-Extra: preserved\r\n\r\n", 1)
	data := upload("image[]", image) + model + field("prompt", "hello") + upload("mask", "mask bytes") + upload("image", "second") + finish
	for _, memory := range []int64{0, 1024, 1 << 20} {
		t.Run(fmt.Sprint(memory), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "spool")
			r := request(data)
			r.Body = io.NopCloser(iotest.HalfReader(r.Body))
			var spool Spool
			m, err := spool.Edit(r, dir, memory, int64(len(data)), int64(len(image)))
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			if m.Model != "client" || (m.file != nil) != (int64(len(data)) > memory) {
				t.Fatal("wrong capture")
			}
			if m.file != nil {
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) > 0 {
					t.Fatalf("named spool left: %v %v", entries, err)
				}
			}
			raw, typ, err := m.OpenForChannel("client", false)
			if err != nil || typ != ct {
				t.Fatal(typ, err)
			}
			alias, typ, err := m.OpenForChannel("upstream", false)
			if err != nil || typ != ct {
				t.Fatal(typ, err)
			}
			if _, _, err = m.OpenForChannel("evil\r\n--edit-test", false); !errors.Is(err, ErrInvalid) {
				t.Fatal(err)
			}
			if err = m.Close(); err != nil {
				t.Fatal(err)
			}
			if _, _, err = m.OpenForChannel("again", false); !errors.Is(err, os.ErrClosed) {
				t.Fatal(err)
			}
			if got := read(t, raw); got != data {
				t.Fatal("unmodified replay changed")
			}
			if v := spool.Stats(dir); int64(len(data)) > memory && (v.Bytes != int64(len(data)) || v.Active != 1 || v.Written != uint64(len(data))) {
				t.Fatal("replay still owns the original", v)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			rebuilt := read(t, alias)
			if v := spool.Stats(dir); v.Bytes != 0 || v.Active != 0 {
				t.Fatal("last replay leaked", v)
			}
			if strings.Contains(rebuilt, "stale") || strings.Contains(rebuilt, "Content-Length:") || !strings.Contains(rebuilt, "X-Extra: preserved") {
				t.Fatal("stale or dropped header")
			}
			mr := multipart.NewReader(strings.NewReader(rebuilt), "edit-test")
			for i, want := range []string{image, "upstream", "hello", "mask bytes", "second"} {
				p, err := mr.NextRawPart()
				if err != nil {
					t.Fatal(err)
				}
				if got := read(t, p); got != want {
					t.Fatalf("wrong part %d", i)
				}
			}
			if _, err = mr.NextPart(); err != io.EOF {
				t.Fatal(err)
			}
		})
	}
}

func TestPolicy(t *testing.T) {
	wire := field("model", "x") + field("future", "secret1") + upload("future_file", "secret2") + upload("image", "pixels") + field("moderation", "auto") + field("stream", "false") + finish
	m, err := new(Spool).Edit(request(wire), t.TempDir(), 8, 1024, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, alias := range []string{"x", "y", "x"} {
		src, _, err := m.OpenForChannel(alias, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := read(t, src); got != field("model", alias)+upload("image", "pixels")+field("stream", "false")+finish {
			t.Fatal(got)
		}
	}
}

func TestFilterEditPerAttempt(t *testing.T) {
	image := upload("image", "\x00user\xff")
	wire := field("user", "one") + field("model", "m") + image + field("user", "two") + finish
	m, err := new(Spool).Edit(request(wire), t.TempDir(), 0, 1024, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	filtered, _, err := m.OpenForChannel("m", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filtered); got != field("model", "m")+image+finish {
		t.Fatal(got)
	}
	raw, _, err := m.OpenForChannel("m", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, raw); got != wire {
		t.Fatal(got)
	}
}

func TestMaliciousInputs(t *testing.T) {
	model := field("model", "client")
	image := upload("image", "pixels")
	valid := model + image + finish
	for name, data := range map[string]string{
		"ambiguous-name": strings.Replace(valid, `name="model"`, `name="model"; name*=utf-8''image`, 1),
		"smuggled":       strings.Replace(valid, "Content-Disposition:", "Content-Disposition : x\r\nContent-Disposition:", 1),
		"duplicate":      model + valid,
		"no-model":       image + finish,
		"no-image":       model + finish,
		"invalid-model":  field("model", "\xff") + image + finish,
		"mask":           upload("mask", "a") + upload("mask", "b") + valid,
		"image-count":    strings.Repeat(image, 17) + model + finish,
		"file-field":     upload("prompt", "x") + valid,
		"stream":         field("stream", " True ") + valid,
		"numeric-stream": field("stream", "1") + valid,
		"moderation":     field("moderation", "high") + valid,
		"truncated":      model + image,
		"bad-boundary":   model + image + "--edit-test-bad\r\n",
		"text":           field("prompt", strings.Repeat("a", 65537)) + valid,
		"preamble":       strings.Repeat("a", 8193) + "\r\n" + valid,
		"long-header":    strings.Replace(valid, "Content-Disposition:", "X-Long: "+strings.Repeat("a", 16384)+"\r\nContent-Disposition:", 1),
		"disposition":    strings.Replace(valid, "Content-Disposition:", "Content-Disposition: form-data; name=\"other\"\r\nContent-Disposition:", 1),
		"transfer":       strings.Replace(valid, "Content-Disposition:", "Content-Transfer-Encoding: base64\r\nContent-Disposition:", 1),
		"too-many":       strings.Repeat(field("future", "a"), 63) + valid,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m, err := new(Spool).Edit(request(data), dir, 8, 1<<20, 1024)
			if err == nil {
				m.Close()
				t.Fatal("accepted malformed body")
			}
			files, e := os.ReadDir(dir)
			if e != nil || len(files) > 0 {
				t.Fatal(files, e)
			}
		})
	}
}

func TestEntityLimits(t *testing.T) {
	valid := field("model", "x") + upload("image", "pixels") + finish
	for _, test := range []struct {
		name        string
		modify      func(*http.Request)
		total, file int64
		want        error
	}{
		{"content-length", nil, 10, 10, ErrTooLarge},
		{"chunked", func(r *http.Request) { r.ContentLength = -1 }, int64(len(valid) - 1), 10, ErrTooLarge},
		{"file", nil, 1024, 5, ErrTooLarge},
		{"encoding", func(r *http.Request) { r.Header.Add("Content-Encoding", "identity,zstd") }, 1024, 100, ErrUnsupported},
		{"duplicate-content-type", func(r *http.Request) { r.Header.Add("Content-Type", ct) }, 1024, 100, ErrUnsupported},
		{"read-error", func(r *http.Request) {
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader([]byte(valid)), iotest.ErrReader(io.ErrUnexpectedEOF)))
		}, 1024, 100, io.ErrUnexpectedEOF},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := request(valid)
			if test.modify != nil {
				test.modify(r)
			}
			var s Spool
			dir := t.TempDir()
			_, err := s.Edit(r, dir, 0, test.total, test.file)
			if v := s.Stats(dir); !errors.Is(err, test.want) || v.Failures != 0 || v.Active != 0 {
				t.Fatalf("got %v, want %v, stats=%+v", err, test.want, v)
			}
		})
	}
}

func TestSpoolCounters(t *testing.T) {
	var s Spool
	dir := t.TempDir()
	wire := field("model", "m") + field("prompt", "test") + upload("image", "png") + finish
	m, err := s.Edit(request(wire), dir, 0, 1024, 100)
	if err != nil {
		t.Fatal(err)
	}
	if v := s.Stats(dir); v.Active != 1 || v.Bytes != int64(len(wire)) || v.Available == nil {
		t.Fatal(v)
	}
	m.Close()
	m.Close()
	if _, err := s.Edit(request(wire), "", 0, 1024, 100); err == nil {
		t.Fatal("stored without directory")
	}
	if v := s.Stats(dir); v.Active != 0 || v.Bytes != 0 || v.Total != 1 || v.Written != uint64(len(wire)) || v.Failures != 1 {
		t.Fatal(v)
	}
}
