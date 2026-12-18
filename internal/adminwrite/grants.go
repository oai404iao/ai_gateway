package adminwrite

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

func unique(ids []string) bool {
	if ids == nil {
		return false
	}
	seen := map[string]bool{}
	for _, s := range ids {
		if !validID(s) || seen[s] {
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
		if !x.exists(`SELECT 1 FROM user_groups WHERE id=$1 AND system_role IS NULL`, id) {
			return conflict
		}
		if e := x.run(`UPDATE users SET user_group_id=CASE role WHEN 'admin' THEN '`+defaultAdmin+`' ELSE '`+defaultUser+`' END`+x.groupCast()+`,updated_at=`+x.now+` WHERE user_group_id=$1 AND NOT is_system AND deleted_at IS NULL`, id); e != nil {
			return e
		}
		if e := x.run(`UPDATE registration_invitation_codes SET enabled=false,updated_at=`+x.now+` WHERE user_group_id=$1 AND enabled`, id); e != nil {
			return e
		}
		if e := x.run(`DELETE FROM user_group_codex_quota_visibility WHERE user_group_id=$1`, id); e != nil {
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
	if !decode(b, &in) || !validName(in.Name) || in.Description != nil && (len(*in.Description) > 500 || strings.ContainsRune(*in.Description, 0)) || json.Unmarshal(in.Policy, &policy) != nil || !unique(in.Visible) {
		return invalid
	}
	if !x.validPolicy(policy) && !x.exists(`SELECT 1 FROM user_groups WHERE id=$1 AND default_api_key_policy_id=$2`, id, policy) {
		return invalid
	}
	q := `INSERT INTO user_groups(name,description,default_api_key_policy_id,id) VALUES($1,$2,$3,$4)`
	if action == "update" {
		q = `UPDATE user_groups SET name=$1,description=$2,default_api_key_policy_id=$3,updated_at=` + x.now + ` WHERE id=$4`
	}
	if e := x.run(q, in.Name, in.Description, policy, id); e != nil {
		return e
	}
	if e := x.run(`DELETE FROM user_group_codex_quota_visibility WHERE user_group_id=$1`, id); e != nil {
		return e
	}
	for _, g := range in.Visible {
		if !x.exists(`SELECT 1 FROM routing_groups WHERE id=$1 AND deleted_at IS NULL`, g) {
			return invalid
		}
		if e := x.run(`INSERT INTO user_group_codex_quota_visibility(user_group_id,channel_group_id) VALUES($1,$2)`, id, g); e != nil {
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

func (x *mutation) validate(t targets) bool {
	if !validName(t.Name) || !unique(t.Groups) || !unique(t.Channels) || len(t.Groups)+len(t.Channels) == 0 {
		return false
	}
	for _, g := range t.Groups {
		if !x.exists(`SELECT 1 FROM routing_groups WHERE id=$1 AND deleted_at IS NULL`, g) {
			return false
		}
	}
	for _, ch := range t.Channels {
		if !x.exists(`SELECT 1 FROM upstream_channels c JOIN routing_groups g ON g.id=c.group_id WHERE c.id=$1 AND c.deleted_at IS NULL AND g.deleted_at IS NULL`, ch) {
			return false
		}
	}
	return true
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
	if !decode(b, &in) || in.Enabled == nil || !x.validate(in.targets) {
		return invalid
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

func (x *mutation) eraseKeys(column, id string) error {
	return x.run(`UPDATE api_keys SET status='revoked',secret_value='deleted-api-key-' || CAST(id AS TEXT),deleted_at=`+x.now+`,deleted_by=$1,updated_at=`+x.now+` WHERE `+column+`=$2 AND NOT is_system AND deleted_at IS NULL`, x.actor, id)
}

func (x *mutation) key(id, action string, b []byte) error {
	if action == "delete" {
		return x.eraseKeys("id", id)
	}
	var in struct {
		targets
		Status      string     `json:"status"`
		Permissions []string   `json:"permissions"`
		Expiry      *time.Time `json:"expires_at"`
		RPM         *int32     `json:"requests_per_minute"`
		Concurrent  *int32     `json:"max_concurrent_requests"`
		Quota       *string    `json:"quota_limit_amount"`
	}
	if !decode(b, &in) || !x.validate(in.targets) || !slices.Contains([]string{"active", "disabled", "revoked", "expired"}, in.Status) || len(in.Permissions) == 0 || in.RPM != nil && *in.RPM < 1 || in.Concurrent != nil && *in.Concurrent < 1 {
		return invalid
	}
	for i, p := range in.Permissions {
		if p != "models.read" && p != "proxy" || slices.Contains(in.Permissions[:i], p) {
			return invalid
		}
	}
	if in.Status != "revoked" && !x.exists(`SELECT 1 FROM api_keys WHERE id=$1 AND status<>'revoked'`, id) {
		return conflict
	}
	var expires, quota any
	if in.Expiry != nil {
		expires = in.Expiry.UTC()
		if x.sqlite {
			expires = in.Expiry.UTC().Format(stamp)
		}
	}
	if in.Quota != nil {
		if strings.HasPrefix(*in.Quota, "-") {
			return invalid
		}
		v, e := adjust("0", adjustment{"set", *in.Quota})
		if e != nil {
			return e
		}
		quota = v
	}
	perm, limit := "ARRAY(SELECT jsonb_array_elements_text($4::jsonb))", "$9::text::numeric"
	if x.sqlite {
		perm, limit = "$4", "$9"
	}
	if e := x.run(`UPDATE api_keys SET name=$1,status=$2,expires_at=$3,permissions=`+perm+`,allowed_group_ids=`+x.array("$5")+`,allowed_channel_ids=`+x.array("$6")+`,requests_per_minute=$7,max_concurrent_requests=$8,quota_limit_amount=`+limit+`,updated_at=`+x.now+` WHERE id=$10`, in.Name, in.Status, expires, encoded(in.Permissions), encoded(in.Groups), encoded(in.Channels), in.RPM, in.Concurrent, quota, id); e != nil {
		return e
	}
	return x.grants(id, in.targets)
}
