package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	sqlite3 "github.com/ncruces/go-sqlite3"
)

const retryCapacity = 256

var delays = [...]time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}
var errCommitUnknown = errors.New("ledger: new fact commit not confirmed")
var errAdmissionUnknown = errors.New("ledger: admission commit not confirmed")
var errUnavailable = errors.New("accounting unavailable")

type pending struct {
	event       Event
	next        time.Time
	attempts    int
	reconcile   bool
	unconfirmed bool
}
type Pipeline struct {
	OnSettled                              func(string, *big.Rat)
	identity                               atomic.Pointer[string]
	blocked                                atomic.Bool
	mu                                     sync.Mutex
	sealed                                 bool
	first                                  map[string]struct{}
	retry                                  map[string]pending
	unknownAdmissions                      []string
	retrying                               sync.Mutex
	committed, settled, settlementFailures atomic.Uint64
}

func (p *Pipeline) StopAdmissions() {
	p.mu.Lock()
	p.sealed = true
	p.mu.Unlock()
}

type Outstanding struct {
	First, Retry, UnknownAdmissions []string
}

// The handler and probe barriers own the wait. This snapshot also covers SQL
// still awaiting its first confirmation when the process deadline expires.
func (p *Pipeline) Outstanding() Outstanding {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Outstanding{
		First:             slices.Collect(maps.Keys(p.first)),
		Retry:             slices.Collect(maps.Keys(p.retry)),
		UnknownAdmissions: slices.Clone(p.unknownAdmissions),
	}
}

type Stats struct {
	Committed, Settled, SettlementFailures uint64
	Pending                                int
	Available                              bool
}

func (p *Pipeline) DatabaseID() string {
	if id := p.identity.Load(); id != nil && !p.blocked.Load() {
		return *id
	}
	return ""
}

func (p *Pipeline) CanDispatch() bool { return p.DatabaseID() != "" && p.Stats().Available }

func (p *Pipeline) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	available := !p.sealed && len(p.retry) == 0 && len(p.unknownAdmissions) == 0 && !p.blocked.Load()
	return Stats{p.committed.Load(), p.settled.Load(), p.settlementFailures.Load(), len(p.retry), available}
}

func (p *Pipeline) checkFailure(err error) {
	if err == nil {
		return
	}
	var pg *pgconn.PgError
	broken := errors.Is(err, sqlite3.CORRUPT) || errors.Is(err, sqlite3.NOTADB)
	if errors.As(err, &pg) {
		broken = strings.HasPrefix(pg.Code, "XX") || pg.Code == "42P01" || pg.Code == "42703"
	}
	if errors.Is(err, sqlite3.ERROR) {
		msg := err.Error()
		broken = strings.Contains(msg, "no such table:") || strings.Contains(msg, "no such column:") || strings.Contains(msg, "has no column named")
	}
	if broken {
		p.blocked.Store(true)
		slog.Error("ledger integrity failure; admission stopped")
	}
}

func permanent(err error) bool {
	var pg *pgconn.PgError
	return errors.Is(err, ErrConflict) || errors.Is(err, errDecimal) ||
		errors.Is(err, sqlite3.CONSTRAINT_NOTNULL) || errors.Is(err, sqlite3.CONSTRAINT_CHECK) || errors.Is(err, sqlite3.CONSTRAINT_FOREIGNKEY) || errors.Is(err, sqlite3.TOOBIG) ||
		errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23"))
}

