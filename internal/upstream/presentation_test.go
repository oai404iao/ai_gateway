package upstream

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestPresentationJSON(t *testing.T) {
	wire := `{"model":"m","usage":{"attribution":null,"input_tokens":9007199254740993},"response":{"usage":{"attribution":1,"output_tokens":3}},"metadata":{"attribution":true}}`
	var out bytes.Buffer
	p := NewPresentation(&out, false)
	for _, b := range []byte(wire) {
		if _, err := p.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Finish(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != `{"metadata":{"attribution":true},"model":"m","response":{"usage":{"output_tokens":3}},"usage":{"input_tokens":9007199254740993}}` {
		t.Fatal(got)
	}
	for _, wire := range []string{` {"usage": {"x": 1}, "output":[{"attribution":1}]}`, `{"usage":{"attribution":1}`, `[1,2]`} {
		if string(StripAttribution([]byte(wire))) != wire {
			t.Fatal(wire)
		}
	}
}
func TestPresentationSSE(t *testing.T) {
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		before := "data: {\"delta\":\"foo\"}" + nl + nl
		end := "event: response.completed" + nl + `data:{"response":{"usage":` + nl + ": keep" + nl + `data: {"input_tokens":2,"attribution":{}}}}` + nl + nl
		want := before + "event: response.completed" + nl + `data: {"response":{"usage":{"input_tokens":2}}}` + nl + ": keep" + nl + nl
		var out bytes.Buffer
		p := NewPresentation(&out, true)
		if _, err := io.WriteString(p, before); err != nil || out.String() != before {
			t.Fatalf("first event delayed %q %v", out.String(), err)
		}
		for _, b := range []byte(end) {
			if _, err := p.Write([]byte{b}); err != nil {
				t.Fatal(err)
			}
		}
		if out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
		io.WriteString(p, `data: {"usage":{"attribution":true}}`)
		if err := p.Finish(); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out.String(), `data: {"usage":{}}`) {
			t.Fatal(out.String())
		}
	}
}
func TestPresentationOversized(t *testing.T) {
	for _, sse := range []bool{false, true} {
		var out bytes.Buffer
		p := NewPresentation(&out, sse)
		start := `{"usage":{"attribution":true},"text":"`
		if sse {
			start = "data: " + start
		}
		io.WriteString(p, start)
		p.Write(bytes.Repeat([]byte("x"), 8<<20))
		if out.Len() == 0 {
			t.Fatal("overflow not streamed")
		}
		io.WriteString(p, "\"}\n\n")
		if sse {
			io.WriteString(p, "data: {\"usage\":{\"attribution\":1}}\n\n")
		}
		if err := p.Finish(); err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(out.Bytes(), []byte(start)) || out.Len() != len(start)+(8<<20)+4+map[bool]int{true: len("data: {\"usage\":{}}\n\n")}[sse] {
			t.Errorf("sse=%v length=%d", sse, out.Len())
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 0, nil }
func TestPresentationWriteErrors(t *testing.T) {
	p := NewPresentation(shortWriter{}, true)
	if _, err := io.WriteString(p, "data: x\n\n"); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if !errors.Is(p.Finish(), io.ErrShortWrite) {
		t.Fatal("lost failure")
	}
}
