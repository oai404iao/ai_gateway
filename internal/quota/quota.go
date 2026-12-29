package quota

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
)

var ErrGeneration = errors.New("credential no longer available at this generation")
var ErrInvalid = errors.New("invalid quota observation")

type writer struct {
	sqlite bool
	at     time.Time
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

func AuthStatus(reauth bool, refreshState string, expiresAt *time.Time, now time.Time) string {
	switch {
	case reauth:
		return "reauth_required"
	case refreshState == "uncertain":
		return "uncertain"
	case expiresAt != nil && !expiresAt.After(now):
		return "expired"
	default:
		return "valid"
	}
}

func BeginReset(ctx context.Context, tx *sql.Tx, sqlite bool, id, revision, actor, operationID, benefitID string, now time.Time) error {
	if uuid.Validate(actor) != nil || uuid.Validate(operationID) != nil {
		return ErrInvalid
	}
	w, _, err := begin(ctx, tx, sqlite, id, revision, now)
	if err != nil {
		return err
	}
	r, err := Get(ctx, tx, id, now)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	for _, b := range r.Snapshot.Benefits {
		if b.ID != benefitID || b.Kind != "quota_reset" || b.Status != "available" || b.AvailableCount == nil || *b.AvailableCount <= 0 || b.ExpiresAt != nil && !b.ExpiresAt.After(now) {
			continue
		}
		return changed(tx.ExecContext(ctx, `INSERT INTO quota_reset_events(id,credential_id,actor_user_id,requested_at,outcome,windows_reset,correlation_id,benefit_id)
 VALUES($1,$2,$3,$4,'redeeming',0,$1,$5) ON CONFLICT DO NOTHING`, operationID, id, actor, w.stamp(now), benefitID))
	}
	return ErrStale
}

func FinishReset(ctx context.Context, tx *sql.Tx, sqlite bool, operationID string, result provider.ResetResult, now time.Time) error {
	if now.IsZero() || result.Outcome == "redeeming" {
		return ErrInvalid
	}
	w := writer{sqlite: sqlite}
	return changed(tx.ExecContext(ctx, `UPDATE quota_reset_events SET outcome=$1,windows_reset=$2,completed_at=$3 WHERE id=$4 AND outcome='redeeming'`, result.Outcome, result.Count, w.stamp(now), operationID))
}

// RecoverResets runs before the single gateway instance accepts requests.
func RecoverResets(ctx context.Context, db *sql.DB, sqlite bool) error {
	w := writer{sqlite: sqlite}
	_, err := db.ExecContext(ctx, `UPDATE quota_reset_events SET outcome='unknown',completed_at=$1 WHERE outcome='redeeming'`, w.stamp(time.Now()))
	return err
}
