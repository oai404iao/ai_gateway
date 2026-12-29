package routing

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/store"
)

type lifetimeKey struct{}

// WithProcessLifetime marks the last cancellation boundary for committed work.
func WithProcessLifetime(ctx context.Context) context.Context {
	return context.WithValue(ctx, lifetimeKey{}, ctx)
}

// CompletionContext survives caller disconnects, but not the process drain deadline.
func CompletionContext(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	lifetime, ok := ctx.Value(lifetimeKey{}).(context.Context)
	if !ok {
		return finish, cancel
	}
	stop := context.AfterFunc(lifetime, cancel)
	if lifetime.Err() != nil {
		cancel()
	}
	return finish, func() { stop(); cancel() }
}

// WriteTx owns one configuration transaction. Use SQL for statements and defer Rollback.
type WriteTx struct {
	*sql.Tx
	SQL          context.Context
	lifetime     context.Context
	stopRollback func() bool
	rollback     func()
}

func BeginWrite(ctx context.Context, db *sql.DB, opts *sql.TxOptions) (*WriteTx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	life, cancel := CompletionContext(ctx, 15*time.Second)
	deadline, _ := life.Deadline()
	stopBegin := context.AfterFunc(ctx, cancel)
	tx, err := store.BeginConfigTx(life, db, opts)
	if !stopBegin() {
		cancel()
		if tx != nil {
			tx.Rollback()
		}
		return nil, ctx.Err()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	sqlCtx, stopSQL := context.WithDeadline(ctx, deadline)
	rollback := sync.OnceFunc(func() {
		stopSQL()
		tx.Rollback()
		cancel()
	})
	return &WriteTx{
		Tx: tx, SQL: sqlCtx, lifetime: life,
		rollback: rollback, stopRollback: context.AfterFunc(sqlCtx, rollback),
	}, nil
}

// Mixed handlers keep the original transaction for audit-only and observation writes.
func BeginConditionalWrite(ctx context.Context, db *sql.DB, opts *sql.TxOptions, config bool) (*WriteTx, error) {
	if config {
		return BeginWrite(ctx, db, opts)
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &WriteTx{Tx: tx, SQL: ctx, rollback: func() { tx.Rollback() }}, nil
}

func (w *WriteTx) Rollback() {
	if w.stopRollback != nil {
		w.stopRollback()
	}
	w.rollback()
}

func Commit(ctx context.Context, w *WriteTx) error {
	r, _ := ctx.Value(runtimeKey{}).(*Runtime)
	if err := ctx.Err(); err != nil {
		w.Rollback()
		return err
	}
	if r == nil {
		_, err := w.commit(ctx)
		return err
	}
	end := r.BeginChange()
	outcome, err := w.commit(ctx)
	end(outcome)
	return err
}

func CommitPrice(ctx context.Context, w *WriteTx) error {
	if _, err := w.commit(ctx); err != nil {
		return err
	}
	if r, _ := ctx.Value(runtimeKey{}).(*Runtime); r != nil {
		r.gate.Lock()
		r.priceRevision++
		r.status.PricePending = true
		r.gate.Unlock()
	}
	return nil
}

func (w *WriteTx) commit(ctx context.Context) (ChangeOutcome, error) {
	// Stopping the request rollback is the commit decision. Only the independent
	// transaction deadline can interrupt COMMIT after this point.
	if err := ctx.Err(); err != nil {
		w.Rollback()
		return NotCommitted, err
	}
	if !w.stopRollback() {
		w.Rollback()
		return NotCommitted, w.SQL.Err()
	}
	err := w.Tx.Commit()
	if err != nil {
		// On this exclusive first commit only database/sql's automatic rollback
		// can win the done CAS. Neither driver returns sql.ErrTxDone.
		if err == sql.ErrTxDone && w.lifetime.Err() != nil {
			return NotCommitted, w.lifetime.Err()
		}
		if store.CommitRejected(err) || w.Tx.Rollback() == nil {
			return NotCommitted, err
		}
		reportCommit(ctx, err)
		return Unknown, errors.Join(ErrUnknown, err)
	}
	reportCommit(ctx, nil)
	return Committed, nil
}
