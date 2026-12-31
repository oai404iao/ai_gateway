package onboarding

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/catalog"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/topologywrite"
)

type change struct {
	ctx                          context.Context
	tx                           *sql.Tx
	sqlite                       bool
	now, lock, user, correlation string
}

func apply(ctx context.Context, db *sql.DB, sqlite bool, user auth.Principal, in request) (string, error) {
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, db, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return "", err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	x := change{ctx: ctx, tx: tx, sqlite: sqlite, now: "now()", lock: " FOR UPDATE", user: user.UserID, correlation: uuid.NewString()}
	if sqlite {
		x.now = "ag_now()"
		x.lock = ""
	}
	if err := auth.CheckAdmin(ctx, tx, sqlite, user, auth.UpdateAdmin); err != nil {
		return "", err
	}
	var id string
	if e := in.Model.Existing; e != nil {
		id = e.ID
	} else {
		id, err = catalog.CreateTx(ctx, tx, sqlite, in.Model.Create, in.Model.Catalog != nil)
		if err != nil {
			return "", err
		}
	}
	m, err := catalog.ModelTx(ctx, tx, id, !sqlite)
	if err != nil {
		return "", err
	}
	if e := in.Model.Existing; e != nil {
		if !same(e.Updated, m.Updated) {
			return "", catalog.ErrConflict
		}
	} else {
		action := "create"
		if in.Model.Catalog != nil {
			action = "import"
		}
		if err = x.audit("model", action, id, nil, m); err != nil {
			return "", err
		}
	}
	policy, err := billing.ParseAdvanced(m.Advanced)
	if err != nil {
		return "", catalog.ErrInvalid
	}
	var profile string
	err = tx.QueryRowContext(ctx, `SELECT id FROM model_routing_profiles WHERE model_id=$1`+x.lock, id).Scan(&profile)
	if errors.Is(err, sql.ErrNoRows) {
		if !m.Enabled {
			return "", catalog.ErrInvalid
		}
		profile = uuid.NewString()
		if _, err = tx.ExecContext(ctx, `INSERT INTO model_routing_profiles(id,model_id) VALUES($1,$2)`, profile, id); err != nil {
			return "", err
		}
		err = x.audit("model_rule", "create", profile, nil, map[string]string{"id": profile, "model_id": id})
	}
	if err != nil {
		return "", err
	}
	targets := make(map[string]string)
	if err = x.register(in.Operations, m.Price, policy, targets); err != nil {
		return "", err
	}
	for _, op := range in.Operations {
		if err = x.appendRule(profile, op, targets); err != nil {
			return "", err
		}
	}
	if err = routing.Validate(ctx, tx, sqlite); err != nil {
		return "", err
	}
	return id, routing.Commit(ctx, write)
}

func same(t time.Time, s string) bool {
	stored, err := time.Parse(time.RFC3339Nano, s)
	return err == nil && stored.Equal(t)
}

