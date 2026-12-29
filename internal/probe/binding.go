package probe

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func lockBinding(ctx context.Context, tx *sql.Tx, v routing.BindingVersion, recovery *attempt) error {
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM provider_settings WHERE provider_kind=$1 FOR SHARE`, v.Provider).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		// A first INSERT cannot be serialized by locking an absent row.
		_, err = tx.ExecContext(ctx, `LOCK TABLE provider_settings IN SHARE MODE`)
	}
	if err != nil {
		return err
	}
	pricing := ""
	if recovery != nil {
		pricing = recovery.event.ModelID
	}
	for _, row := range []struct{ query, id string }{
		{`SELECT 1 FROM models WHERE id=$1 FOR SHARE`, pricing},
		{`SELECT 1 FROM routing_groups WHERE id=$1 FOR SHARE`, v.Group},
		{`SELECT 1 FROM proxies WHERE id=$1 FOR SHARE`, v.Proxy},
		{`SELECT 1 FROM config_templates WHERE id=$1 FOR SHARE`, v.Template},
		{`SELECT 1 FROM upstream_accesses WHERE id=$1 FOR SHARE`, v.Access},
		{`SELECT 1 FROM oauth_credentials WHERE credential_id=$1 FOR SHARE`, v.Credential},
		{`SELECT 1 FROM upstream_credentials WHERE id=$1 FOR SHARE`, v.Credential},
		{`SELECT 1 FROM upstream_channels WHERE id=$1 FOR SHARE`, v.Channel},
		{`SELECT 1 FROM channel_capabilities WHERE id=$1 FOR UPDATE`, v.ID},
	} {
		if row.id == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, row.query, row.id); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) canRecover(ctx context.Context, tx *sql.Tx, b *routing.DisableBinding, a *attempt, cfg schedule) (bool, error) {
	if !cfg.Recover || cfg != a.schedule || b.TestModel != a.model || b.PricingModel != a.event.ModelID || b.Operation != a.op {
		return false, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT m.advanced_billing FROM models m JOIN channel_identity_registry ci ON ci.id=$1 AND ci.capability_id=ci.id JOIN group_identity_registry gi ON gi.id=$2 WHERE m.id=$3 AND m.enabled AND m.deleted_at IS NULL AND m.currency='USD'`, b.Version.ID, b.Version.Group, b.PricingModel).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	policy, err := billing.ParseAdvanced(raw)
	if err != nil {
		return false, err
	}
	if _, err = policy.ValidateTier(a.event.RequestedServiceTier); err != nil {
		return false, nil
	}
	var record quota.Record
	c := a.lease.Candidate
	c.TokenExpiry = b.TokenExpiry
	if c.Credential != "" {
		record, err = quota.Get(ctx, tx, c.Credential, time.Now())
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	decision := w.rt.ProbeDecision(c, a.provider, record.Snapshot, record.FreshUntil, b.Threshold)
	return decision.State == "available", nil
}
