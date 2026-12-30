package topology

import "github.com/oai404iao/ai_gateway/internal/routing"

func (s snapshot) summary() (object, error) {
	cfg, err := routing.LoadPolicy(s.ctx, s.tx)
	if err != nil {
		return nil, err
	}
	result := object{}
	for _, part := range []struct{ name, q string }{
		{"groups", `SELECT g.id,g.name,g.enabled,
 (SELECT count(*) FROM upstream_channels c WHERE c.deleted_at IS NULL AND c.group_id=g.id) AS channel_count,
 (SELECT count(*) FROM upstream_channels c WHERE c.deleted_at IS NULL AND c.group_id=g.id AND c.enabled) AS enabled_channel_count
 FROM routing_groups g WHERE g.deleted_at IS NULL ORDER BY g.id`},
		{"channels", `SELECT c.id,c.name,c.enabled,c.allow_extra_credits,c.allowed_clients,c.lock_session,c.filter_client_metadata,c.upstream_session_header,c.upstream_user_agent,c.group_id,coalesce(g.name,'') AS group_name,c.access_id,coalesce(a.name,'') AS access_name,a.provider_kind,u.transport_kind,c.credential_id,u.name AS credential_name,
 (SELECT count(*) FROM channel_capabilities b WHERE b.deleted_at IS NULL AND b.channel_id=c.id) AS capability_count,
 (SELECT count(*) FROM channel_capabilities b WHERE b.deleted_at IS NULL AND b.channel_id=c.id AND b.enabled AND NOT b.auto_disabled) AS enabled_capability_count
 FROM upstream_channels c LEFT JOIN routing_groups g ON g.id=c.group_id AND g.deleted_at IS NULL LEFT JOIN upstream_accesses a ON a.id=c.access_id AND a.deleted_at IS NULL LEFT JOIN upstream_credentials u ON u.id=c.credential_id AND u.deleted_at IS NULL WHERE c.deleted_at IS NULL ORDER BY c.id`},
		{"models", `SELECT m.id,m.display_name,m.source_model_id,m.enabled,p.id IS NOT NULL AS has_routing_profile,
 (SELECT count(*) FROM model_operation_rules r WHERE r.model_routing_profile_id=p.id) AS operation_rule_count,
 (SELECT count(*) FROM model_operation_rules r WHERE r.model_routing_profile_id=p.id AND r.enabled) AS enabled_operation_rule_count
 FROM models m LEFT JOIN model_routing_profiles p ON p.model_id=m.id WHERE m.deleted_at IS NULL ORDER BY m.id`},
	} {
		items, err := s.query(part.q)
		if err != nil {
			return nil, err
		}
		result[part.name] = items
	}
	for _, channel := range result["channels"].([]object) {
		override, _ := channel["transport_kind"].(string)
		channel["transport_kind"] = cfg.TransportKind(override)
	}
	counts, err := s.query(`SELECT
 (SELECT count(*) FROM model_routing_profiles p JOIN models m ON p.model_id=m.id WHERE m.deleted_at IS NULL) AS routing_profiles,
 (SELECT count(*) FROM model_operation_rules) AS operation_rules,
 (SELECT count(*) FROM channel_capabilities WHERE deleted_at IS NULL) AS channel_capabilities,
 (SELECT count(*) FROM upstream_accesses WHERE deleted_at IS NULL) AS upstream_accesses,
 (SELECT count(*) FROM upstream_credentials WHERE deleted_at IS NULL) AS upstream_credentials`)
	if err != nil {
		return nil, err
	}
	counts[0]["models"] = len(result["models"].([]object))
	counts[0]["routing_groups"] = len(result["groups"].([]object))
	counts[0]["logical_channels"] = len(result["channels"].([]object))
	result["counts"] = counts[0]
	return result, nil
}
