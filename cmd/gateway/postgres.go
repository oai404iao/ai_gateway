package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// The two-int namespace is disjoint from the bigint migration and business locks.
const (
	gatewayClass = 0x41494757
	gatewayRun   = 0x52554e31
)

type gatewayLock struct {
	conn       *pgx.Conn
	stop, done chan struct{}
	mu         sync.Mutex
	lost       bool
	onLost     func()
}

func lockPostgres(ctx context.Context, url string, onLost func()) (*gatewayLock, error) {
	if !strings.HasPrefix(url, "postgres://") && !strings.HasPrefix(url, "postgresql://") {
		return nil, errors.New("unsupported database URL")
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, errors.New("cannot open PostgreSQL gateway lock session")
	}
	var acquired bool
	err = conn.QueryRow(ctx, `SELECT pg_catalog.pg_try_advisory_lock($1, $2)`, gatewayClass, gatewayRun).Scan(&acquired)
	if err != nil || !acquired {
		conn.Close(ctx)
		if err != nil {
			return nil, errors.New("cannot acquire PostgreSQL gateway lock")
		}
		return nil, errors.New("gateway already running on this database")
	}
	l := &gatewayLock{conn: conn, stop: make(chan struct{}), done: make(chan struct{}), onLost: onLost}
	go l.watch()
	return l, nil
}

func (l *gatewayLock) watch() {
	defer close(l.done)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-tick.C:
			if !l.check() {
				return
			}
		}
	}
}

func (l *gatewayLock) check() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var held bool
	err := l.conn.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_catalog.pg_locks
 WHERE pid=pg_catalog.pg_backend_pid() AND locktype='advisory' AND mode='ExclusiveLock'
 AND classid=$1 AND objid=$2 AND objsubid=2 AND granted)`, uint32(gatewayClass), uint32(gatewayRun)).Scan(&held)
	if err != nil || !held {
		l.lost = true
		l.onLost()
		slog.Error("gateway lock lost", "check_failed", err != nil)
	}
	return !l.lost
}

func (l *gatewayLock) close() error {
	close(l.stop)
	<-l.done
	held := l.check()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := l.conn.Close(ctx)
	if !held {
		return errors.New("gateway lock lost")
	}
	if err != nil {
		return errors.New("cannot close PostgreSQL gateway lock session")
	}
	return nil
}