func (x change) audit(kind, action, id string, before, after any) error {
	if before == nil {
		before = struct{}{}
	}
	b, err := json.Marshal(before)
	if err != nil {
		return err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	return audit.Insert(x.ctx, x.tx, audit.Entry{
		Actor:  audit.User(x.user, "admin"),
		Action: action, ObjectType: kind, ObjectID: id,
		CorrelationID: x.correlation,
		Before:        string(b), After: string(a),
	})
}

func (x change) register(ops []operation, p billing.Price, policy billing.Advanced, targets map[string]string) error {
	read, write := "to_json(available_models)", "ARRAY(SELECT jsonb_array_elements_text($1::jsonb))"
	if x.sqlite {
		read, write = "available_models", "$1"
	}
	grouped := map[string][]candidate{}
	var ids []string
	for _, op := range ops {
		for _, c := range op.Candidates {
			if grouped[c.ID] == nil {
				ids = append(ids, c.ID)
			}
			grouped[c.ID] = append(grouped[c.ID], c)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		var channel, updated, operation, multiplier string
		var raw []byte
		err := x.tx.QueryRowContext(x.ctx, `SELECT channel_id,updated_at,operation,CAST(billing_multiplier AS TEXT),`+read+` FROM channel_capabilities WHERE id=$1 AND deleted_at IS NULL`+x.lock, id).Scan(&channel, &updated, &operation, &multiplier, &raw)
		if err != nil {
			return err
		}
		if !same(grouped[id][0].Updated, updated) {
			return catalog.ErrConflict
		}
		allowed, err := topologywrite.Allows(x.ctx, x.tx, channel, operation)
		if err != nil {
			return err
		}
		if !allowed || policy.ValidatePrice(p, multiplier) != nil {
			return catalog.ErrInvalid
		}
		targets[id] = operation
		var current []string
		if json.Unmarshal(raw, &current) != nil {
			return catalog.ErrInvalid
		}
		next := slices.Clone(current)
		for _, c := range grouped[id] {
			if slices.Contains(current, c.Model) {
				continue
			}
			if !*c.Register {
				return catalog.ErrInvalid
			}
			if !slices.Contains(next, c.Model) {
				next = append(next, c.Model)
			}
		}
		if len(current) == len(next) {
			continue
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, err = x.tx.ExecContext(x.ctx, `UPDATE channel_capabilities SET available_models=`+write+`,revision=$2,updated_at=`+x.now+` WHERE id=$3`, string(encoded), uuid.NewString(), id)
		if err != nil {
			return err
		}
		for n := len(current); n < len(next); n++ {
			if err = x.audit("channel_capability", "update", id, map[string]any{"available_models": next[:n]}, map[string]any{"available_models": next[:n+1]}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (x change) appendRule(profile string, op operation, targets map[string]string) error {
	var rule, updated string
	err := x.tx.QueryRowContext(x.ctx, `SELECT id,updated_at FROM model_operation_rules WHERE model_routing_profile_id=$1 AND operation=$2`+x.lock, profile, op.Name).Scan(&rule, &updated)
	create := errors.Is(err, sql.ErrNoRows)
	if err != nil && !create {
		return err
	}
	var expected *time.Time
	if json.Unmarshal(op.Version, &expected) != nil {
		return catalog.ErrInvalid
	}
	if create != (expected == nil) || !create && !same(*expected, updated) {
		return catalog.ErrConflict
	}
	if create {
		rule = uuid.NewString()
		_, err = x.tx.ExecContext(x.ctx, `INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) VALUES($1,$2,$3,TRUE)`, rule, profile, op.Name)
		if err != nil {
			return err
		}
		_, err = x.tx.ExecContext(x.ctx, `INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id)
 SELECT r.id,m.source_model_id,r.created_at,r.id FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id WHERE r.id=$1`, rule)
		if err != nil {
			return err
		}
	}
	tiers := map[int32]string{}
	var added []candidate
	for _, c := range op.Candidates {
		if !routing.SupportsPair(op.Name, targets[c.ID]) {
			return catalog.ErrInvalid
		}
		priority := *c.Priority
		tier, ok := tiers[priority]
		if !ok {
			err = x.tx.QueryRowContext(x.ctx, `SELECT id FROM model_capability_tiers WHERE rule_id=$1 AND priority=$2`, rule, priority).Scan(&tier)
			if errors.Is(err, sql.ErrNoRows) {
				tier = uuid.NewString()
				_, err = x.tx.ExecContext(x.ctx, `INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) VALUES($1,$2,$3,$4,'weighted_random')`, tier, rule, op.Name, priority)
			}
			if err != nil {
				return err
			}
			tiers[priority] = tier
		}
		result, err := x.tx.ExecContext(x.ctx, `INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) VALUES($1,$2,$3,$4,$5,1) ON CONFLICT(tier_id,capability_id,upstream_model) DO NOTHING`, tier, op.Name, targets[c.ID], c.ID, c.Model)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 0 {
			added = append(added, c)
		}
	}
	if len(added) == 0 {
		return nil
	}
	action := "create"
	var before any
	if !create {
		action = "update"
		before = map[string]string{"updated_at": updated}
		if _, err = x.tx.ExecContext(x.ctx, `UPDATE model_operation_rules SET updated_at=`+x.now+` WHERE id=$1`, rule); err != nil {
			return err
		}
	}
	return x.audit("model_operation_rule", action, rule, before, map[string]any{"operation": op.Name, "added": added, "model_routing_profile_id": profile})
}
