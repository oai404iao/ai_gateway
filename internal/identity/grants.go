package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

func unique(ids []string) bool {
	if ids == nil {
		return false
	}
	seen := map[string]bool{}
	for _, s := range ids {
		if !consolehttp.ValidID(s) || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}

func encoded(v any) string { b, _ := json.Marshal(v); return string(b) }

func validName(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0) && utf8.RuneCountInString(s) <= 100
}

func (x *mutation) group(id, action string, b []byte) error {
	if action == "delete" {
		if err := x.require(conflict, `SELECT 1 FROM user_groups WHERE id=$1 AND system_role IS NULL`, id); err != nil {
			return err
		}
		if e := x.run(`UPDATE users SET user_group_id=CASE role WHEN 'admin' THEN '`+defaultAdmin+`' ELSE '`+defaultUser+`' END`+x.groupCast()+`,updated_at=`+x.now+` WHERE user_group_id=$1 AND NOT is_system AND deleted_at IS NULL`, id); e != nil {
			return e
		}
		if e := x.run(`UPDATE registration_invitation_codes SET enabled=false,updated_at=`+x.now+` WHERE user_group_id=$1 AND enabled`, id); e != nil {
			return e
		}
		if e := x.run(`DELETE FROM user_group_quota_visibility WHERE user_group_id=$1`, id); e != nil {
			return e
		}
		return x.run(`UPDATE user_groups SET deleted_at=`+x.now+`,deleted_by=$1,updated_at=`+x.now+` WHERE id=$2`, x.actor, id)
	}
	var in struct {
		Name        string          `json:"name"`
		Description *string         `json:"description"`
		Policy      json.RawMessage `json:"default_api_key_policy_id"`
		Visible     []string        `json:"visible_codex_quota_group_ids"`
	}
	var policy *string
	if !consolehttp.Decode(b, &in) || !validName(in.Name) || in.Description != nil && (len(*in.Description) > 500 || strings.ContainsRune(*in.Description, 0)) || json.Unmarshal(in.Policy, &policy) != nil || !unique(in.Visible) {
		return invalid
	}
	if policy != nil {
		if !consolehttp.ValidID(*policy) {
			return invalid
		}
		if err := x.require(invalid, `SELECT 1 FROM api_key_policies WHERE id=$1 AND (enabled OR EXISTS(SELECT 1 FROM user_groups WHERE id=$2 AND default_api_key_policy_id=$1))`, *policy, id); err != nil {
			return err
		}
	}
	q := `INSERT INTO user_groups(name,description,default_api_key_policy_id,id) VALUES($1,$2,$3,$4)`
	if action == "update" {
		q = `UPDATE user_groups SET name=$1,description=$2,default_api_key_policy_id=$3,updated_at=` + x.now + ` WHERE id=$4`
	}
	if e := x.run(q, in.Name, in.Description, policy, id); e != nil {
		return e
	}
	if e := x.run(`DELETE FROM user_group_quota_visibility WHERE user_group_id=$1`, id); e != nil {
		return e
	}
	for _, g := range in.Visible {
		if err := x.require(invalid, `SELECT 1 FROM routing_groups WHERE id=$1 AND deleted_at IS NULL`, g); err != nil {
			return err
		}
		if e := x.run(`INSERT INTO user_group_quota_visibility(user_group_id,channel_group_id) VALUES($1,$2)`, id, g); e != nil {
			return e
		}
	}
	return nil
}

func (x *mutation) groupCast() string {
	if x.sqlite {
		return ""
	}
	return "::uuid"
}

type targets struct {
	Name     string   `json:"name"`
	Groups   []string `json:"allowed_group_ids"`
	Channels []string `json:"allowed_channel_ids"`
}

func (t targets) valid() bool {
	return validName(t.Name) && unique(t.Groups) && unique(t.Channels) && len(t.Groups)+len(t.Channels) > 0
}

func (input targets) check(ctx context.Context, tx *sql.Tx, sqlite bool) error {
	ids := `SELECT value::uuid FROM jsonb_array_elements_text($1::jsonb)`
	if sqlite {
		ids = `SELECT value FROM json_each($1)`
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM routing_groups WHERE deleted_at IS NULL AND id IN (`+ids+`)`, encoded(input.Groups)).Scan(&n); err != nil {
		return err
	}
	if n != len(input.Groups) {
		return invalid
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM upstream_channels c JOIN routing_groups g ON c.group_id=g.id WHERE c.deleted_at IS NULL AND g.deleted_at IS NULL AND c.id IN (`+ids+`)`, encoded(input.Channels)).Scan(&n); err != nil {
		return err
	}
	if n != len(input.Channels) {
		return invalid
	}
	return nil
}

func (x *mutation) grants(id string, t targets) error {
	table, col := "api_key_channel_grants", "api_key_id"
	if x.kind == "api_key_policy" {
		table, col = "api_key_policy_channel_grants", "policy_id"
	}
	if e := x.run(`DELETE FROM `+table+` WHERE `+col+`=$1`, id); e != nil {
		return e
	}
	for _, ch := range t.Channels {
		if e := x.run(`INSERT INTO `+table+` (`+col+`,channel_id) VALUES($1,$2)`, id, ch); e != nil {
			return e
		}
	}
	return nil
}

func (x *mutation) array(mark string) string {
	if x.sqlite {
		return mark
	}
	return `ARRAY(SELECT value::uuid FROM jsonb_array_elements_text(` + mark + `::jsonb))`
}

func (x *mutation) policy(id, action string, b []byte) error {
	var in struct {
		targets
		Enabled *bool `json:"enabled"`
	}
	if !consolehttp.Decode(b, &in) || in.Enabled == nil || !in.targets.valid() {
		return invalid
	}
	if err := in.targets.check(x.ctx, x.tx, x.sqlite); err != nil {
		return err
	}
	g, c := x.array("$2"), x.array("$3")
	q := `INSERT INTO api_key_policies(name,allowed_group_ids,allowed_channel_ids,enabled,id) VALUES($1,` + g + `,` + c + `,$4,$5)`
	if action == "update" {
		q = `UPDATE api_key_policies SET name=$1,allowed_group_ids=` + g + `,allowed_channel_ids=` + c + `,enabled=$4,updated_at=` + x.now + ` WHERE id=$5`
	}
	if e := x.run(q, in.Name, encoded(in.Groups), encoded(in.Channels), *in.Enabled, id); e != nil {
		return e
	}
	return x.grants(id, in.targets)
}
