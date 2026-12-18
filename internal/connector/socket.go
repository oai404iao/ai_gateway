package connector

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"strings"
	"time"
	"unicode"

	"github.com/oai404iao/ai_gateway/internal/upstream"
)

type Socket struct {
	session          [32]byte
	conn             net.Conn
	max              int64
	active, terminal bool
	snapshot         upstream.Facts
	next             *Request
}

func (c *Client) Socket(ctx context.Context, max int64) (*Socket, error) {
	conn, e := c.dial(ctx)
	if e != nil {
		return nil, e
	}
	var session [32]byte
	rand.Read(session[:])
	return &Socket{conn: conn, max: max, session: session}, nil
}
func (s *Socket) Begin(r Request) { s.next = &r }

type SocketObservation struct {
	Facts upstream.Facts `json:"-"`
	Event struct {
		Parsed, Created, Completion, Cancelled bool
		MetadataOnly                           bool `json:"metadata_only"`
		Status                                 *int
		Control                                *string
		StateError                             string  `json:"state_error"`
		ResponseID                             *string `json:"response_id"`
	} `json:"websocket"`
	Error struct{ Code, Summary string }
}

func parseSocket(v []byte) (*SocketObservation, error) {
	f, err := parse(v)
	var o SocketObservation
	if err != nil || json.Unmarshal(v, &o) != nil || f.MissingTerminal {
		return nil, ErrProtocol
	}
	e := o.Event
	if !e.Parsed || e.Status != nil && (*e.Status < 100 || *e.Status >= 600) {
		return nil, ErrProtocol
	}
	if id := e.ResponseID; id != nil && (*id == "" || len(*id) > 1024 || strings.IndexFunc(*id, unicode.IsControl) >= 0) {
		return nil, ErrProtocol
	}
	if e.Control != nil && *e.Control != "accepted" && *e.Control != "rejected" && *e.Control != "metadata" {
		return nil, ErrProtocol
	}
	switch e.StateError {
	case "none", "connection_limit_reached", "previous_response_not_found":
	default:
		return nil, ErrProtocol
	}
	roles := 0
	for _, role := range []bool{e.Created || e.MetadataOnly, e.Completion, e.Cancelled, e.Control != nil, e.StateError != "none"} {
		if role {
			roles++
		}
	}
	if roles > 1 || f.Terminal != "" && (e.Created || e.MetadataOnly || e.Control != nil) {
		return nil, ErrProtocol
	}
	if len(o.Error.Code) > 100 || len(o.Error.Summary) > 16<<10 || strings.IndexFunc(o.Error.Summary, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' }) >= 0 || strings.IndexFunc(o.Error.Code, unicode.IsControl) >= 0 {
		return nil, ErrProtocol
	}
	f.ErrorCode = o.Error.Code
	f.ErrorSummary = o.Error.Summary
	o.Facts = f
	return &o, nil
}
func (s *Socket) Close() error { return s.conn.Close() }
func (s *Socket) Write(ctx context.Context, p []byte) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Minute)
	}
	s.conn.SetWriteDeadline(deadline)
	r := s.next
	s.next = nil
	if r == nil {
		if write(s.conn, interrupt, p) != nil {
			return ErrUncertain
		}
		return nil
	}
	r.Body = p
	if r.send(s.conn) != nil {
		return ErrUncertain
	}
	return nil
}
func (s *Socket) Read(ctx context.Context) ([]byte, *SocketObservation, error) {
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	var b []byte
	var obs *SocketObservation
	for {
		k, v, err := read(s.conn)
		if err != nil {
			return nil, nil, err
		}
		if s.terminal && k != end {
			return nil, nil, ErrProtocol
		}
		switch k {
		case head:
			var h struct{ Status int }
			if s.active || len(b) > 0 || json.Unmarshal(v, &h) != nil || h.Status != 101 {
				return nil, nil, ErrProtocol
			}
			s.active = true
			s.snapshot = upstream.Facts{}
		case end:
			if !s.terminal || len(v) != 0 {
				return nil, nil, ErrProtocol
			}
			s.active = false
			s.terminal = false
		case observation:
			if !s.active || obs != nil || len(b) > 0 {
				return nil, nil, ErrProtocol
			}
			obs, err = parseSocket(v)
			if err != nil {
				return nil, nil, err
			}
		case data:
			if int64(len(b)+len(v)) > s.max {
				return nil, nil, ErrProtocol
			}
			b = append(b, v...)
		case eventEnd:
			if len(b) == 0 || len(v) != 0 {
				return nil, nil, ErrProtocol
			}
			if s.active && obs == nil {
				// An unchanged v4 snapshot carries no identity, control or terminal signal.
				obs = &SocketObservation{Facts: s.snapshot}
				obs.Event.Parsed = true
				obs.Event.StateError = "none"
			}
			if obs == nil {
				// The child sends late control frames without an observer after End.
				var msg struct{ Type string }
				if json.Unmarshal(b, &msg) != nil {
					return nil, nil, ErrProtocol
				}
				switch msg.Type {
				case "response.interrupt.accepted", "response.interrupt.failed", "response.metadata", "responsesapi.websocket_timing":
				default:
					return nil, nil, ErrProtocol
				}
			} else {
				s.snapshot = obs.Facts
				s.terminal = obs.Facts.Terminal != ""
			}
			return b, obs, nil
		default:
			return nil, nil, ErrProtocol
		}
	}
}
func (c *Client) Control(ctx context.Context, command string, metadata any, out any) error {
	return c.ControlProxy(ctx, command, metadata, nil, out)
}
func (c *Client) ControlProxy(ctx context.Context, command string, metadata any, proxy any, out any) error {
	v, e := json.Marshal(map[string]any{"command": command, "metadata": metadata, "proxy": proxy})
	if e != nil {
		return e
	}
	conn, e := c.dial(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	if e = write(conn, 13, v); e != nil {
		return e
	}
	k, b, e := read(conn)
	if e != nil {
		return e
	}
	if k != 14 || json.Unmarshal(b, out) != nil {
		return ErrProtocol
	}
	return nil
}

func (s *Socket) Session() [32]byte { return s.session }
