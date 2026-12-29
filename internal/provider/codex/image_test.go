package codex

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/oai404iao/ai_gateway/internal/body"
)

func TestImageGeneration(t *testing.T) {
	t.Parallel()
	body := []byte(`{ "model":"image", "prompt":"x", "output_format":"jpeg", "future":true }`)
	got, err := imageGeneration(body)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("unchanged: %s %v", got, err)
	}
	got, err = imageGeneration([]byte(`{"model":"image","prompt":"x","output_format":"png","stream":false,"moderation":"auto","partial_images":0,"response_format":"b64_json","user":"u"}`))
	if err != nil || string(got) != `{"model":"image","prompt":"x"}` {
		t.Fatalf("defaults: %s %v", got, err)
	}
	gif := `{"output_format":"gif","frame_count":2,"frame_duration_ms":2000}`
	got, err = imageGeneration([]byte(gif))
	if err != nil || string(got) != gif {
		t.Fatalf("gif: %s %v", got, err)
	}
	for _, bad := range []string{`null`, `{"stream":true}`, `{"frame_count":2}`, `{"output_format":"gif","frame_count":17}`, `{"output_format":"gif","frame_duration_ms":"20"}`} {
		if _, err := imageGeneration([]byte(bad)); err != errImageBody {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

const (
	imageContentType = `multipart/form-data; boundary="mock"`
	imageEnd         = "--mock--\r\n"
	imageFile        = "--mock\r\nContent-Disposition: form-data; name=\"image\"; filename=\"x.png\"\r\nContent-Type: image/png\r\n\r\n"
)

func imageField(name, value string) string {
	return "--mock\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n"
}

func editOutput(t *testing.T, spool *body.Spool, dir string) func() (body.EditFile, error) {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(imageField("model", "m")+imageFile+"h\r\n"+imageEnd))
	r.Header.Set("Content-Type", imageContentType)
	m, err := spool.Edit(r, dir, 1024, 1024, 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m.NewOutput
}

func TestImageEdit(t *testing.T) {
	t.Parallel()
	pixels := strings.Repeat("\xf1", 131073)
	wire := imageFile + pixels + "\r\n--mock\r\nContent-Disposition: form-data; name=\"image[]\"; filename=\"x.JPG\"\r\n\r\nh\r\n" + imageField("prompt", "a\n\"b") + imageField("model", "m") + imageField("stream", "false") + imageField("n", "2") + imageField("output_format", "gif") + imageField("frame_count", "16") + imageField("frame_duration_ms", "20") + imageEnd
	body, size, err := imageEdit(t.Context(), imageContentType, io.NopCloser(iotest.HalfReader(strings.NewReader(wire))), editOutput(t, new(body.Spool), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	want := `{"images":[{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString([]byte(pixels)) + `"},{"image_url":"data:image/jpeg;base64,aA=="}],"frame_count":16,"frame_duration_ms":20,"model":"m","n":2,"output_format":"gif","prompt":"a\n\"b"}`
	got, err := io.ReadAll(body)
	if err != nil || string(got) != want || size != int64(len(want)) {
		t.Fatalf("length=%d read=%d expected=%d err=%v", size, len(got), len(want), err)
	}
}

func TestImageEditLargeEpilogue(t *testing.T) {
	wire := imageField("model", "m") + imageField("prompt", "p") + imageFile + "h\r\n" + imageEnd
	parts := []io.Reader{strings.NewReader(wire)}
	block := make([]byte, 1<<20)
	for range 512 {
		parts = append(parts, bytes.NewReader(block))
	}
	upload := io.NopCloser(io.MultiReader(parts...))
	out, _, err := imageEdit(t.Context(), imageContentType, upload, editOutput(t, new(body.Spool), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	got, err := io.ReadAll(out)
	if err != nil || string(got) != `{"images":[{"image_url":"data:image/png;base64,aA=="}],"model":"m","prompt":"p"}` {
		t.Fatalf("converted image: %q, %v", got, err)
	}
}

func TestImageEditImplicitFlush(t *testing.T) {
	t.Parallel()
	// Leave 1, 0 or 2 bytes in the 32 KiB buffer before the indicated JSON token.
	first := imageFile + strings.Repeat("a", 24537) + "\r\n"
	for _, tc := range []struct{ name, parts string }{
		{"tail", imageFile + strings.Repeat("a", 24540) + "\r\n" + imageField("input_fidelity", "high")},
		{"comma", strings.Replace(first, "image/png", "image/x-icon", 1) + strings.Replace(imageFile, "image/png", "text/plain", 1) + "a\r\n"},
		{"prefix", first + imageFile + "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := imageField("model", "m") + imageField("prompt", "p") + tc.parts + imageEnd
			convert := func(limit int64) error {
				spool := &body.Spool{MaxBytes: limit}
				_, _, err := imageEdit(t.Context(), imageContentType, io.NopCloser(strings.NewReader(wire)), editOutput(t, spool, t.TempDir()))
				return err
			}
			if err := convert(1 << 20); err != errInvalidMultipart {
				t.Fatalf("expected invalid input after the write, got %v", err)
			}
			if err := convert(32767); !errors.Is(err, body.ErrStorage) {
				t.Fatalf("lost earlier spool failure: %v", err)
			}
		})
	}
}

func TestImageEditReadFailure(t *testing.T) {
	t.Parallel()
	var spool body.Spool
	dir := t.TempDir()
	output := editOutput(t, &spool, dir)
	fields := imageField("model", "m") + imageField("prompt", "p")
	for name, prefix := range map[string]string{
		"boundary": "",
		"header":   "--mock\r\nCont",
		"text":     strings.TrimSuffix(fields, "\r\n"),
		"image":    fields + imageFile + "pixels",
		"drain":    fields + imageFile + "pixels\r\n" + imageEnd,
	} {
		src := io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(errors.Join(body.ErrStorage, syscall.EIO)))
		_, _, err := imageEdit(t.Context(), imageContentType, io.NopCloser(src), output)
		if !errors.Is(err, body.ErrStorage) || !errors.Is(err, syscall.EIO) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, _, err := imageEdit(t.Context(), imageContentType, io.NopCloser(strings.NewReader("--mock\r\nCont")), output)
	if err != errInvalidMultipart {
		t.Fatalf("truncated header: %v", err)
	}
	if v := spool.Stats(dir); v.Active != 0 || v.Bytes != 0 || v.Failures != 0 {
		t.Fatal(v)
	}
}

func TestImageEditFailures(t *testing.T) {
	t.Parallel()
	var spool body.Spool
	dir := t.TempDir()
	output := editOutput(t, &spool, dir)
	fields := imageField("model", "m") + imageField("prompt", "p")
	file := imageFile + "h\r\n"
	for name, parts := range map[string]string{"empty": imageFile + "\r\n", "missing": "", "six": strings.Repeat(file, 6), "mask": file + imageField("mask", "x"), "duplicate": file + fields, "stream": file + imageField("stream", "true"), "frame": file + imageField("frame_count", "2"), "mime": strings.Replace(file, "image/png", "text/plain", 1), "long": file + imageField("size", strings.Repeat("a", 256<<10))} {
		_, _, err := imageEdit(t.Context(), imageContentType, io.NopCloser(strings.NewReader(fields+parts+imageEnd)), output)
		if err != errInvalidMultipart {
			t.Fatalf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := imageEdit(ctx, imageContentType, io.NopCloser(strings.NewReader(fields+file+imageEnd)), output)
	if err != context.Canceled {
		t.Fatal(err)
	}
	if v := spool.Stats(dir); v.Active != 0 || v.Bytes != 0 || v.Failures != 0 {
		t.Fatal(v)
	}
	output = editOutput(t, &spool, "")
	_, _, err = imageEdit(t.Context(), imageContentType, io.NopCloser(strings.NewReader(fields+file+imageEnd)), output)
	if !errors.Is(err, body.ErrStorage) {
		t.Fatal(err)
	}
}
