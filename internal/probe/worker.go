package probe

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type schedule struct {
	Mode    string `json:"mode"`
	Recover bool   `json:"auto_recover"`
	Minutes int    `json:"interval_minutes"`
	Prompt  string `json:"prompt"`
}
type config struct {
	Test    schedule `json:"scheduled_testing"`
	Disable struct {
		Enabled  bool     `json:"enabled"`
		Status   []int    `json:"error_status_codes"`
		Keywords []string `json:"error_message_keywords"`
	} `json:"automatic_disable"`
}
type report struct {
	id     string
	status int
	body   []byte
}
type Worker struct {
	db     *sql.DB
	sqlite bool
	rt     *routing.Runtime
	child  *connector.Client
	j      *journal.Journal
	queue  chan report
}

func New(db *sql.DB, sqlite bool, rt *routing.Runtime, child *connector.Client, j *journal.Journal) *Worker {
	return &Worker{db: db, sqlite: sqlite, rt: rt, child: child, j: j, queue: make(chan report, 128)}
}

func (w *Worker) QueueLoad() (int, int) { return len(w.queue), cap(w.queue) }

func (w *Worker) Report(id string, status int, body []byte) {
	if status < 300 || status > 599 || uuid.Validate(id) != nil {
		return
	}
	select {
	case w.queue <- report{id, status, bytes.Clone(body[:min(len(body), 64<<10)])}:
	default:
		slog.Warn("automatic disable queue full", "capability", id)
	}
}

const policySQL = `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`

func settings(row *sql.Row) (config, error) {
	var cfg config
	var raw []byte
	err := row.Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	err = json.Unmarshal(raw, &cfg)
	return cfg, err
}

func (s schedule) valid() bool {
	return (s.Mode == "global" || s.Mode == "failure_only") && s.Minutes > 0 && s.Minutes <= int((1<<63-1)/time.Minute) && strings.TrimSpace(s.Prompt) != "" && utf8.RuneCountInString(s.Prompt) <= 4000
}

func (w *Worker) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	done := make(chan struct{})
	go func() { defer close(done); w.consume(ctx) }()
	defer func() { <-done }()
	for ctx.Err() == nil {
		cfg, err := settings(w.db.QueryRowContext(ctx, policySQL))
		delay := time.Minute
		if err == nil && cfg.Test.valid() {
			delay = time.Duration(cfg.Test.Minutes) * time.Minute
		} else if err != nil {
			slog.Warn("cannot load scheduled testing policy")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if err == nil && cfg.Test.valid() {
			w.round(ctx, cfg.Test)
		}
	}
}

func (w *Worker) consume(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-w.queue:
			if err := w.transition(ctx, r, ""); err != nil {
				slog.Warn("automatic disable failed", "capability", r.id)
			}
		}
	}
}

func (c config) reason(r report) string {
	if !c.Disable.Enabled {
		return ""
	}
	if slices.Contains(c.Disable.Status, r.status) {
		return fmt.Sprintf("automatic disable: upstream HTTP status %d", r.status)
	}
	lower := strings.ToLower(string(r.body))
	for _, raw := range c.Disable.Keywords {
		if kw := strings.TrimSpace(raw); kw != "" && strings.Contains(lower, strings.ToLower(kw)) {
			return "automatic disable: configured error keyword"
		}
	}
	return ""
}

func (w *Worker) transition(ctx context.Context, r report, recoverRevision string) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lock, now := " FOR UPDATE", "now()"
	if w.sqlite {
		lock, now = "", "ag_now()"
	}
	cfg, err := settings(tx.QueryRowContext(ctx, policySQL+lock))
	if err != nil {
		return err
	}
	action, reason := "auto_disable", cfg.reason(r)
	set := `auto_disabled=TRUE,auto_disable_reason=$1,auto_disable_at=` + now
	condition := ` AND auto_disable_allowed AND NOT auto_disabled`
	var arg any = reason
	if recoverRevision != "" {
		if !cfg.Test.Recover || !cfg.Test.valid() {
			return nil
		}
		action, reason = "auto_recover", "scheduled test succeeded"
		arg = recoverRevision
		set = `auto_disabled=FALSE,auto_disable_reason=NULL,auto_disable_at=NULL`
		condition = ` AND auto_disabled AND revision=$1`
	}
	if reason == "" {
		return nil
	}
	var id string
	stmt := `UPDATE channel_capabilities SET ` + set + `,revision=$2,updated_at=` + now + ` WHERE id=$3 AND deleted_at IS NULL AND enabled` + condition + ` RETURNING id`
	if w.sqlite && recoverRevision != "" {
		stmt = strings.NewReplacer("$1", "?1", "$2", "?2", "$3", "?3").Replace(stmt)
	}
	err = tx.QueryRowContext(ctx, stmt, arg, uuid.NewString(), r.id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	audit := func(disabled bool) string { return fmt.Sprintf(`{"auto_disabled":%t}`, disabled) }
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_type,action,object_type,object_id,before_redacted,after_redacted,reason,correlation_id) VALUES($1,'system',$2,'channel_capability',$3,$4,$5,$6,$7)`, uuid.NewString(), action, id, audit(recoverRevision != ""), audit(recoverRevision == ""), reason, uuid.NewString())
	if err != nil {
		return err
	}
	if err = routing.Validate(ctx, tx, w.sqlite); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return w.rt.Publish(publish, w.db, w.sqlite)
}
