package quota

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
)

var ErrStale = errors.New("quota observation superseded")

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Record struct {
	ProviderKind, Revision string
	Snapshot               provider.QuotaSnapshot
	FreshUntil             time.Time
}

func begin(ctx context.Context, tx *sql.Tx, sqlite bool, id, revision string, at time.Time) (writer, string, error) {
	if uuid.Validate(id) != nil || uuid.Validate(revision) != nil || at.IsZero() || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
		return writer{}, "", ErrInvalid
	}
	w := writer{sqlite: sqlite, at: at.UTC().Truncate(time.Microsecond)}
	lock := " FOR UPDATE"
	if sqlite {
		lock = ""
	}
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT provider_kind FROM upstream_credentials WHERE id=$1 AND revision=$2 AND deleted_at IS NULL`+lock, id, revision).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return w, "", ErrGeneration
	}
	return w, kind, err
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrStale
	}
	return err
}

// Apply and Failure share the credential lock. The caller commits only on success.
func Apply(ctx context.Context, tx *sql.Tx, sqlite bool, id, revision string, s provider.QuotaSnapshot, freshUntil time.Time) error {
	if s.Validate() != nil || freshUntil.UTC().Year() > 9999 || !freshUntil.Truncate(time.Microsecond).After(s.ObservedAt.Truncate(time.Microsecond)) {
		return ErrInvalid
	}
	w, kind, err := begin(ctx, tx, sqlite, id, revision, s.ObservedAt)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	err = changed(tx.ExecContext(ctx, `INSERT INTO credential_quota_snapshots AS q(credential_id,provider_kind,credential_revision,schema_version,observed_at,fresh_until,snapshot_json)
 VALUES($1,$2,$3,2,$4,$5,$6) ON CONFLICT(credential_id) DO UPDATE SET
 credential_revision=excluded.credential_revision,schema_version=2,observed_at=excluded.observed_at,fresh_until=excluded.fresh_until,
 snapshot_json=excluded.snapshot_json,last_error_code=NULL,last_error_at=NULL
 WHERE q.schema_version<>2 OR q.credential_revision<>excluded.credential_revision OR q.observed_at IS NULL OR q.observed_at<excluded.observed_at`, id, kind, revision, w.stamp(w.at), w.stamp(freshUntil), string(raw)))
	if err != nil {
		return err
	}
	for _, l := range s.Limits {
		if l.Period.Start == nil && l.Period.ResetAt == nil {
			continue
		}
		unit, err := json.Marshal(l.Unit)
		if err != nil {
			return err
		}
		start, end := w.reset(l.Period.Start), w.reset(l.Period.ResetAt)
		if start == nil || end == nil {
			// A reset can keep the old deadline. Match a partial report to the most recently observed complete period.
			var knownStart, knownEnd instant
			err = tx.QueryRowContext(ctx, `SELECT period_start,period_end FROM credential_quota_history
 WHERE credential_id=$1 AND resource_id=$2 AND period_start IS NOT NULL AND period_end IS NOT NULL
 AND (period_start=$3 OR period_end=$4) ORDER BY observed_at DESC,period_start DESC,period_end DESC LIMIT 1`, id, l.ID, start, end).Scan(&knownStart, &knownEnd)
			if err == nil {
				start, end = w.stamp(knownStart.Time), w.stamp(knownEnd.Time)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM credential_quota_history
 WHERE credential_id=$1 AND resource_id=$2 AND observed_at<$3
 AND ((period_start=$4 AND period_end IS NULL) OR (period_start IS NULL AND period_end=$5))`, id, l.ID, w.stamp(w.at), start, end)
			if err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO credential_quota_history AS h(credential_id,provider_kind,resource_id,period_start,period_end,used,capacity,used_ratio,unit,observed_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(credential_id,resource_id,(period_start IS NULL),coalesce(period_start,period_end),coalesce(period_end,period_start)) DO UPDATE SET
 used=excluded.used,capacity=excluded.capacity,used_ratio=excluded.used_ratio,unit=excluded.unit,observed_at=excluded.observed_at
 WHERE h.observed_at<excluded.observed_at`, id, kind, l.ID, start, end, l.Used, l.Capacity, l.UsedRatio, string(unit), w.stamp(w.at))
		if err != nil {
			return err
		}
	}

	_, err = tx.ExecContext(ctx, `UPDATE quota_reset_events SET reconciled=true
 WHERE credential_id=$1 AND completed_at IS NOT NULL AND NOT reconciled`, id)
	return err
}

func Failure(ctx context.Context, tx *sql.Tx, sqlite bool, id, revision string, at time.Time, code string) error {
	if code == "" {
		return ErrInvalid
	}
	w, kind, err := begin(ctx, tx, sqlite, id, revision, at)
	if err != nil {
		return err
	}
	return changed(tx.ExecContext(ctx, `INSERT INTO credential_quota_snapshots AS q(credential_id,provider_kind,credential_revision,schema_version,last_error_at,last_error_code)
 VALUES($1,$2,$3,2,$4,$5) ON CONFLICT(credential_id) DO UPDATE SET
 schema_version=2,credential_revision=excluded.credential_revision,last_error_at=excluded.last_error_at,last_error_code=excluded.last_error_code,
 observed_at=CASE WHEN q.schema_version=2 AND q.credential_revision=excluded.credential_revision THEN q.observed_at END,
 fresh_until=CASE WHEN q.schema_version=2 AND q.credential_revision=excluded.credential_revision THEN q.fresh_until END,
 snapshot_json=CASE WHEN q.schema_version=2 AND q.credential_revision=excluded.credential_revision THEN q.snapshot_json END
 WHERE q.schema_version<>2 OR q.credential_revision<>excluded.credential_revision OR (q.observed_at IS NULL OR q.observed_at<excluded.last_error_at) AND (q.last_error_at IS NULL OR q.last_error_at<excluded.last_error_at)`, id, kind, revision, w.stamp(w.at), code))
}

const current = ` FROM credential_quota_snapshots q JOIN upstream_credentials u ON u.id=q.credential_id AND u.revision=q.credential_revision AND u.provider_kind=q.provider_kind WHERE u.deleted_at IS NULL AND q.schema_version=2`

func LastError(ctx context.Context, db reader, id string) (string, error) {
	var code string
	err := db.QueryRowContext(ctx, `SELECT coalesce(q.last_error_code,'')`+current+` AND u.id=$1`, id).Scan(&code)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return code, err
}
func Get(ctx context.Context, db reader, id string, now time.Time) (Record, error) {
	r, err := Latest(ctx, db, id)
	if err == nil && !r.FreshUntil.After(now) {
		return Record{}, sql.ErrNoRows
	}
	return r, err
}

func Latest(ctx context.Context, db reader, id string) (Record, error) {
	records, err := load(ctx, db, time.Time{}, ` AND u.id=$1`, id)
	if err != nil {
		return Record{}, err
	}
	r, ok := records[id]
	if !ok {
		return Record{}, sql.ErrNoRows
	}
	return r, nil
}

func Load(ctx context.Context, db reader, now time.Time) (map[string]Record, error) {
	return load(ctx, db, now, "")
}

func load(ctx context.Context, db reader, now time.Time, filter string, args ...any) (map[string]Record, error) {
	rows, err := db.QueryContext(ctx, `SELECT u.id,u.provider_kind,u.revision,q.snapshot_json,q.fresh_until,e.benefit_id,e.outcome
 FROM credential_quota_snapshots q JOIN upstream_credentials u ON u.id=q.credential_id AND u.revision=q.credential_revision AND u.provider_kind=q.provider_kind
 LEFT JOIN quota_reset_events e ON e.credential_id=q.credential_id AND NOT e.reconciled
 WHERE u.deleted_at IS NULL AND q.schema_version=2 AND q.snapshot_json IS NOT NULL`+filter+` ORDER BY e.requested_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := map[string]Record{}
	for rows.Next() {
		var id string
		var r Record
		var raw []byte
		var fresh instant
		var benefit, outcome *string
		if err = rows.Scan(&id, &r.ProviderKind, &r.Revision, &raw, &fresh, &benefit, &outcome); err != nil {
			return nil, err
		}
		if !fresh.After(now) {
			continue
		}
		if previous, ok := records[id]; ok {
			r = previous
		} else {
			if json.Unmarshal(raw, &r.Snapshot) != nil || r.Snapshot.Validate() != nil {
				return nil, ErrInvalid
			}
			r.FreshUntil = fresh.Time
		}
		if benefit != nil {
			for i, b := range r.Snapshot.Benefits {
				if b.ID != *benefit {
					continue
				}
				status := "unknown"
				switch *outcome {
				case "redeeming":
					status = "redeeming"
				case "reset", "already_redeemed":
					status = "redeemed"
				}
				r.Snapshot.Benefits[i].Status = status
			}
		}
		records[id] = r
	}
	return records, rows.Err()
}

