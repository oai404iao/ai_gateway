package ws

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	facts "github.com/oai404iao/ai_gateway/internal/upstream"
)

type bridgeScope struct {
	session routing.Session
	digest  [32]byte
}

type bridgeEntry struct {
	scope               bridgeScope
	generation, version uint64
	expires, idleUntil  time.Time
	timer               *time.Timer
	proof               continuation.Proof
	socket              *bridgeSocket // nil for HTTP observations; a shadow cannot carry a parent ID
}

type bridgeSocket struct {
	*peer
	reader  upstreamReader
	parent  string
	limit   int64
	sentAt  time.Time
	pending int
}

type bridgePool struct {
	idle, shadow []*bridgeEntry
	serial       uint64
	stats        BridgeStats
	blocked      []bridgeBlock
}

func (p *bridgePool) entries(shadow bool) *[]*bridgeEntry {
	if shadow {
		return &p.shadow
	}
	return &p.idle
}

func (h *Handler) bridgeValid(e *bridgeEntry) bool {
	if h.stopping() || h.ctx.Err() != nil || e.generation != h.generation || h.config.MaxIdle <= 0 {
		return false
	}
	now := time.Now()
	return now.Before(e.expires) && (e.idleUntil.IsZero() || now.Before(e.idleUntil)) && h.view.Accepts(e.scope.session)
}

func (h *Handler) newEntry(scope bridgeScope, until time.Time) *bridgeEntry {
	end := time.Now().Add(h.config.MaxAge)
	auth, _ := h.view.SessionExpiry(scope.session)
	for _, d := range []time.Time{auth, until} {
		if !d.IsZero() && d.Before(end) {
			end = d
		}
	}
	return &bridgeEntry{scope: scope, generation: h.generation, expires: end}
}

// Copy only proofs and incarnation numbers. Never expose a parent until the
// entire matching set is rechecked and its unique entry removed atomically.
func (h *Handler) checkout(scope bridgeScope, full continuation.Effective, shadow bool) (*bridgeEntry, continuation.Decision) {
	h.mu.Lock()
	list := h.bridges.entries(shadow)
	var versions []uint64
	var tips []continuation.Proof
	for _, e := range *list {
		if e.scope == scope && h.bridgeValid(e) {
			versions = append(versions, e.version)
			tips = append(tips, e.proof)
		}
	}
	h.mu.Unlock()
	match := continuation.Compare(full, tips)
	if match.Index < 0 {
		return nil, match
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n, index := 0, -1
	busy := continuation.Decision{Index: -1, Reason: "busy"}
	for i, e := range *list {
		if e.scope != scope || !h.bridgeValid(e) {
			continue
		}
		if n >= len(versions) || versions[n] != e.version {
			return nil, busy
		}
		if n == match.Index {
			index = i
		}
		n++
	}
	if n != len(versions) || index < 0 {
		return nil, busy
	}
	e := removeEntry(list, index)
	e.idleUntil = time.Time{}
	e.proof = continuation.Proof{}
	return e, match
}

func removeEntry(list *[]*bridgeEntry, index int) *bridgeEntry {
	e := (*list)[index]
	e.timer.Stop()
	e.timer = nil
	*list = slices.Delete(*list, index, index+1)
	return e
}

func (h *Handler) evictBridge() *bridgeSocket {
	if len(h.bridges.idle) > 0 && len(h.idle)+len(h.bridges.idle) >= h.config.MaxIdle {
		return removeEntry(&h.bridges.idle, 0).socket
	}
	return nil
}

func (h *Handler) retireBridges() (old []*bridgeSocket) {
	for _, list := range []*[]*bridgeEntry{&h.bridges.idle, &h.bridges.shadow} {
		for i := len(*list) - 1; i >= 0; i-- {
			if !h.bridgeValid((*list)[i]) {
				if s := removeEntry(list, i).socket; s != nil {
					old = append(old, s)
				}
			}
		}
	}
	return old
}

func (h *Handler) park(e *bridgeEntry, proof continuation.Proof, id string) (string, *bridgeSocket) {
	if !h.bridgeValid(e) {
		return "park_expired", e.socket
	}
	var old *bridgeSocket
	list := h.bridges.entries(e.socket == nil)
	if s := e.socket; s != nil {
		switch {
		case id == "" || len(id) > 1024:
			return "park_invalid_id", s
		case s.pending != 0:
			return "park_pending", s
		case s.reader.draining.Load():
			return "park_draining", s
		case len(h.idle) >= h.config.MaxIdle:
			return "park_full", s
		}
		old = h.evictBridge()
		s.parent = strings.Clone(id)
		s.sentAt = time.Time{}
	} else if len(*list) >= h.config.MaxIdle {
		removeEntry(list, 0)
	}
	e.proof = proof
	h.bridges.serial++
	e.version = h.bridges.serial
	e.idleUntil = time.Now().Add(h.config.IdleTimeout)
	if e.expires.Before(e.idleUntil) {
		e.idleUntil = e.expires
	}
	*list = append(*list, e)
	version := e.version
	e.timer = time.AfterFunc(time.Until(e.idleUntil), func() {
		h.mu.Lock()
		if i := slices.Index(*list, e); i >= 0 && e.version == version {
			removeEntry(list, i)
			h.mu.Unlock()
			if e.socket != nil {
				e.socket.close()
			}
			return
		}
		h.mu.Unlock()
	})
	return "", old
}

func (h *Handler) readBridge(e *bridgeEntry, conn transport.Conn, limit int64) {
	s := e.socket
	s.reader.remaining = facts.DrainBytes
	h.mu.Lock()
	defer h.mu.Unlock()
	s.peer = readPeer(h.ctx, conn, func(ctx context.Context) frame {
		f := s.reader.read(ctx, conn, limit)
		h.mu.Lock()
		s.pending++
		if e.timer != nil {
			removeEntry(&h.bridges.idle, slices.Index(h.bridges.idle, e))
			go s.close()
		}
		h.mu.Unlock()
		return f
	})
}

type bridgeBlock struct {
	key    [32]byte
	reason string
	until  time.Time
}

func (h *Handler) pause(key [32]byte, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.config.MaxIdle <= 0 {
		return
	}
	d := 30 * time.Second
	if h.view != nil && h.view.Settings.Health.Cooldown > 0 {
		d = time.Duration(h.view.Settings.Health.Cooldown) * time.Second
	}
	entries := slices.DeleteFunc(h.bridges.blocked, func(v bridgeBlock) bool { return v.key == key })
	if len(entries) >= h.config.MaxIdle {
		entries = slices.Delete(entries, 0, len(entries)-h.config.MaxIdle+1)
	}
	h.bridges.blocked = append(entries, bridgeBlock{key, reason, time.Now().Add(d)})
}
func (h *Handler) paused(path, scope [32]byte) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.bridges.blocked {
		if (v.key == path || v.key == scope) && time.Now().Before(v.until) {
			return v.reason
		}
	}
	return ""
}
