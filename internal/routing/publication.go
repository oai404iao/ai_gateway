package routing

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"
)

type Publication struct {
	PricePending bool      `json:"price_pending"`
	Generation   uint64    `json:"generation"`
	Revision     uint64    `json:"revision"`
	Applied      uint64    `json:"applied"`
	Changing     int       `json:"changing"`
	Unknown      bool      `json:"unknown"`
	LastSuccess  time.Time `json:"last_success"`
	LastError    string    `json:"last_error"`
	Available    bool      `json:"available"`
}

var ErrPending = errors.New("configuration pending publication")
var ErrUnknown = errors.New("configuration commit unknown")

// StopDispatch closes the same gate used by View, Confirm and probe authorization.
func (r *Runtime) StopDispatch() {
	r.gate.Lock()
	defer r.gate.Unlock()
	r.stopped = true
	if r.switching != nil {
		r.switching.Broadcast()
	}
}

func (r *Runtime) Stopped() bool {
	r.gate.Lock()
	defer r.gate.Unlock()
	return r.stopped
}

func (r *Runtime) Status() Publication {
	r.gate.Lock()
	defer r.gate.Unlock()
	available := r.view() != nil
	p := r.status
	p.Available = available
	return p
}
func (r *Runtime) view() *Snapshot {
	for {
		p := &r.status
		if r.stopped || p.Unknown || p.Changing != 0 || p.Revision != p.Applied {
			return nil
		}
		if active := r.active.Load(); r.switching == nil || active == nil {
			return active
		}
		r.switching.Wait()
	}
}
func (r *Runtime) View() *Snapshot {
	r.gate.Lock()
	defer r.gate.Unlock()
	return r.view()
}

type ChangeOutcome uint8

const (
	Unknown ChangeOutcome = iota
	NotCommitted
	Committed
)

func (r *Runtime) BeginChange() func(ChangeOutcome) {
	r.gate.Lock()
	r.status.Changing++
	if r.switching != nil {
		r.switching.Broadcast()
	}
	r.gate.Unlock()
	return func(outcome ChangeOutcome) {
		r.gate.Lock()
		defer r.gate.Unlock()
		r.status.Changing--
		if outcome == NotCommitted {
			return
		}
		r.status.Revision++
		if outcome != Committed {
			r.status.Unknown = true
			r.status.LastError = "commit_unknown"
		}
	}
}
func (r *Runtime) Reload(ctx context.Context, db *sql.DB, sqlite bool) error {
	var cleanup func()
	select {
	case r.builders() <- struct{}{}:
		// A re-enabled key can settle after the snapshot read. Accept all
		// settlements during the build, then prune against the view that won.
		state := r.State()
		state.trackUsage(nil)
		defer func() {
			state.trackUsage(r.Current())
			<-r.builder
			if cleanup != nil {
				cleanup()
			}
		}()
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.gate.Lock()
		version := r.status.Revision
		prices := r.priceRevision
		changing, unknown := r.status.Changing, r.status.Unknown
		r.gate.Unlock()
		if unknown {
			return ErrUnknown
		}
		if changing != 0 {
			return ErrPending
		}
		snap := &Snapshot{keys: make(map[[32]byte]*Key), Routes: make(map[[2]string]*Route)}
		previous := r.Current()
		err := snap.read(WithRuntime(ctx, r), db, sqlite, previous)
		// Only a cold start may expose a partial snapshot. Failed candidates are
		// ineligible, and Console can still disable their scripts.
		cold := errors.Is(err, ErrScriptLoad) && previous == nil && ctx.Err() == nil
		if err == nil || cold {
			snap.Generation = r.Status().Generation + 1
			snap.sessions(previous)
		}
		r.gate.Lock()
		if err != nil && !cold {
			if !r.status.Unknown {
				r.status.LastError = "snapshot_load"
				if errors.Is(err, ErrScriptLoad) {
					r.status.LastError = "script_load"
				}
			}
			r.gate.Unlock()
			return err
		}
		if version != r.status.Revision || r.status.Changing != 0 {
			r.gate.Unlock()
			continue
		}
		r.switching = sync.NewCond(&r.gate)
		r.gate.Unlock()
		if r.reconcile != nil {
			r.reconcile(snap)
		}
		r.gate.Lock()
		discard := version != r.status.Revision || r.status.Changing != 0
		// An overlapping writer may still roll back, reopening the previous view.
		if version == r.status.Revision && r.status.Changing != 0 && r.reconcile != nil && r.Current() != nil {
			r.gate.Unlock()
			r.reconcile(r.Current())
			r.gate.Lock()
		}
		if !discard {
			r.status.Generation = snap.Generation
			r.active.Store(snap)
			r.status.Applied = version
			r.status.PricePending = prices != r.priceRevision
			if cold {
				r.status.LastError = "script_load"
			} else {
				r.status.LastSuccess = time.Now().UTC()
				r.status.LastError = ""
			}
			if r.published != nil {
				r.gate.Unlock()
				cleanup = r.published(snap)
				r.gate.Lock()
			}
		}
		r.switching.Broadcast()
		r.switching = nil
		r.gate.Unlock()
		if !discard {
			return err
		}
	}
}
func (r *Runtime) Publish(ctx context.Context, db *sql.DB, sqlite bool) error {
	r.BeginChange()(Committed)
	return r.Reload(ctx, db, sqlite)
}

type runtimeKey struct{}

func WithRuntime(ctx context.Context, r *Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, r)
}

func ExecChange(ctx context.Context, db *sql.DB, sqlite bool, query string, args ...any) (sql.Result, error) {
	tx, err := BeginWrite(ctx, db, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(tx.SQL, query, args...)
	if err != nil {
		return nil, err
	}
	if err = Commit(tx.SQL, tx); err != nil {
		return nil, err
	}
	r, _ := ctx.Value(runtimeKey{}).(*Runtime)
	if r == nil {
		return res, nil
	}
	publish, cancel := CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if err = r.Reload(publish, db, sqlite); err != nil {
		return res, errors.Join(ErrPending, err)
	}
	Applied(ctx)
	return res, nil
}

type outcomeKey struct{}

const outcomeHeader = "X-Configuration-Outcome"

func WithOutcome(ctx context.Context, h http.Header) context.Context {
	return context.WithValue(ctx, outcomeKey{}, h)
}
func Writing(ctx context.Context) {
	if h, ok := ctx.Value(outcomeKey{}).(http.Header); ok && h.Get(outcomeHeader) == "" {
		h.Set(outcomeHeader, "not_committed")
	}
}
func reportCommit(ctx context.Context, err error) {
	if h, ok := ctx.Value(outcomeKey{}).(http.Header); ok {
		if err != nil {
			h.Set(outcomeHeader, "unknown")
		} else if h.Get(outcomeHeader) != "unknown" {
			h.Set(outcomeHeader, "pending")
		}
	}
}
func Applied(ctx context.Context) {
	if h, ok := ctx.Value(outcomeKey{}).(http.Header); ok && h.Get(outcomeHeader) == "pending" {
		h.Set(outcomeHeader, "applied")
	}
}
