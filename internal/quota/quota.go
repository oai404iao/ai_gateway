package quota

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

var ErrGeneration = errors.New("credential no longer available at this generation")
var ErrInvalid = errors.New("invalid quota observation")

const tolerance = 90 * time.Second
const matchWindow = 15 * time.Minute

type update struct {
	Allowed          *bool      `json:"allowed"`
	Limited          *bool      `json:"limit_reached"`
	PrimaryUsed      *int32     `json:"primary_used_percent"`
	PrimarySeconds   *int32     `json:"primary_window_seconds"`
	PrimaryReset     *time.Time `json:"primary_reset_at"`
	SecondaryUsed    *int32     `json:"secondary_used_percent"`
	SecondarySeconds *int32     `json:"secondary_window_seconds"`
	SecondaryReset   *time.Time `json:"secondary_reset_at"`
	Credits          *int64     `json:"reset_credits_available"`
}

type observation struct {
	kind          string
	used, seconds *int32
	reset         *time.Time
}

func (o observation) valid() bool {
	if o.used == nil && o.seconds == nil && o.reset == nil {
		return true
	}
	if o.used == nil || o.seconds == nil || o.reset == nil || *o.used < 0 || *o.used > 100 || *o.seconds <= 0 {
		return false
	}
	return o.start().Year() > 0 && o.reset.UTC().Year() <= 9999
}
func (o observation) start() time.Time {
	return o.reset.UTC().Add(-time.Duration(*o.seconds) * time.Second)
}

type writer struct {
	tx        *sql.Tx
	sqlite    bool
	id        string
	at        time.Time
	lock, now string
}

func (w writer) stamp(t time.Time) any {
	if w.sqlite {
		return t.UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	return t.UTC().Truncate(time.Microsecond)
}
func (w writer) reset(t *time.Time) any {
	if t == nil {
		return nil
	}
	return w.stamp(*t)
}

// Apply reconciles each window independently; the caller commits or rolls back the entire transaction.
func Apply(ctx context.Context, tx *sql.Tx, sqlite bool, id string, generation int64, at time.Time, raw []byte) error {
	var u update
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !json.Valid(raw) || d.Decode(&u) != nil || u.Allowed == nil || u.Limited == nil || u.Credits != nil && *u.Credits < 0 || at.IsZero() || at.UTC().Year() < 1 || at.UTC().Year() > 9999 || generation < 0 || uuid.Validate(id) != nil {
		return ErrInvalid
	}
	primary := observation{"primary", u.PrimaryUsed, u.PrimarySeconds, u.PrimaryReset}
	secondary := observation{"secondary", u.SecondaryUsed, u.SecondarySeconds, u.SecondaryReset}
	if !primary.valid() || !secondary.valid() {
		return ErrInvalid
	}
	w := writer{tx: tx, sqlite: sqlite, id: id, at: at.UTC().Truncate(time.Microsecond), lock: " FOR UPDATE", now: "now()"}
	if sqlite {
		w.lock = ""
		w.now = "ag_now()"
	}
	var enabled, reauth bool
	var threshold int32
	err := tx.QueryRowContext(ctx, `SELECT enabled,reauth_required,quota_threshold_percent FROM codex_oauth_credentials
 WHERE channel_id=$1 AND plugin_id='codex' AND refresh_generation=$2 AND deleted_at IS NULL`+w.lock, id, generation).Scan(&enabled, &reauth, &threshold)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrGeneration
	}
	if err != nil {
		return err
	}
	status := "active"
	for _, o := range []observation{primary, secondary} {
		if o.used != nil {
			if *o.used >= threshold {
				status = "draining"
			}
			if err = w.reconcile(ctx, o); err != nil {
				return err
			}
		}
	}
	if reauth || !*u.Allowed || *u.Limited {
		status = "unavailable"
	}
	if !enabled {
		status = "disabled"
	}
	_, err = tx.ExecContext(ctx, `UPDATE codex_oauth_credentials SET updated_at=`+w.now+`,
 runtime_status=$1,quota_allowed=$2,quota_limit_reached=$3,
 primary_used_percent=$4,primary_window_seconds=$5,primary_reset_at=$6,
 secondary_used_percent=$7,secondary_window_seconds=$8,secondary_reset_at=$9,
 quota_checked_at=$10,quota_reset_credits_available=$11,
 last_error_code=CASE WHEN reauth_required THEN last_error_code ELSE NULL END,
 last_error_summary=CASE WHEN reauth_required THEN last_error_summary ELSE NULL END
 WHERE channel_id=$12 AND plugin_id='codex' AND refresh_generation=$13 AND deleted_at IS NULL
 AND (quota_checked_at IS NULL OR quota_checked_at <= $10)`, status, *u.Allowed, *u.Limited, u.PrimaryUsed, u.PrimarySeconds, w.reset(u.PrimaryReset), u.SecondaryUsed, u.SecondarySeconds, w.reset(u.SecondaryReset), w.stamp(w.at), u.Credits, id, generation)
	return err
}

