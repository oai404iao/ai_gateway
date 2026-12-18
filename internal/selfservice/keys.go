package selfservice

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type keyInput struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Groups     []string   `json:"allowed_group_ids"`
	Channels   []string   `json:"allowed_channel_ids"`
	Expiry     *time.Time `json:"expires_at"`
	RPM        *int32     `json:"requests_per_minute"`
	Concurrent *int32     `json:"max_concurrent_requests"`
	Quota      *string    `json:"quota_limit_amount"`
}

var amount = regexp.MustCompile(`^[0-9]{1,16}(\.[0-9]{1,8})?$`)

func normalize(ids []string) bool {
	if ids == nil {
		return false
	}
	seen := map[string]bool{}
	for i, id := range ids {
		v, err := uuid.Parse(id)
		if err != nil || seen[v.String()] {
			return false
		}
		ids[i] = v.String()
		seen[ids[i]] = true
	}
	return true
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		if !slices.Contains(b, id) {
			return false
		}
	}
	return true
}
func (k *keyInput) valid() bool {
	if strings.TrimSpace(k.Name) == "" || len([]rune(k.Name)) > 100 || !normalize(k.Groups) || !normalize(k.Channels) || k.RPM != nil && *k.RPM <= 0 || k.Concurrent != nil && *k.Concurrent <= 0 {
		return false
	}
	if k.Quota != nil {
		if !amount.MatchString(*k.Quota) {
			return false
		}
		v := *k.Quota
		if strings.Contains(v, ".") {
			v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
		}
		v = strings.TrimLeft(v, "0")
		if v == "" || v[0] == '.' {
			v = "0" + v
		}
		k.Quota = &v
	}
	return true
}

