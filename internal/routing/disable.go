package routing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/oai404iao/ai_gateway/internal/forwarding"
)

type DisablePolicy = forwarding.DisablePolicy
type ProbeSchedule = forwarding.ProbeSchedule

type BindingVersion struct {
	ID, Channel, Group, Access, Credential, Template, Proxy, Provider string
	Revision, CapabilityRevision                                      string
	UpstreamSessionHeader                                             sql.NullString
	UpstreamUserAgent                                                 string
	FilterClientMetadata                                              bool
	Digest                                                            [32]byte
	Scheduled                                                         bool
}

func (v *BindingVersion) ForProbe(cfg ProbeSchedule, model, pricing string) {
	raw, _ := json.Marshal([]any{v.Digest, cfg, model, pricing})
	v.Digest = sha256.Sum256(raw)
	v.Scheduled = true
}

type DisableBinding struct {
	TokenExpiry                        time.Time
	Version                            BindingVersion
	Policy                             DisablePolicy
	Allowed, Disabled                  bool
	TestModel, PricingModel, Operation string
	Transport                          string
	Threshold                          int
}

// Read the same projection for a routing snapshot, a scheduled test and the final write.
func DisableBindings(ctx context.Context, tx *sql.Tx, sqlite bool, cfg *Settings, id string) (map[string]*DisableBinding, error) {
	hosts, now := "to_json(p.no_proxy_hosts)", "clock_timestamp()"
	if sqlite {
		hosts, now = "p.no_proxy_hosts", "ag_now()"
	}
	q := `SELECT c.id,ch.id,g.id,a.id,coalesce(cast(k.id as text),''),coalesce(cast(t.id as text),''),coalesce(cast(p.id as text),''),a.provider_kind,
 ch.binding_revision,c.revision,a.revision,coalesce(cast(k.revision as text),''),ch.upstream_session_header,ch.upstream_user_agent,ch.filter_client_metadata,c.auto_disable_allowed,c.auto_disabled,
 coalesce(c.test_model,''),coalesce(cast(c.test_pricing_model_id as text),''),c.operation,coalesce(k.quota_threshold_percent,0),
 t.document,p.proxy_url,p.username,p.password,` + hosts + `,ps.revision,ps.settings_value,o.provider_data,
 a.connect_timeout_ms,a.response_header_timeout_ms,a.stream_idle_timeout_ms,a.base_url,coalesce(k.transport_kind,''),c.request_compression,c.override_document,o.access_token_expires_at
 FROM channel_capabilities c JOIN upstream_channels ch ON ch.id=c.channel_id JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id
 LEFT JOIN config_templates t ON t.id=c.config_template_id AND t.enabled
 LEFT JOIN provider_settings ps ON ps.provider_kind=a.provider_kind AND ps.schema_version=1
 LEFT JOIN upstream_credentials k ON k.id=ch.credential_id AND k.provider_kind=a.provider_kind AND k.enabled AND k.deleted_at IS NULL
 LEFT JOIN proxies p ON p.id=k.proxy_id AND p.enabled
 LEFT JOIN oauth_credentials o ON o.credential_id=k.id AND k.kind='oauth' AND o.provider_kind=a.provider_kind AND NOT o.reauth_required AND o.deleted_at IS NULL AND o.refresh_state='idle' AND (o.access_token_expires_at IS NULL OR o.access_token_expires_at>` + now + `)
 WHERE c.enabled AND c.deleted_at IS NULL AND ch.enabled AND ch.deleted_at IS NULL AND g.enabled AND g.deleted_at IS NULL AND a.enabled AND a.deleted_at IS NULL
 AND (ch.credential_id IS NULL OR k.id IS NOT NULL) AND (k.kind!='oauth' OR k.id IS NULL OR o.credential_id IS NOT NULL)
 AND (c.config_template_id IS NULL OR t.id IS NOT NULL) AND (k.proxy_id IS NULL OR p.id IS NOT NULL)`
	var args []any
	if id != "" {
		q += ` AND c.id=$1`
		args = append(args, id)
	} else {
		q += ` AND c.auto_disable_allowed AND NOT c.auto_disabled`
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*DisableBinding)
	for rows.Next() {
		b := &DisableBinding{Policy: cfg.Disable}
		v := &b.Version
		var expiry any
		var ch, a, k string
		var template, hosts, settings, data, override []byte
		var base, transport, compression string
		var proxy, user, password *string
		var providerRev, connect, head, idle *int64
		if err = rows.Scan(&v.ID, &v.Channel, &v.Group, &v.Access, &v.Credential, &v.Template, &v.Proxy, &v.Provider, &ch, &v.CapabilityRevision, &a, &k, &v.UpstreamSessionHeader, &v.UpstreamUserAgent, &v.FilterClientMetadata, &b.Allowed, &b.Disabled, &b.TestModel, &b.PricingModel, &b.Operation, &b.Threshold, &template, &proxy, &user, &password, &hosts, &providerRev, &settings, &data, &connect, &head, &idle, &base, &transport, &compression, &override, &expiry); err != nil {
			return nil, err
		}
		b.TokenExpiry, err = timestamp(expiry)
		if err != nil {
			return nil, err
		}
		b.Transport, err = resolveTransport(cfg, transport)
		if err != nil {
			return nil, err
		}
		v.Revision = ch + ":" + v.CapabilityRevision + ":" + a + ":" + k
		timeout := func(ms *int64, seconds int) int64 {
			if ms != nil {
				return *ms
			}
			return int64(seconds) * 1000
		}
		h := cfg.Upstream.Head
		switch b.Operation {
		case "web_search":
			h = cfg.Upstream.Search
		case "images_generation", "images_edit":
			h = cfg.Upstream.Images
		}
		raw, err := json.Marshal([]any{b.Policy, base, b.Transport, compression, override, template, proxy, user, password, hosts, providerRev, settings, data, timeout(connect, cfg.Upstream.Connect), timeout(head, h), timeout(idle, cfg.Upstream.Idle)})
		if err != nil {
			return nil, err
		}
		v.Digest = sha256.Sum256(raw)
		out[v.ID] = b
	}
	return out, rows.Err()
}
