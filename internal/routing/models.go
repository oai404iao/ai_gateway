package routing

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
)

type ListedModel struct {
	Slug, DisplayName string
	Capabilities      json.RawMessage
	ServiceTiers      []ModelTier
	DefaultDisabled   bool
	Policy            billing.Advanced
	grants            []modelGrant
}

type ModelTier struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

type modelGrant struct {
	group, channel, operation string
	clients                   clientinfo.Set
}

func (m *ListedModel) Access(k *Key, client clientinfo.Client) (visible, websocket bool) {
	for _, g := range m.grants {
		c := Candidate{Group: g.group, Channel: g.channel, ChannelPolicy: ChannelPolicy{AllowedClients: g.clients}}
		if k.Exclusion(&c, client) == "" {
			visible = true
			if g.operation == "responses-ws" {
				return true, true
			}
		}
	}
	return visible, false
}

// A disabled channel can still advertise a model, but only to keys with a grant
// for a capability that actually lists the chosen upstream model.
func (s *Snapshot) loadModels(ctx context.Context, tx *sql.Tx, sqlite bool, policies map[string]ChannelPolicy) error {
	available := "x.upstream_model=ANY(c.available_models)"
	if sqlite {
		available = "ag_array_contains(c.available_models,x.upstream_model)"
	}
	s.inactive = make(map[healthOwner]bool)
	return query(ctx, tx, `SELECT m.source_model_id,m.display_name,m.advanced_billing,g.id,ch.id,r.operation,x.target_operation,a.id,c.id,x.upstream_model,r.enabled AND m.enabled AND `+available+`
 FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id
 JOIN model_capability_tiers t ON t.rule_id=r.id AND t.operation=r.operation JOIN model_capability_candidates x ON x.tier_id=t.id AND x.operation=t.operation
 JOIN channel_capabilities c ON c.id=x.capability_id AND c.operation=x.target_operation JOIN upstream_channels ch ON ch.id=c.channel_id
 JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id
 WHERE m.deleted_at IS NULL AND c.deleted_at IS NULL AND ch.deleted_at IS NULL AND g.deleted_at IS NULL AND a.deleted_at IS NULL ORDER BY m.id`, func(row *sql.Rows) error {
		var slug, displayName, target string
		var raw []byte
		var grant modelGrant
		var owner healthOwner
		var listed bool
		if err := row.Scan(&slug, &displayName, &raw, &grant.group, &grant.channel, &grant.operation, &target, &owner.access, &owner.target.ID, &owner.target.Model, &listed); err != nil {
			return err
		}
		if !SupportsPair(grant.operation, target) {
			return fmt.Errorf("%w: unsupported operation pair %s → %s", ErrInvalidConfig, grant.operation, target)
		}
		s.inactive[owner] = true
		s.inactive[healthOwner{access: owner.access}] = true
		if !listed {
			return nil
		}
		if len(s.Models) == 0 || s.Models[len(s.Models)-1].Slug != slug {
			var metadata struct {
				Capabilities json.RawMessage `json:"client_capabilities"`
				Tiers        []struct {
					ID          string
					Enabled     *bool
					Description *string
				} `json:"service_tiers"`
			}
			if err := json.Unmarshal(raw, &metadata); err != nil {
				return err
			}
			if strings.TrimSpace(displayName) == "" {
				displayName = slug
			}
			policy, err := billing.ParseAdvanced(raw)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
			}
			m := ListedModel{Slug: slug, DisplayName: displayName, Capabilities: metadata.Capabilities, ServiceTiers: []ModelTier{}, Policy: policy}
			for _, tier := range metadata.Tiers {
				if tier.ID == "auto" {
					continue
				}
				if tier.Enabled == nil || *tier.Enabled {
					m.ServiceTiers = append(m.ServiceTiers, ModelTier{tier.ID, tier.ID, tier.Description})
				} else if tier.ID == "default" {
					m.DefaultDisabled = true
				}
			}
			s.Models = append(s.Models, m)
		}
		m := &s.Models[len(s.Models)-1]
		grant.clients = policies[grant.channel].AllowedClients
		m.grants = append(m.grants, grant)
		return nil
	})
}
