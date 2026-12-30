package credentials

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/quota"
)

type object = map[string]any

func beginRead(ctx context.Context, db *sql.DB, sqlite bool) (*sql.Tx, error) {
	opts := sql.TxOptions{ReadOnly: true}
	if !sqlite {
		opts.Isolation = sql.LevelRepeatableRead
	}
	return db.BeginTx(ctx, &opts)
}

var errUnsupported = errors.New("unsupported operation")

func readQuota(ctx context.Context, db *sql.DB, sqlite bool, id string, limit int) (object, error) {
	tx, err := beginRead(ctx, db, sqlite)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var kind string
	if err = tx.QueryRowContext(ctx, `SELECT provider_kind FROM upstream_credentials WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&kind); err != nil {
		return nil, err
	}
	entry, _ := builtin.From(ctx).Lookup(kind)
	if _, ok := entry.Provider().(provider.QuotaReader); !ok {
		return nil, errUnsupported
	}
	if limit != 0 {
		periods, err := quota.History(ctx, tx, id, limit)
		if err != nil {
			return nil, err
		}
		if err = quota.AttachWindowCosts(ctx, tx, sqlite, id, periods, time.Now().UTC()); err != nil {
			return nil, err
		}
		return object{"periods": periods}, nil
	}
	out := object{"credential_id": id, "provider_kind": kind, "snapshot": nil, "fresh_until": nil, "last_error_code": nil}
	code, err := quota.LastError(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if code != "" {
		out["last_error_code"] = code
	}
	current, err := quota.Latest(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err = quota.AttachLimitCosts(ctx, tx, sqlite, id, current.Snapshot.Limits, time.Now().UTC()); err != nil {
		return nil, err
	}
	out["snapshot"], out["fresh_until"] = current.Snapshot, current.FreshUntil
	return out, nil
}

func read(ctx context.Context, db *sql.DB, sqlite bool, userID, id string, limit int) (any, string, error) {
	tx, err := beginRead(ctx, db, sqlite)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	own := userID != ""
	fields := `c.credential_id AS id,c.provider_kind,c.plan_type,`
	bindings := ` FROM upstream_channels ch WHERE ch.credential_id=c.credential_id AND ch.deleted_at IS NULL`
	order := ` ORDER BY c.label,c.credential_id`
	where := ` WHERE c.deleted_at IS NULL AND u.deleted_at IS NULL`
	var args []any
	if own {
		fields += `CAST(c.credential_id AS text) AS name,`
		bindings = ` FROM upstream_channels ch JOIN user_group_quota_visibility v ON v.channel_group_id=ch.group_id
 JOIN users u ON u.user_group_id=v.user_group_id WHERE u.id=$1 AND u.status='active' AND u.deleted_at IS NULL
 AND ch.credential_id=c.credential_id AND ch.deleted_at IS NULL`
		where += ` AND EXISTS(SELECT 1` + bindings + `)`
		order = ` ORDER BY c.credential_id`
		args = append(args, userID)
	} else {
		fields += `c.label,c.email,c.account_id,c.user_id,c.is_fedramp,c.access_token_expires_at,c.last_refreshed_at,
 u.quota_threshold_percent,u.session_identity_mapping_enabled,c.reauth_required,c.refresh_state,
 c.last_error_code,CASE WHEN c.last_error_summary IS NOT NULL THEN '[redacted]' END AS last_error_summary,
 u.proxy_id,u.transport_kind,u.enabled,c.available_models,c.created_at,c.updated_at,`
	}
	if id != "" {
		where += ` AND c.credential_id=$` + strconv.Itoa(len(args)+1)
		args = append(args, id)
	}
	aggregate := `COALESCE(json_agg(ch.id ORDER BY ch.id),'[]')`
	if sqlite {
		aggregate = `json_group_array(ch.id ORDER BY ch.id)`
	}
	q := `SELECT ` + fields + `(SELECT ` + aggregate + bindings + `) AS channel_ids FROM oauth_credentials c JOIN upstream_credentials u ON u.id=c.credential_id` + where + order
	views, err := query(ctx, tx, q, args...)
	if err != nil {
		return nil, "", err
	}
	if own {
		reg := builtin.From(ctx)
		views = slices.DeleteFunc(views, func(v object) bool {
			p, _ := reg.Lookup(v["provider_kind"].(string))
			delete(v, "provider_kind")
			_, ok := p.Provider().(provider.QuotaReader)
			return !ok
		})
	}
	if id != "" && len(views) == 0 {
		return nil, "", sql.ErrNoRows
	}
	if limit != 0 {
		periods, err := quota.History(ctx, tx, id, limit)
		if err != nil {
			return nil, "", err
		}
		if err = quota.AttachWindowCosts(ctx, tx, sqlite, id, periods, time.Now().UTC()); err != nil {
			return nil, "", err
		}
		v := views[0]
		return object{"credential_id": id, "periods": periods, "name": v["name"], "channel_ids": v["channel_ids"], "plan_type": v["plan_type"]}, "", nil
	}
	now := time.Now()
	for _, v := range views {
		if own {
			v["observed_at"], v["fresh_until"], v["limits"] = nil, nil, []provider.Limit{}
			current, err := quota.Latest(ctx, tx, v["id"].(string))
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, "", err
			}
			if err = quota.AttachLimitCosts(ctx, tx, sqlite, v["id"].(string), current.Snapshot.Limits, now.UTC()); err != nil {
				return nil, "", err
			}
			v["observed_at"], v["fresh_until"] = current.Snapshot.ObservedAt, current.FreshUntil
			if current.Snapshot.Limits != nil {
				v["limits"] = current.Snapshot.Limits
			}
			continue
		}
		var expiry *time.Time
		if text, ok := v["access_token_expires_at"].(string); ok {
			t, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				return nil, "", err
			}
			expiry = &t
		}
		v["auth_status"] = quota.AuthStatus(v["reauth_required"].(bool), v["refresh_state"].(string), expiry, now)
		delete(v, "reauth_required")
		delete(v, "refresh_state")
	}
	if id == "" {
		return views, "", nil
	}
	return views[0], views[0]["updated_at"].(string), nil
}

func query(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]object, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]any, len(names))
	dest := make([]any, len(names))
	for i := range dest {
		dest[i] = &values[i]
	}
	out := []object{}
	for rows.Next() {
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		record := object{}
		for i, name := range names {
			v := values[i]
			switch x := v.(type) {
			case []byte:
				v = string(x)
			case time.Time:
				v = x.UTC().Format(consolehttp.Micros)
			}
			switch name {
			case "channel_ids", "available_models":
				var list []string
				if err = json.Unmarshal([]byte(v.(string)), &list); err != nil {
					return nil, err
				}
				v = list
			case "enabled", "reauth_required", "is_fedramp", "session_identity_mapping_enabled":
				if n, ok := v.(int64); ok {
					v = n != 0
				}
			}
			record[name] = v
		}
		out = append(out, record)
	}
	return out, rows.Err()
}