func (p *Pipeline) mark(ctx context.Context, db *sql.DB, sqlite bool, e Event) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = p.checkIdentity(ctx, tx, sqlite); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE request_intents SET failure_code='reconcile',failed_terminal=$1 WHERE id=$2 AND failure_code IS NULL AND failed_terminal IS NULL`, payload, e.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Pipeline) Finish(ctx context.Context, db *sql.DB, sqlite bool, e Event) error {
	err := p.Persist(ctx, db, sqlite, e)
	if err == nil {
		return nil
	}
	p.settlementFailures.Add(1)
	item := pending{event: e, unconfirmed: errors.Is(err, errCommitUnknown), reconcile: permanent(err), next: time.Now().Add(delays[0])}
	if item.reconcile {
		slog.Error("accounting_reconciliation_required", "id", e.ID, "conflict", errors.Is(err, ErrConflict))
		if errors.Is(err, errPendingConflict) || p.mark(ctx, db, sqlite, e) == nil {
			p.mu.Lock()
			delete(p.first, e.ID)
			p.mu.Unlock()
			return err
		}
	}
	slog.Error("accounting_pending", "id", e.ID, "error_type", fmt.Sprintf("%T", err))
	p.mu.Lock()
	if p.retry == nil {
		p.retry = make(map[string]pending)
	}
	if _, exists := p.retry[e.ID]; !exists {
		if len(p.retry) == retryCapacity {
			p.sealed = true
			p.mu.Unlock()
			slog.Error("accounting_retry_capacity_exhausted", "id", e.ID)
			return err
		}
		item.event = e.detached()
		p.retry[e.ID] = item
	}
	delete(p.first, e.ID)
	p.mu.Unlock()
	return err
}

func (e Event) detached() Event {
	if e.AllowExtraCredits != nil {
		e.AllowExtraCredits = new(*e.AllowExtraCredits)
	}
	if e.TTFTMS != nil {
		e.TTFTMS = new(*e.TTFTMS)
	}
	if e.Usage != nil {
		e.Usage = new(*e.Usage)
	}
	if e.Price != nil {
		e.Price = new(*e.Price)
	}
	return e
}

func (p *Pipeline) Retry(ctx context.Context, db *sql.DB, sqlite bool) error {
	return p.retryDue(ctx, db, sqlite, time.Now())
}

func (p *Pipeline) retryDue(ctx context.Context, db *sql.DB, sqlite bool, now time.Time) error {
	p.retrying.Lock()
	defer p.retrying.Unlock()
	p.mu.Lock()
	var due []pending
	for _, item := range p.retry {
		if item.attempts < len(delays) && !now.Before(item.next) {
			due = append(due, item)
		}
	}
	p.mu.Unlock()
	var first error
	for _, item := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p.blocked.Load() {
			return errUnavailable
		}
		e := item.event
		var err error
		if !item.reconcile {
			err = p.Persist(ctx, db, sqlite, e)
			if err != nil {
				p.settlementFailures.Add(1)
				item.reconcile = permanent(err)
				item.unconfirmed = item.unconfirmed || errors.Is(err, errCommitUnknown)
			}
		}
		if item.reconcile {
			slog.Error("accounting_reconciliation_required", "id", e.ID)
			err = p.mark(ctx, db, sqlite, e)
		}
		p.mu.Lock()
		if _, exists := p.retry[e.ID]; !exists {
			p.mu.Unlock()
			continue
		}
		if err == nil {
			delete(p.retry, e.ID)
		} else {
			if first == nil {
				first = err
			}
			item.attempts++
			if item.attempts < len(delays) {
				item.next = time.Now().Add(delays[item.attempts])
			}
			p.retry[e.ID] = item
		}
		p.mu.Unlock()
		if item.attempts == len(delays) {
			slog.Error("accounting_retries_exhausted", "id", e.ID)
		}
	}
	return first
}

func (p *Pipeline) Drain(ctx context.Context, db *sql.DB, sqlite bool) error {
	for {
		p.mu.Lock()
		var next time.Time
		for _, item := range p.retry {
			if item.attempts < len(delays) && (next.IsZero() || item.next.Before(next)) {
				next = item.next
			}
		}
		pending := len(p.retry)
		unfinished := p.sealed && len(p.first) != 0
		unknown := p.unknownAdmissions
		p.mu.Unlock()
		if pending == 0 {
			if len(unknown) != 0 {
				return fmt.Errorf("%w: %v", errAdmissionUnknown, unknown)
			}
			if unfinished {
				return errUnavailable
			}
			return nil
		}
		if next.IsZero() || p.blocked.Load() {
			return errUnavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(next)):
			_ = p.Retry(ctx, db, sqlite)
		}
	}
}

// VerifyIdentity records the database ID that Start must match before recovering intents.
func (p *Pipeline) VerifyIdentity(ctx context.Context, db *sql.DB, sqlite bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return p.checkIdentity(ctx, tx, sqlite)
}

func (p *Pipeline) Start(ctx context.Context, db *sql.DB, sqlite bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = p.checkIdentity(ctx, tx, sqlite); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE request_intents SET failure_code=CASE WHEN failed_terminal IS NULL THEN 'orphaned' ELSE 'reconcile' END WHERE failure_code IS NULL`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT CAST(id AS TEXT) FROM request_intents`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		slog.Error("accounting_reconciliation_required", "id", id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return tx.Commit()
}