type Window struct {
	ProviderKind string        `json:"provider_kind"`
	CredentialID string        `json:"credential_id"`
	ResourceID   string        `json:"resource_id"`
	PeriodStart  *time.Time    `json:"period_start,omitempty"`
	PeriodEnd    *time.Time    `json:"period_end,omitempty"`
	Used         *string       `json:"used,omitempty"`
	Capacity     *string       `json:"capacity,omitempty"`
	UsedRatio    *string       `json:"used_ratio,omitempty"`
	CostAmount   *string       `json:"cost_amount,omitempty"`
	Unit         provider.Unit `json:"unit"`
	ObservedAt   time.Time     `json:"observed_at"`
}

func sumWindowCost(ctx context.Context, db reader, sqlite bool, id string, start, end time.Time) (*string, error) {
	if start.IsZero() || !end.After(start) {
		return nil, nil
	}
	w := writer{sqlite: sqlite}
	rows, err := db.QueryContext(ctx, `SELECT CAST(cost_amount AS TEXT) FROM request_metering_facts
 WHERE upstream_credential_id=$1 AND cost_amount IS NOT NULL AND started_at>=$2 AND started_at<$3`,
		id, w.stamp(start), w.stamp(end))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	total := new(big.Rat)
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if r, ok := new(big.Rat).SetString(raw); ok {
			total.Add(total, r)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	s := total.FloatString(8)
	return &s, nil
}

func AttachLimitCosts(ctx context.Context, db reader, sqlite bool, id string, limits []provider.Limit, now time.Time) error {
	for i := range limits {
		p := limits[i].Period
		var start time.Time
		switch {
		case p.Start != nil:
			start = *p.Start
		case p.ResetAt != nil && p.DurationSeconds != nil && *p.DurationSeconds > 0:
			start = p.ResetAt.Add(-time.Duration(*p.DurationSeconds) * time.Second)
		default:
			continue
		}
		end := now.UTC()
		if p.ResetAt != nil && p.ResetAt.Before(end) {
			end = *p.ResetAt
		}
		cost, err := sumWindowCost(ctx, db, sqlite, id, start, end)
		if err != nil {
			return err
		}
		limits[i].CostAmount = cost
	}
	return nil
}

func AttachWindowCosts(ctx context.Context, db reader, sqlite bool, id string, periods []Window, now time.Time) error {
	for i := range periods {
		if periods[i].PeriodStart == nil {
			continue
		}
		end := now.UTC()
		if periods[i].PeriodEnd != nil && periods[i].PeriodEnd.Before(end) {
			end = *periods[i].PeriodEnd
		}
		cost, err := sumWindowCost(ctx, db, sqlite, id, *periods[i].PeriodStart, end)
		if err != nil {
			return err
		}
		periods[i].CostAmount = cost
	}
	return nil
}

func History(ctx context.Context, db reader, id string, limit int) ([]Window, error) {
	if limit < 1 || limit > 500 {
		return nil, ErrInvalid
	}
	rows, err := db.QueryContext(ctx, `SELECT provider_kind,credential_id,resource_id,period_start,period_end,used,capacity,used_ratio,unit,observed_at FROM credential_quota_history WHERE credential_id=$1 ORDER BY observed_at DESC,resource_id,period_end DESC,period_start DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Window{}
	for rows.Next() {
		var w Window
		var start, end *instant
		var at instant
		var unit []byte
		if err = rows.Scan(&w.ProviderKind, &w.CredentialID, &w.ResourceID, &start, &end, &w.Used, &w.Capacity, &w.UsedRatio, &unit, &at); err != nil {
			return nil, err
		}
		if start != nil {
			w.PeriodStart = &start.Time
		}
		if end != nil {
			w.PeriodEnd = &end.Time
		}
		w.ObservedAt = at.Time
		if err = json.Unmarshal(unit, &w.Unit); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
