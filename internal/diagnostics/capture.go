package diagnostics

import (
	"net/http"
	"strings"
)

type Settings struct {
	Capture    bool `json:"capture_anomalies"`
	Full       bool `json:"capture_upstream_response"`
	SkipImages bool `json:"skip_image_operations"`
	MaxBody    int  `json:"max_response_body_bytes"`
	Tail       int  `json:"stream_tail_bytes"`
	Days       int  `json:"retention_days"`
}

type Capture struct {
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

func (c *Capture) Response(status int, h http.Header, stream bool) {
	if c == nil {
		return
	}
	c.status = status
	c.stream = stream
	for name, values := range h {
		for _, value := range values {
			c.headers = append(c.headers, [2]string{strings.ToLower(name), value})
		}
	}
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
