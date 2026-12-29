package probe

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type schedule = routing.ProbeSchedule

type report struct {
	version routing.BindingVersion
	status  int
	rule    int
}
type Worker struct {
	UploadIdleTimeout time.Duration

	db       *sql.DB
	sqlite   bool
	rt       *routing.Runtime
	socket   string
	pipeline *ledger.Pipeline
	Logs     *requestlog.Writer
	queue    chan report
	queueMu  sync.Mutex
	closed   bool
	dropped  atomic.Uint64
	forced   atomic.Uint64

	testAfterPermit func()
}

func New(db *sql.DB, sqlite bool, rt *routing.Runtime, socket string, pipeline *ledger.Pipeline) *Worker {
	return &Worker{db: db, sqlite: sqlite, rt: rt, socket: socket, pipeline: pipeline, queue: make(chan report, 128)}
}

func (w *Worker) QueueLoad() (int, int) { return len(w.queue), cap(w.queue) }

func (w *Worker) DroppedReports() uint64 { return w.dropped.Load() }

func (w *Worker) Forced() uint64 { return w.forced.Load() }

func (w *Worker) Report(b *routing.DisableBinding, status int, code string) {
	if b == nil || b.Disabled || !b.Allowed || !b.Policy.Enabled || !forwarding.SupportsDisableStatus(status) {
		return
	}
	r := report{version: b.Version, status: status}
	if !slices.Contains(b.Policy.Status, status) {
		// Free-form messages can quote the prompt. Only match the parsed upstream code/type.
		lower := strings.ToLower(code)
		for i, raw := range b.Policy.Keywords {
			if kw := strings.TrimSpace(raw); kw != "" && strings.Contains(lower, strings.ToLower(kw)) {
				r.rule = i + 1
				break
			}
		}
		if r.rule == 0 {
			return
		}
	}
	w.queueMu.Lock()
	defer w.queueMu.Unlock()
	if w.closed {
		w.dropped.Add(1)
		return
	}
	select {
	case w.queue <- r:
	default:
		w.dropped.Add(1)
	}
}

func (w *Worker) StopReports() {
	w.queueMu.Lock()
	defer w.queueMu.Unlock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
}

const policySQL = `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`

func settings(row *sql.Row) (routing.Settings, error) {
	var cfg routing.Settings
	err := routing.ReadPolicy(row, &cfg)
	return cfg, err
}

func (w *Worker) activeSchedule() schedule {
	if snap := w.rt.View(); snap != nil {
		return snap.Settings.Test
	}
	return schedule{}
}

func (w *Worker) Run(ctx, active context.Context) {
	for ctx.Err() == nil {
		cfg := w.activeSchedule()
		delay := time.Minute
		if cfg.Enabled() {
			delay = time.Duration(cfg.Minutes) * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if ctx.Err() == nil {
			w.round(ctx, active, cfg)
		}
	}
}

func (w *Worker) RunReports(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case r, ok := <-w.queue:
			if !ok {
				return
			}
			if err := w.transition(ctx, r, nil); err != nil {
				slog.Warn("automatic disable failed", "capability", r.version.ID)
			}
		}
	}
}

func (w *Worker) transition(ctx context.Context, r report, recovery *attempt) error {
	write, err := routing.BeginWrite(ctx, w.db, nil)
	if err != nil {
		return err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	lock, now := " FOR SHARE", "now()"
	if w.sqlite {
		lock, now = "", "ag_now()"
	}
	cfg, err := settings(tx.QueryRowContext(ctx, policySQL+lock))
	if err != nil {
		return err
	}
	v := r.version
	if !w.sqlite {
		if err = lockBinding(ctx, tx, v, recovery); err != nil {
			return err
		}
	}
	bindings, err := routing.DisableBindings(ctx, tx, w.sqlite, &cfg, v.ID)
	if err != nil {
		return err
	}
	b := bindings[v.ID]
	if b != nil && v.Scheduled {
		b.Version.ForProbe(cfg.Test, b.TestModel, b.PricingModel)
	}
	if b == nil || b.Version != v || b.Disabled != (recovery != nil) || recovery == nil && (!cfg.Disable.Enabled || !b.Allowed) {
		slog.Info("stale_report", "capability", v.ID)
		return nil
	}
	action, reason := "auto_disable", fmt.Sprintf("automatic disable: upstream HTTP status %d", r.status)
	if r.rule != 0 {
		reason = "automatic disable: configured error keyword"
	}
	set := `auto_disabled=TRUE,auto_disable_reason=$1,auto_disable_at=` + now
	condition := ` AND auto_disable_allowed AND NOT auto_disabled`
	var arg any = reason
	if recovery != nil {
		ok, err := w.canRecover(ctx, tx, b, recovery, cfg.Test)
		if err != nil {
			return err
		}
		if !ok {
			slog.Info("stale_report", "capability", v.ID)
			return nil
		}
		action, reason = "auto_recover", "scheduled test succeeded"
		set = `auto_disabled=FALSE,auto_disable_reason=$1,auto_disable_at=NULL`
		condition = ` AND auto_disabled`
		arg = nil
	}
	var id string
	stmt := `UPDATE channel_capabilities SET ` + set + `,revision=$2,updated_at=` + now + ` WHERE id=$3 AND revision=$4 AND deleted_at IS NULL AND enabled` + condition + ` RETURNING id`
	err = tx.QueryRowContext(ctx, stmt, arg, uuid.NewString(), v.ID, v.CapabilityRevision).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	disabledView := func(disabled bool) string { return fmt.Sprintf(`{"auto_disabled":%t}`, disabled) }
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.System(),
		Action: action, ObjectType: "channel_capability", ObjectID: id,
		CorrelationID: uuid.NewString(),
		Before:        disabledView(recovery != nil), After: disabledView(recovery == nil),
		Reason: reason,
	})
	if err != nil {
		return err
	}
	if err = routing.Validate(ctx, tx, w.sqlite); err != nil {
		return err
	}
	if err = routing.Commit(routing.WithRuntime(ctx, w.rt), write); err != nil {
		return err
	}
	publish, cancel := routing.CompletionContext(ctx, 10*time.Second)
	defer cancel()
	return w.rt.Reload(publish, w.db, w.sqlite)
}
