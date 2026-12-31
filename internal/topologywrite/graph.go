package topologywrite

import (
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type rule struct {
	Profile   string `json:"model_routing_profile_id"`
	Operation string `json:"operation"`
	Enabled   *bool  `json:"enabled"`
	Tiers     []struct {
		Priority   *int32 `json:"priority"`
		Strategy   string `json:"selection_strategy"`
		Candidates []struct {
			ID     string `json:"capability_id"`
			Model  string `json:"upstream_model"`
			Weight int32  `json:"weight"`
		} `json:"candidates"`
	} `json:"routing_tiers"`
}

func (x *mutation) rule(b []byte) error {
	var r rule
	if !consolehttp.Decode(b, &r) || !consolehttp.ValidID(r.Profile) || r.Enabled == nil || r.Tiers == nil || *r.Enabled && len(r.Tiers) == 0 {
		return invalid
	}
	if x.action == "update" {
		if err := x.require(`SELECT 1 FROM model_operation_rules WHERE id=$1 AND model_routing_profile_id=$2 AND operation=$3`, x.id, r.Profile, r.Operation); err != nil {
			return err
		}
		if err := x.run(`DELETE FROM model_capability_tiers WHERE rule_id=$1`, x.id); err != nil {
			return err
		}
	}
	if err := x.save("model_routing_profile_id,operation,enabled", r.Profile, r.Operation, *r.Enabled); err != nil {
		return err
	}
	catalog := "available_models"
	if !x.sqlite {
		catalog = "to_json(available_models)"
	}
	for _, tier := range r.Tiers {
		if tier.Priority == nil || len(tier.Candidates) == 0 {
			return invalid
		}
		id := uuid.NewString()
		if err := x.run(`INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) VALUES($1,$2,$3,$4,$5)`, id, x.id, r.Operation, *tier.Priority, tier.Strategy); err != nil {
			return err
		}
		for _, c := range tier.Candidates {
			var raw []byte
			if !consolehttp.ValidID(c.ID) {
				return invalid
			}
			var channel, target string
			if err := x.tx.QueryRowContext(x.ctx, `SELECT channel_id,operation,`+catalog+` FROM channel_capabilities WHERE id=$1 AND deleted_at IS NULL`, c.ID).Scan(&channel, &target, &raw); err != nil {
				return reference(err)
			}
			if !routing.SupportsPair(r.Operation, target) || !contains(raw, c.Model) {
				return invalid
			}
			if err := x.allow(channel, target); err != nil {
				return err
			}
			if err := x.run(`INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) VALUES($1,$2,$3,$4,$5,$6)`, id, r.Operation, target, c.ID, c.Model, c.Weight); err != nil {
				return err
			}
		}
	}
	return nil
}

func (x *mutation) remove() error {
	switch x.table {
	case "routing_groups":
		if err := x.unused(`SELECT EXISTS(SELECT 1 FROM upstream_channels WHERE group_id=$1 AND deleted_at IS NULL)`); err != nil {
			return err
		}
		return x.run(`UPDATE routing_groups SET enabled=false,deleted_at=`+x.now+`,updated_at=`+x.now+` WHERE id=$1`, x.id)
	case "upstream_channels":
		if err := x.unused(`SELECT EXISTS(SELECT 1 FROM channel_capabilities WHERE channel_id=$1 AND deleted_at IS NULL)`); err != nil {
			return err
		}
		return x.run(`UPDATE upstream_channels SET enabled=false,deleted_at=`+x.now+`,updated_at=`+x.now+`,binding_revision=$1 WHERE id=$2`, uuid.NewString(), x.id)
	case "channel_capabilities":
		rows, err := x.tx.QueryContext(x.ctx, `SELECT DISTINCT t.rule_id FROM model_capability_tiers t JOIN model_capability_candidates c ON c.tier_id=t.id WHERE c.capability_id=$1`, x.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if err = x.run(`DELETE FROM model_capability_candidates WHERE capability_id=$1`, x.id); err != nil {
			return err
		}
		for _, id := range ids {
			if err = x.run(`DELETE FROM model_capability_tiers WHERE rule_id=$1 AND NOT EXISTS(SELECT 1 FROM model_capability_candidates c WHERE c.tier_id=model_capability_tiers.id)`, id); err != nil {
				return err
			}
			if err = x.run(`UPDATE model_operation_rules SET enabled=enabled AND EXISTS(SELECT 1 FROM model_capability_tiers t WHERE t.rule_id=model_operation_rules.id),updated_at=`+x.now+` WHERE id=$1`, id); err != nil {
				return err
			}
		}
		if err = x.run(`UPDATE transform_scripts SET updated_at=`+x.now+` WHERE id IN (SELECT script_id FROM capability_scripts WHERE capability_id=$1)`, x.id); err != nil {
			return err
		}
		return x.run(`UPDATE channel_capabilities SET enabled=false,auto_disabled=false,auto_disable_reason=NULL,auto_disable_at=NULL,deleted_at=`+x.now+`,updated_at=`+x.now+`,revision=$1 WHERE id=$2`, uuid.NewString(), x.id)
	}
	return invalid
}

func (x *mutation) unused(q string) error {
	var used bool
	if err := x.tx.QueryRowContext(x.ctx, q, x.id).Scan(&used); err != nil {
		return err
	}
	if used {
		return conflict
	}
	return nil
}
