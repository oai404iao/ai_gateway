package diagnostics

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/forwarding"
)

type Settings = forwarding.Diagnostics

type Capture struct {
	requestHeaders [][2]string

	settings Settings
	status   int
	headers  [][2]string
	body     []byte
	total    int64
	stream   bool
	tail     []byte
	offset   int
	lastWS   []byte
}

func (s *Store) Begin(d Settings, operation string) *Capture {
	if s == nil || !d.Full && !d.Capture || d.SkipImages && strings.HasPrefix(operation, "images_") {
		return nil
	}
	return &Capture{settings: d, stream: operation == "responses-ws", headers: [][2]string{}}
}

func appendHeaders(dst [][2]string, h http.Header, exclude string) [][2]string {
	for name, values := range h {
		name = strings.ToLower(name)
		if name == exclude {
			continue
		}
		for _, value := range values {
			dst = append(dst, [2]string{name, value})
		}
	}
	return dst
}

func (c *Capture) Request(r *http.Request, declaredTrailers []string) {
	if c == nil {
		return
	}
	c.requestHeaders = make([][2]string, 0, len(r.Header)+3)
	if r.Host != "" {
		c.requestHeaders = append(c.requestHeaders, [2]string{"host", r.Host})
	}
	if len(r.TransferEncoding) > 0 {
		c.requestHeaders = append(c.requestHeaders, [2]string{"transfer-encoding", strings.Join(r.TransferEncoding, ", ")})
	}
	if len(declaredTrailers) > 0 {
		c.requestHeaders = append(c.requestHeaders, [2]string{"trailer", strings.Join(declaredTrailers, ", ")})
	}
	c.requestHeaders = appendHeaders(c.requestHeaders, r.Header, "authorization")
	for i, pair := range c.requestHeaders {
		c.requestHeaders[i][1] = headerText(pair[1])
	}
}

func headerText(value string) string {
	if utf8.ValidString(value) {
		return value
	}
	var latin1 strings.Builder
	for i := 0; i < len(value); i++ {
		latin1.WriteRune(rune(value[i]))
	}
	return latin1.String()
}

func (c *Capture) Response(status int, h http.Header, stream bool) {
	if c == nil {
		return
	}
	c.status = status
	c.stream = stream
	c.headers = appendHeaders(c.headers, h, "")
}

func (c *Capture) Push(b []byte) {
	if c == nil {
		return
	}
	if c.settings.Full || !c.stream || c.status >= 300 {
		c.total += int64(len(b))
		c.body = append(c.body, b[:min(len(b), c.settings.MaxBody-len(c.body))]...)
	}
	if !c.stream {
		return
	}
	limit := c.settings.Tail
	if len(b) >= limit {
		c.tail = append(c.tail[:0], b[len(b)-limit:]...)
		c.offset = 0
		return
	}
	if len(c.tail) < limit {
		n := min(len(b), limit-len(c.tail))
		c.tail = append(c.tail, b[:n]...)
		b = b[n:]
	}
	if len(b) > 0 {
		n := copy(c.tail[c.offset:], b)
		copy(c.tail, b[n:])
		c.offset = (c.offset + len(b)) % limit
	}
}

func (c *Capture) WebSocketFrame(frame []byte) {
	if c == nil {
		return
	}
	if len(c.tail) > 0 {
		c.Push([]byte{'\n'})
	}
	c.Push(frame)
	c.lastWS = nil
	if len(frame) <= 64<<10 {
		c.lastWS = frame
	}
}
