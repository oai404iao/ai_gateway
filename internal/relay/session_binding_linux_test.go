package relay

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/sessionheader"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestSessionBindingCAS(t *testing.T) {
	t.Parallel()
	db, _ := testutil.ParityDB(t, "http://127.0.0.1:1", "responses-ws")
	var key, first string
	if err := db.QueryRow(`SELECT api_keys.id,upstream_channels.id FROM api_keys CROSS JOIN upstream_channels`).Scan(&key, &first); err != nil {
		t.Fatal(err)
	}
	second := uuid.NewString()
	if _, err := db.Exec(`INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT $1,group_id,access_id,credential_id,'alternative',TRUE FROM upstream_channels`, second); err != nil {
		t.Fatal(err)
	}
	k := sessionKey{key, sessionDigest(uuid.MustParse(key), "round")}
	ctx := t.Context()
	read := func(want channelBinding) {
		t.Helper()
		got, e := k.read(ctx, db)
		if e != nil || got != want {
			t.Fatal(got, e)
		}
	}
	read(channelBinding{})
	write := func(channel string, lock bool, revision int64, want channelBinding) {
		t.Helper()
		got, e := k.confirm(ctx, db, channel, lock, revision)
		if e != nil || got != want {
			t.Fatal(got, e)
		}
		read(want)
	}
	write(first, false, 0, channelBinding{first, false, 1})
	write(first, false, 0, channelBinding{first, false, 2})
	if _, e := k.confirm(ctx, db, second, true, 1); e == nil || e.Code != "session_route_busy" {
		t.Fatal(e)
	}
	read(channelBinding{first, false, 2})
	write(second, true, 2, channelBinding{second, true, 3})
	write(second, false, 2, channelBinding{second, true, 4})
	if _, e := k.confirm(ctx, db, first, false, 4); e == nil || e.Code != "session_channel_unavailable" {
		t.Fatal(e)
	}
	read(channelBinding{second, true, 4})
}

func (s *Service) ActiveSessionCounts() (int, int) {
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	refs := 0
	for _, u := range s.sessions.active {
		refs += u.refs
	}
	return len(s.sessions.active), refs
}

func SessionDigestForTest(key, id string) [32]byte { return sessionDigest(uuid.MustParse(key), id) }

func (s *Service) SetSessionClockForTest(seconds *atomic.Int64) {
	s.formatWindow = func(time.Time) int64 { return sessionheader.Window(time.Unix(seconds.Load(), 0)) }
}
