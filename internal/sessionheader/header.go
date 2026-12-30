package sessionheader

import (
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type Scope struct {
	KeyID           string
	Digest          [32]byte
	Window          int64
	ProbeID         string
	MappedSessionID string
}

func Window(start time.Time) int64 {
	const week = 7 * 24 * 60 * 60
	sec := start.Unix()
	if sec < 0 {
		return (sec+1)/week - 1
	}
	return sec / week
}

func (s Scope) Seed(channel uuid.UUID) [32]byte {
	// Each domain has a fixed layout: binary UUIDs, then a digest or big-endian window.
	var b []byte
	if s.ProbeID != "" {
		probe := uuid.MustParse(s.ProbeID)
		b = append([]byte("ai-gateway/probe-v1\x00"), channel[:]...)
		b = append(b, probe[:]...)
	} else {
		key := uuid.MustParse(s.KeyID)
		if s.Digest != [32]byte{} {
			b = append([]byte("ai-gateway/real-v1\x00"), key[:]...)
			b = append(b, channel[:]...)
			b = append(b, s.Digest[:]...)
		} else {
			b = append([]byte("ai-gateway/format-v1\x00"), key[:]...)
			b = append(b, channel[:]...)
			b = binary.BigEndian.AppendUint64(b, uint64(s.Window))
		}
	}
	return sha256.Sum256(b)
}

func (s Scope) value(channel uuid.UUID) uuid.UUID {
	sum := s.Seed(channel)
	id := uuid.UUID(sum[:16])
	id[6] = id[6]&0x0f | 0x80
	id[8] = id[8]&0x3f | 0x80
	return id
}

func (s Scope) Inject(req *http.Request, c *routing.Candidate, p provider.Provider) error {
	name := c.UpstreamSessionHeader
	if name == "" {
		return nil
	}
	if err := c.ValidateSessionHeader(p); err != nil {
		return err
	}
	value := s.MappedSessionID
	if value == "" {
		value = s.value(uuid.MustParse(c.Channel)).String()
	}
	for k := range req.Header {
		if strings.EqualFold(k, name) {
			delete(req.Header, k)
		}
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set(name, value)
	return nil
}
