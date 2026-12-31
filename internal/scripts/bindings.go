package scripts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"fmt"

	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

func (x *mutation) checkBindings(ctx context.Context, s service) error {
	if len(x.list) == 0 {
		return nil
	}
	ids := make([]string, len(x.list))
	for i, b := range x.list {
		if !consolehttp.ValidID(b.ID) || b.Enabled == nil || len(b.Config) == 0 || b.Config[0] != '{' {
			return fmt.Errorf("%w: bindings[%d]", invalid, i)
		}
		ids[i] = b.ID
	}
	selected := `SELECT cast(jsonb_array_elements_text($1::jsonb) as uuid)`
	if s.sqlite {
		selected = `SELECT value FROM json_each($1)`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT s.id,s.active_version,v.sdk_version,v.source FROM transform_scripts s JOIN transform_script_versions v ON v.script_id=s.id AND v.version=s.active_version WHERE s.id IN (`+selected+`)`, encode(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	compiled := map[string]quickjs.Binding{}
	for rows.Next() {
		var b quickjs.Binding
		if err = rows.Scan(&b.ScriptID, &b.Version, &b.SDKVersion, &b.Source); err != nil {
			return err
		}
		compiled[b.ScriptID] = b
	}
	if err = rows.Err(); err != nil {
		return err
	}
	x.checked = map[string]int{}
	for i, item := range x.list {
		b, ok := compiled[item.ID]
		if !ok {
			// A disabled script can only keep an existing slot. Check it against
			// the transactional binding list after verifying the capability ETag.
			continue
		}
		if b.Program == nil {
			b.Program, err = quickjs.Compile(ctx, b.SDKVersion, b.Source)
			if err != nil {
				return fmt.Errorf("%w: bindings[%d]: %w", invalid, i, err)
			}
			compiled[item.ID] = b
			x.checked[item.ID] = b.Version
		}
		if err = b.Program.ValidateConfig(item.Config); err != nil {
			return fmt.Errorf("%w: bindings[%d].config: %w", invalid, i, err)
		}
	}
	return nil
}

func (b binding) unchanged(old binding) bool {
	if b.ID != old.ID || *b.Enabled != *old.Enabled {
		return false
	}
	left, right := jsontext.Value(b.Config).Clone(), jsontext.Value(old.Config).Clone()
	order := jsontext.ReorderRawObjects(true)
	return left.Format(order) == nil && right.Format(order) == nil && bytes.Equal(left, right)
}

func (x *mutation) replace(ctx context.Context, tx *sql.Tx, sqlite bool, now string, a *audit.Entry) (string, error) {
	op, stamp, err := capability(ctx, tx, x.id)
	if err != nil {
		return "", err
	}
	if stamp != x.expected {
		return "", conflict
	}
	if len(x.list) > 0 && !urp.Supported(op, op) {
		return "", fmt.Errorf("%w: unsupported operation %s", invalid, op)
	}
	before, err := readBindings(ctx, tx, x.id)
	if err != nil {
		return "", err
	}
	for i, b := range x.list {
		if x.checked[b.ID] != 0 {
			continue
		}
		if i >= len(before) || !b.unchanged(before[i]) {
			return "", fmt.Errorf("%w: bindings[%d] needs an active version", invalid, i)
		}
		x.list[i] = before[i]
	}
	a.Action = "replace"
	a.ObjectType = "capability_scripts"
	a.Before = encode(object{"bindings": before})
	a.After = encode(object{"bindings": x.list})
	const touch = `UPDATE transform_scripts SET updated_at=$1 WHERE id IN (SELECT script_id FROM capability_scripts WHERE capability_id=$2)`
	if _, err = tx.ExecContext(ctx, touch, now, x.id); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM capability_scripts WHERE capability_id=$1`, x.id); err != nil {
		return "", err
	}
	for i, b := range x.list {
		if _, err = tx.ExecContext(ctx, `INSERT INTO capability_scripts(capability_id,position,script_id,enabled,config) VALUES($1,$2,$3,$4,$5)`, x.id, i, b.ID, *b.Enabled, string(b.Config)); err != nil {
			return "", err
		}
	}
	rows, err := tx.QueryContext(ctx, touch+` RETURNING id,coalesce(active_version,0)`, now, x.id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err = rows.Scan(&id, &n); err != nil {
			return "", err
		}
		if x.checked[id] != n {
			return "", conflict
		}
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	clock := "now()"
	if sqlite {
		clock = "ag_now()"
	}
	var updated timestamp
	err = tx.QueryRowContext(ctx, `UPDATE channel_capabilities SET updated_at=`+clock+` WHERE id=$1 RETURNING updated_at`, x.id).Scan(&updated)
	return string(updated), err
}
