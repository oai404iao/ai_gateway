package codex

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func TestImageProvider(t *testing.T) {
	t.Parallel()
	const id = "22222222-2222-4222-8222-222222222222"
	const reply = `{"data":[{"b64_json":"aA=="}],"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":3},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":1}}}`
	z, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	encoded := z.EncodeAll([]byte(reply), nil)
	z.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != "/api/images/edits?x=1" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Codex-Image-Turn-Id") != id || r.Header.Get("Authorization") != "Bearer mock-token" {
			t.Error("unexpected image edit request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || r.ContentLength != int64(len(body)) || string(body) != `{"images":[{"image_url":"data:image/png;base64,aA=="}],"model":"m","prompt":"p"}` {
			t.Errorf("edit payload: %s %v", body, err)
		}
		w.Header().Set("Content-Encoding", "zstd")
		w.Write(encoded)
	}))
	defer srv.Close()
	p := Provider{}
	wire := imageField("model", "m") + imageField("prompt", "p") + imageFile + "h\r\n" + imageEnd
	in := provider.Input{
		Client: clientinfo.Client{Kind: clientinfo.Codex},
		ID:     id, Credential: provider.Credential{ID: "11111111-1111-4111-8111-111111111111", Kind: "oauth", Token: "mock-token", Data: CredentialData{}}, Base: srv.URL + "/api", Operation: "images_edit", Query: "x=1", Headers: http.Header{"Content-Type": {imageContentType}}, Upload: io.NopCloser(strings.NewReader(wire))}
	in.NewEditFile = editOutput(t, new(body.Spool), t.TempDir())
	req, err := p.Prepare(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	src, closeDecoder, err := provider.DecodeResponse(resp.Body, resp.Header)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDecoder()
	o := p.Observer(in.Operation, false)
	o.SetStatus(resp.StatusCode)
	var got strings.Builder
	buf := make([]byte, 7)
	for {
		n, err := src.Read(buf)
		o.Push(buf[:n])
		got.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	facts := o.Finish()
	want := upstream.Usage{InputTokens: 9, CachedInputTokens: 3, OutputTokens: 7, ReasoningTokens: 1}
	if got.String() != reply || facts.Usage == nil || *facts.Usage != want || facts.UsageInvalid || facts.MissingTerminal {
		t.Fatalf("reply=%s facts=%+v", got.String(), facts)
	}
	in.Operation = "images_generation"
	in.Upload = nil
	in.Headers.Set("X-Codex-Image-Turn-Id", "caller-turn")
	in.Body = []byte(`{"model":"m","prompt":"p","user":"u"}`)
	req, err = p.Prepare(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	if err != nil || string(body) != `{"model":"m","prompt":"p"}` || req.URL.Path != "/api/images/generations" || req.Header.Get("X-Codex-Image-Turn-Id") != "caller-turn" {
		t.Fatalf("generation: %s %v", body, err)
	}
	o = p.Observer(in.Operation, false)
	o.SetStatus(400)
	o.Push([]byte(`{"error":{"code":"invalid_prompt","message":"bad prompt"}}`))
	facts = o.Finish()
	if facts.ErrorCode != "invalid_prompt" || facts.Usage != nil {
		t.Fatalf("error facts=%+v", facts)
	}
}
