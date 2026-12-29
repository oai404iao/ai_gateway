package audit

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

type Actor struct {
	kind     string
	id, role any
}

func User(id, role string) Actor { return Actor{"user", id, role} }
func System() Actor              { return Actor{kind: "system"} }

type Entry struct {
	Actor                        Actor
	Action, ObjectType, ObjectID string
	CorrelationID                string
	Before, After                string
	Reason, OccurredAt           any
}

func optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Mutations pass their own transaction. Standalone OAuth lifecycle events use the DB.
func Insert(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, e Entry) error {
	const columns = `INSERT INTO audit_logs(id,actor_type,actor_user_id,actor_role,action,object_type,object_id,correlation_id,before_redacted,after_redacted,reason`
	const values = `) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11`
	args := []any{uuid.NewString(), e.Actor.kind, e.Actor.id, e.Actor.role, e.Action, e.ObjectType, e.ObjectID, optional(e.CorrelationID), optional(e.Before), optional(e.After), e.Reason}
	query := columns + values + ")"
	if e.OccurredAt != nil {
		query = columns + ",occurred_at" + values + ",$12)"
		args = append(args, e.OccurredAt)
	}
	_, err := db.ExecContext(ctx, query, args...)
	return err
}
