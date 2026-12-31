package scriptpreview

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type binding struct {
	Position         int      `json:"position"`
	ScriptID         string   `json:"script_id,omitempty"`
	Version          int      `json:"version,omitempty"`
	Draft            bool     `json:"draft"`
	Enabled          bool     `json:"enabled"`
	EffectiveEnabled bool     `json:"effective_enabled"`
	Hooks            []string `json:"hooks"`
	script           quickjs.Binding
}

type capability struct {
	target, provider, userAgent string
	filter                      bool
	settings                    []byte
	models                      []string
	dsl                         *transform.Plan
	template                    *transform.Plan
	bindings                    []binding
	pricing                     *billing.Advanced
}

// Read only the editable business settings. A routing snapshot also contains
// credentials and would exclude capabilities not yet attached to a live route.
func (c *capability) load(ctx context.Context, db *sql.DB, sqlite bool, id, model string) error {
	opts := &sql.TxOptions{ReadOnly: true}
	if !sqlite {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	models := "to_json(c.available_models)"
	if sqlite {
		models = "c.available_models"
	}
	var catalog, template, override, pricing []byte
	err = tx.QueryRowContext(ctx, `SELECT c.operation,a.provider_kind,ch.filter_client_metadata,ch.upstream_user_agent,
 ps.settings_value,`+models+`,t.document,c.override_document,m.advanced_billing
 FROM channel_capabilities c
 JOIN upstream_channels ch ON ch.id=c.channel_id AND ch.deleted_at IS NULL
 JOIN upstream_accesses a ON a.id=ch.access_id AND a.deleted_at IS NULL
 LEFT JOIN provider_settings ps ON ps.provider_kind=a.provider_kind AND ps.schema_version=1
 LEFT JOIN config_templates t ON t.id=c.config_template_id AND t.enabled
 LEFT JOIN models m ON m.source_model_id=$1 AND m.deleted_at IS NULL
 WHERE c.id=$2 AND c.deleted_at IS NULL AND (c.config_template_id IS NULL OR t.id IS NOT NULL)`, model, id).
		Scan(&c.target, &c.provider, &c.filter, &c.userAgent, &c.settings, &catalog, &template, &override, &pricing)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(catalog, &c.models); err != nil {
		return err
	}
	c.dsl, err = transform.CompileOperation(c.target, template, override)
	if err != nil {
		return err
	}
	c.template, err = transform.CompileOperation(c.target, template, nil)
	if err != nil {
		return err
	}
	if pricing != nil {
		advanced, err := billing.ParseAdvanced(pricing)
		if err != nil {
			return err
		}
		c.pricing = &advanced
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.script_id,b.enabled,coalesce(s.active_version,0),coalesce(v.sdk_version,0),coalesce(v.source,''),b.config
 FROM capability_scripts b JOIN transform_scripts s ON s.id=b.script_id
 LEFT JOIN transform_script_versions v ON v.script_id=s.id AND v.version=s.active_version
 WHERE b.capability_id=$1 ORDER BY b.position`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		b := binding{Position: len(c.bindings), Hooks: []string{}}
		var config []byte
		if err = rows.Scan(&b.ScriptID, &b.Enabled, &b.Version, &b.script.SDKVersion, &b.script.Source, &config); err != nil {
			return err
		}
		b.script.ScriptID, b.script.Version, b.script.Config = b.ScriptID, b.Version, config
		b.EffectiveEnabled = b.Enabled && b.Version > 0
		c.bindings = append(c.bindings, b)
	}
	return rows.Err()
}

func (c *capability) prepare(ctx context.Context, in input, out *report) ([]quickjs.Binding, []int, error) {
	draft := binding{
		Position: len(c.bindings), Draft: true, Enabled: true, EffectiveEnabled: true,
		script: quickjs.Binding{ScriptID: "draft", SDKVersion: in.SDKVersion, Source: in.Source, Config: in.Config},
	}
	if len(in.Position) == 0 {
		c.bindings = append(c.bindings, draft)
	} else {
		var pos *int
		if json.Unmarshal(in.Position, &pos) != nil || pos == nil || *pos < 0 || *pos >= len(c.bindings) {
			return nil, nil, errors.New("invalid binding position")
		}
		draft.Position = *pos
		draft.Enabled = c.bindings[*pos].Enabled
		c.bindings[*pos] = draft
	}
	var scripts []quickjs.Binding
	var positions []int
	for _, b := range c.bindings {
		if b.EffectiveEnabled {
			scripts = append(scripts, b.script)
			positions = append(positions, b.Position)
		}
	}
	if err := quickjs.Prepare(ctx, scripts); err != nil {
		return nil, nil, err
	}
	for i, s := range scripts {
		b := &c.bindings[positions[i]]
		b.Hooks = s.Program.Hooks
		if b.Draft {
			out.ConfigSchema = s.Program.ConfigSchema
		}
	}
	out.Bindings = c.bindings
	return scripts, positions, nil
}