func (s *service) key(ctx context.Context, tx *sql.Tx, owner, id string, includeDeleted bool) (keyInput, string, error) {
	var k keyInput
	var groups, channels, updated string
	var expiry sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT name,status,`+s.array("allowed_group_ids")+`,`+s.array("allowed_channel_ids")+`,expires_at,requests_per_minute,max_concurrent_requests,CAST(quota_limit_amount AS TEXT),updated_at FROM api_keys WHERE user_id=$1 AND id=$2 AND NOT is_system AND (deleted_at IS NULL OR $3)`, owner, id, includeDeleted).Scan(&k.Name, &k.Status, &groups, &channels, &expiry, &k.RPM, &k.Concurrent, &k.Quota, &updated)
	if err != nil {
		return k, "", err
	}
	if err = json.Unmarshal([]byte(groups), &k.Groups); err != nil {
		return k, "", err
	}
	if err = json.Unmarshal([]byte(channels), &k.Channels); err != nil {
		return k, "", err
	}
	if expiry.Valid {
		t, e := time.Parse(time.RFC3339Nano, expiry.String)
		if e != nil {
			return k, "", e
		}
		k.Expiry = &t
	}
	return k, updated, nil
}

func (s *service) ids(arg string) string {
	if s.sqlite {
		return arg
	}
	return `ARRAY(SELECT jsonb_array_elements_text(` + arg + `::jsonb)::uuid)`
}
func text(v any) string { b, _ := json.Marshal(v); return string(b) }
func (s *service) keys(r *http.Request, p auth.Principal) (any, error) {
	id := r.PathValue("id")
	action := "self_create"
	var in keyInput
	var reason *string
	switch r.Method {
	case "DELETE":
		action = "self_delete"
	case "POST":
		if id != "" {
			action = "self_revoke"
			var input struct {
				Reason string `json:"reason"`
			}
			if err := decode(r, &input); err != nil {
				return nil, err
			}
			if strings.TrimSpace(input.Reason) == "" || len([]rune(input.Reason)) > 500 {
				return nil, invalid
			}
			reason = &input.Reason
		}
	case "PUT":
		action = "self_update"
	}
	if action == "self_create" || action == "self_update" {
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if !in.valid() {
			return nil, invalid
		}
		if action == "self_create" {
			if in.Status != "" {
				return nil, invalid
			}
			in.Status = "active"
		} else if in.Status != "active" && in.Status != "disabled" {
			return nil, invalid
		}
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var current keyInput
	before := "{}"
	correlation := uuid.NewString()
	result := obj{"correlation_id": correlation}
	if id == "" {
		id = uuid.NewString()
	} else {
		var updated string
		current, updated, err = s.key(ctx, tx, p.UserID, id, false)
		if err != nil {
			return nil, err
		}
		before = text(current)
		if action != "self_revoke" {
			tag := r.Header.Get("If-Match")
			if len(tag) < 3 || tag[0] != '"' || !strings.HasSuffix(tag, `Z"`) {
				return nil, invalid
			}
			expected, e := time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
			if e != nil {
				return nil, invalid
			}
			actual, e := time.Parse(time.RFC3339Nano, updated)
			if e != nil {
				return nil, e
			}
			if !actual.Equal(expected) {
				return nil, conflict
			}
		}
	}
	result["id"] = id
	changed := action == "self_create" || action == "self_update" && (!same(in.Groups, current.Groups) || !same(in.Channels, current.Channels))
	if changed {
		if len(in.Groups)+len(in.Channels) == 0 {
			return nil, invalid
		}
		scope, err := s.scope(ctx, tx, p.UserID)
		if err != nil {
			return nil, err
		}
		if err = scope.allows(in.Groups, in.Channels); err != nil {
			return nil, err
		}
	}
	var expiry any
	if in.Expiry != nil {
		expiry = in.Expiry.UTC()
		if s.sqlite {
			expiry = in.Expiry.UTC().Format("2006-01-02T15:04:05.000000Z")
		}
	}
	var res sql.Result
	switch action {
	case "self_create":
		var key [32]byte
		rand.Read(key[:])
		secret := "sk-" + hex.EncodeToString(key[:])
		result["secret"] = secret
		permissions := `'{proxy,models.read}'`
		if s.sqlite {
			permissions = `'["proxy","models.read"]'`
		}
		res, err = tx.ExecContext(ctx, `INSERT INTO api_keys(id,user_id,name,secret_value,status,expires_at,permissions,allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests,quota_limit_amount) VALUES($1,$2,$3,$4,'active',$5,`+permissions+`,`+s.ids("$6")+`,`+s.ids("$7")+`,$8,$9,$10)`, id, p.UserID, in.Name, secret, expiry, text(in.Groups), text(in.Channels), in.RPM, in.Concurrent, in.Quota)
	case "self_update":
		res, err = tx.ExecContext(ctx, `UPDATE api_keys SET name=$1,status=$2,expires_at=$3,allowed_group_ids=`+s.ids("$4")+`,allowed_channel_ids=`+s.ids("$5")+`,requests_per_minute=$6,max_concurrent_requests=$7,quota_limit_amount=$8,updated_at=`+s.now+` WHERE id=$9 AND user_id=$10 AND NOT is_system AND deleted_at IS NULL AND status<>'revoked'`, in.Name, in.Status, expiry, text(in.Groups), text(in.Channels), in.RPM, in.Concurrent, in.Quota, id, p.UserID)
	case "self_revoke":
		res, err = tx.ExecContext(ctx, `UPDATE api_keys SET status='revoked',updated_at=`+s.now+` WHERE id=$1 AND user_id=$2 AND NOT is_system AND deleted_at IS NULL AND status<>'revoked'`, id, p.UserID)
	case "self_delete":
		res, err = tx.ExecContext(ctx, `UPDATE api_keys SET status='revoked',secret_value=$1,deleted_by=$2,deleted_at=`+s.now+`,updated_at=`+s.now+` WHERE id=$3 AND user_id=$2 AND NOT is_system AND deleted_at IS NULL`, "deleted-api-key-"+id, p.UserID, id)
	}
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, conflict
	}
	if changed {
		for _, ch := range current.Channels {
			if !slices.Contains(in.Channels, ch) {
				if _, err = tx.ExecContext(ctx, `DELETE FROM api_key_channel_grants WHERE api_key_id=$1 AND channel_id=$2`, id, ch); err != nil {
					return nil, err
				}
			}
		}
		for _, ch := range in.Channels {
			if !slices.Contains(current.Channels, ch) {
				if _, err = tx.ExecContext(ctx, `INSERT INTO api_key_channel_grants(api_key_id,channel_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, ch); err != nil {
					return nil, err
				}
			}
		}
	}
	after, _, err := s.key(ctx, tx, p.UserID, id, true)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id,reason) VALUES($1,$2,'user',$3,$4,'api_key',$5,$6,$7,$8,$9)`, uuid.NewString(), p.UserID, p.Role, action, id, before, text(after), correlation, reason)
	if err != nil {
		return nil, err
	}
	if err = routing.Validate(ctx, tx, s.sqlite); err != nil {
		return nil, problem{422, "routing_dependency_invalid"}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err = s.reload(publish); err != nil {
		return nil, errors.New("configuration reload failed after commit")
	}
	return result, nil
}