type instant struct{ time.Time }

func (t *instant) Scan(v any) error {
	switch x := v.(type) {
	case time.Time:
		t.Time = x.UTC()
		return nil
	case string:
		var err error
		t.Time, err = time.Parse(time.RFC3339Nano, x)
		return err
	}
	return ErrInvalid
}

func (w writer) reconcile(ctx context.Context, o observation) error {
	var current string
	var initial, last, seconds int32
	var start, reset, observed instant
	err := w.tx.QueryRowContext(ctx, `SELECT id,window_seconds,started_at,scheduled_reset_at,initial_used_percent,last_used_percent,last_observed_at
 FROM codex_quota_window_periods WHERE credential_id=$1 AND window_kind=$2 AND ended_at IS NULL`+w.lock, w.id, o.kind).Scan(&current, &seconds, &start, &reset, &initial, &last, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		return w.insert(ctx, o)
	}
	if err != nil {
		return err
	}
	if w.at.Before(observed.Time) {
		return nil
	}
	next := o.start()
	if seconds == *o.seconds && reset.Sub(*o.reset).Abs() <= tolerance || !next.After(start.Add(tolerance)) {
		_, err = w.tx.ExecContext(ctx, `UPDATE codex_quota_window_periods SET updated_at=`+w.now+`,last_used_percent=$1,last_observed_at=$2 WHERE id=$3`, *o.used, w.stamp(w.at), current)
		return err
	}
	reason, end := "natural", reset.Time
	if next.Before(reset.Add(-tolerance)) {
		manual, err := w.claim(ctx, o.kind, next)
		if err != nil {
			return err
		}
		if !manual && initial == 0 && last == 0 {
			_, err = w.tx.ExecContext(ctx, `UPDATE codex_quota_window_periods SET updated_at=`+w.now+`,window_seconds=$1,started_at=$2,scheduled_reset_at=$3,last_used_percent=$4,last_observed_at=$5 WHERE id=$6`, *o.seconds, w.stamp(next), w.stamp(*o.reset), *o.used, w.stamp(w.at), current)
			return err
		}
		reason, end = "openai_official", next
		if manual {
			reason = "manual"
		}
	}
	_, err = w.tx.ExecContext(ctx, `UPDATE codex_quota_window_periods SET updated_at=`+w.now+`,ended_at=$1,reset_reason=$2 WHERE id=$3`, w.stamp(end), reason, current)
	if err != nil {
		return err
	}
	return w.insert(ctx, o)
}

func (w writer) insert(ctx context.Context, o observation) error {
	_, err := w.tx.ExecContext(ctx, `INSERT INTO codex_quota_window_periods(id,credential_id,window_kind,window_seconds,started_at,scheduled_reset_at,initial_used_percent,last_used_percent,first_observed_at,last_observed_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$7,$8,$8)`, uuid.NewString(), w.id, o.kind, *o.seconds, w.stamp(o.start()), w.stamp(*o.reset), *o.used, w.stamp(w.at))
	return err
}

func (w writer) claim(ctx context.Context, kind string, start time.Time) (bool, error) {
	column := "primary_applied_at"
	if kind == "secondary" {
		column = "secondary_applied_at"
	}
	var event string
	err := w.tx.QueryRowContext(ctx, `SELECT id FROM codex_quota_reset_events
 WHERE credential_id=$1 AND outcome IN ('reset','already_redeemed') AND windows_reset > (
 CASE WHEN primary_applied_at IS NULL THEN 0 ELSE 1 END + CASE WHEN secondary_applied_at IS NULL THEN 0 ELSE 1 END)
 AND requested_at BETWEEN $2 AND $3 AND `+column+` IS NULL
 ORDER BY requested_at DESC,id DESC LIMIT 1`+w.lock, w.id, w.stamp(start.Add(-matchWindow)), w.stamp(start.Add(matchWindow))).Scan(&event)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = w.tx.ExecContext(ctx, `UPDATE codex_quota_reset_events SET `+column+`=$1 WHERE id=$2`, w.stamp(w.at), event)
	return err == nil, err
}
