package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

var errConflict = errors.New("stale model version")
var errInvalid = errors.New("invalid model")

type mutation struct {
	ID          string `json:"id"`
	Correlation string `json:"correlation_id"`
}

func (c catalog) mutate(ctx context.Context, user auth.Principal, id string, version time.Time, in modelInput, method string) (mutation, error) {
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, c.db, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return mutation{}, err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	lock := " FOR UPDATE"
	if c.sqlite {
		lock = ""
	}
	if err := auth.CheckAdmin(ctx, tx, c.sqlite, user, auth.UpdateAdmin); err != nil {
		return mutation{}, err
	}
	before := []byte("{}")
	var old model
	if method == http.MethodPost {
		id = uuid.NewString()
	} else {
		old, err = scan(tx.QueryRowContext(ctx, selectModel+` WHERE id=$1 AND deleted_at IS NULL`+lock, id))
		if err != nil {
			return mutation{}, err
		}
		current, err := time.Parse(time.RFC3339Nano, old.Updated)
		if err != nil {
			return mutation{}, err
		}
		if !current.Equal(version) {
			return mutation{}, errConflict
		}
		before, err = json.Marshal(old)
		if err != nil {
			return mutation{}, err
		}
	}
	var reason any
	action := "create"
	if method == http.MethodDelete {
		action = "delete"
		reason, err = c.remove(ctx, tx, id, user.UserID)
	} else {
		if method == http.MethodPut {
			action = "update"
		}
		err = c.save(ctx, tx, id, in, old)
	}
	if err != nil {
		return mutation{}, err
	}
	if err = routing.Validate(ctx, tx, c.sqlite); err != nil {
		return mutation{}, err
	}
	next, err := scan(tx.QueryRowContext(ctx, selectModel+` WHERE id=$1`, id))
	if err != nil {
		return mutation{}, err
	}
	after, err := json.Marshal(next)
	if err != nil {
		return mutation{}, err
	}
	result := mutation{id, uuid.NewString()}
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(user.UserID, user.Role),
		Action: action, ObjectType: "model", ObjectID: id,
		CorrelationID: result.Correlation,
		Before:        string(before), After: string(after), Reason: reason,
	})
	if err != nil {
		return mutation{}, err
	}
	if method == http.MethodPut && old.Source == next.Source && old.Enabled == next.Enabled {
		beforePolicy, firstErr := billing.ParseAdvanced(old.Advanced)
		afterPolicy, lastErr := billing.ParseAdvanced(next.Advanced)
		if firstErr == nil && lastErr == nil && beforePolicy.SameTierAccess(afterPolicy) {
			return result, routing.CommitPrice(ctx, write)
		}
	}
	return result, routing.Commit(ctx, write)
}

func (c catalog) save(ctx context.Context, tx *sql.Tx, id string, in modelInput, old model) error {
	if old.Source != in.Source {
		var duplicate bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM models WHERE source_model_id=$1 AND deleted_at IS NULL)`, in.Source).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return errConflict
		}
	}
	if old.ID != "" && old.Source != in.Source {
		var routed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM model_routing_profiles WHERE model_id=$1)`, id).Scan(&routed); err != nil {
			return err
		}
		if routed {
			return errInvalid
		}
	}
	parsePolicy := billing.ParseAdvancedInput
	if in.Advanced == nil {
		in.Advanced = old.Advanced
		parsePolicy = billing.ParseAdvanced
	}
	if in.Advanced == nil {
		in.Advanced = json.RawMessage(`{"long_context_tiers":[],"request_multipliers":[]}`)
	}
	policy, err := parsePolicy(in.Advanced)
	if err != nil {
		return errInvalid
	}
	p := billing.Price{Mode: in.Mode, FlatUnitPrice: in.FlatUnit.String(), Input: in.Input.String(), Cached: in.Cached.String(), CacheWrite: in.CacheWrite.String(), Output: in.Output.String(), Unit: in.Unit}
	if err = policy.ValidatePrice(p, "1"); err != nil {
		return errInvalid
	}
	if old.ID != "" {
		if err = validateChannels(ctx, tx, id, p, policy); err != nil {
			return err
		}
	}
	var effective any = in.Effective.UTC().Truncate(time.Microsecond)
	now := "now()"
	if c.sqlite {
		effective = in.Effective.UTC().Format(consolehttp.Micros)
		now = "ag_now()"
	}
	var payload any
	if in.Payload != nil {
		payload = string(in.Payload)
	} else if old.ID == "" {
		payload = "{}"
	}
	args := []any{in.Source, in.Name, in.Provider, *in.Enabled, p.Mode, p.FlatUnitPrice, p.Unit, p.Input, p.Cached, p.CacheWrite, p.Output, effective, string(in.Advanced), payload, id}
	q := `INSERT INTO models(source_model_id,display_name,provider_name,enabled,billing_mode,flat_unit_price,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at,advanced_billing,source_payload,id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`
	if old.ID != "" {
		q = `UPDATE models SET source_model_id=$1,display_name=$2,provider_name=$3,enabled=$4,billing_mode=$5,flat_unit_price=$6,price_unit_tokens=$7,input_unit_price=$8,cached_input_unit_price=$9,cache_write_unit_price=$10,output_unit_price=$11,price_effective_at=$12,advanced_billing=$13,source_payload=COALESCE($14,source_payload),updated_at=` + now + ` WHERE id=$15 AND deleted_at IS NULL`
	}
	_, err = tx.ExecContext(ctx, q, args...)
	return err
}

func validateChannels(ctx context.Context, tx *sql.Tx, id string, p billing.Price, policy billing.Advanced) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT CAST(c.billing_multiplier AS TEXT) FROM channel_capabilities c WHERE c.deleted_at IS NULL AND (c.test_pricing_model_id=$1 OR c.id IN (
 SELECT x.capability_id FROM model_capability_candidates x JOIN model_capability_tiers t ON t.id=x.tier_id JOIN model_operation_rules r ON r.id=t.rule_id JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id WHERE p.model_id=$1))`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return err
		}
		if policy.ValidatePrice(p, f) != nil {
			return errInvalid
		}
	}
	return rows.Err()
}

func (c catalog) remove(ctx context.Context, tx *sql.Tx, id, user string) (string, error) {
	now, revision := "now()", "gen_random_uuid()"
	if c.sqlite {
		now, revision = "ag_now()", "ag_md5_uuid(hex(randomblob(32)))"
	}
	rules, err := tx.ExecContext(ctx, `UPDATE model_operation_rules SET enabled=FALSE,updated_at=`+now+` WHERE enabled AND model_routing_profile_id IN (SELECT id FROM model_routing_profiles WHERE model_id=$1)`, id)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM model_capability_tiers WHERE rule_id IN (SELECT r.id FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id WHERE p.model_id=$1)`, id)
	if err != nil {
		return "", err
	}
	tests, err := tx.ExecContext(ctx, `UPDATE channel_capabilities SET test_model=NULL,test_pricing_model_id=NULL,updated_at=`+now+`,revision=`+revision+` WHERE test_pricing_model_id=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE models SET enabled=FALSE,deleted_at=`+now+`,deleted_by=$1,updated_at=`+now+` WHERE id=$2 AND deleted_at IS NULL`, user, id)
	if err != nil {
		return "", err
	}
	n, _ := rules.RowsAffected()
	m, _ := tests.RowsAffected()
	return fmt.Sprintf("%d operation rules disabled; %d scheduled test references cleared", n, m), nil
}
