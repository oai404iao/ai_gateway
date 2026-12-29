package relay

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

type sessionKey struct {
	apiKey string
	digest [32]byte
}

func sessionDigest(key uuid.UUID, id string) [32]byte {
	b := append([]byte("ai-gateway/session-v1\x00"), key[:]...)
	return sha256.Sum256(append(b, id...))
}

type channelBinding struct {
	channel  string
	locked   bool
	revision int64
}

type bindingReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (k sessionKey) read(ctx context.Context, db bindingReader) (channelBinding, *ws.Error) {
	if k.apiKey == "" {
		return channelBinding{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var v channelBinding
	err := db.QueryRowContext(ctx, `SELECT channel_id,locked,revision FROM session_channel_bindings WHERE api_key_id=$1 AND session_digest=$2`, k.apiKey, k.digest[:]).Scan(&v.channel, &v.locked, &v.revision)
	if errors.Is(err, sql.ErrNoRows) {
		return channelBinding{}, nil
	}
	if err != nil {
		return channelBinding{}, problem("session_routing_unavailable")
	}
	return v, nil
}

func (v channelBinding) conflict(channel string, revision int64) *ws.Error {
	if v.channel == channel {
		return nil
	}
	if v.locked {
		return problem("session_channel_unavailable")
	}
	if v.revision != revision {
		return problem("session_route_busy")
	}
	return nil
}

func (k sessionKey) confirm(ctx context.Context, db *sql.DB, channel string, lock bool, revision int64) (channelBinding, *ws.Error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return channelBinding{}, problem("session_routing_unavailable")
	}
	defer tx.Rollback()
	v := channelBinding{channel: channel}
	err = tx.QueryRowContext(ctx, `INSERT INTO session_channel_bindings AS b
 (api_key_id,session_digest,channel_id,locked) VALUES ($1,$2,$3,$4)
 ON CONFLICT (api_key_id,session_digest) DO UPDATE SET
 channel_id=excluded.channel_id, locked=b.locked OR excluded.locked,
 revision=b.revision+1, updated_at=excluded.updated_at
 WHERE b.channel_id=excluded.channel_id OR (NOT b.locked AND b.revision=$5)
 RETURNING locked,revision`, k.apiKey, k.digest[:], channel, lock, revision).Scan(&v.locked, &v.revision)
	if errors.Is(err, sql.ErrNoRows) {
		current, e := k.read(ctx, tx)
		if e != nil {
			return channelBinding{}, e
		}
		if current.locked && current.channel != channel {
			return channelBinding{}, problem("session_channel_unavailable")
		}
		return channelBinding{}, problem("session_route_busy")
	}
	if err != nil || tx.Commit() != nil {
		return channelBinding{}, problem("session_routing_unavailable")
	}
	return v, nil
}

type sessionActivity struct {
	mu     sync.Mutex
	active map[sessionKey]*channelUse
}
type channelUse struct {
	channel string
	refs    int
}

func (a *sessionActivity) acquire(k sessionKey, channel string) (func(), bool) {
	if k.apiKey == "" {
		return nil, true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active == nil {
		a.active = make(map[sessionKey]*channelUse)
	}
	use := a.active[k]
	if use == nil {
		use = &channelUse{channel: channel}
		a.active[k] = use
	} else if use.channel != channel {
		return nil, false
	}
	use.refs++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		use.refs--
		if use.refs == 0 {
			delete(a.active, k)
		}
	}, true
}
