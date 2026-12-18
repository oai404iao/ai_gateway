package credentials

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"time"
)

type object = map[string]any

func read(ctx context.Context, db *sql.DB, sqlite bool, userID, id string, limit int) (any, string, error) {
	opts := sql.TxOptions{ReadOnly: true}
	if !sqlite {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, &opts)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	own := userID != ""
	fields := `c.channel_id AS id,c.plan_type,c.primary_used_percent,c.primary_window_seconds,c.primary_reset_at,
 c.secondary_used_percent,c.secondary_window_seconds,c.secondary_reset_at,c.quota_checked_at,`
	bindings := ` FROM upstream_channels ch WHERE ch.credential_id=c.channel_id AND ch.deleted_at IS NULL`
	order := ` ORDER BY c.label,c.channel_id`
	where := ` WHERE c.deleted_at IS NULL AND c.plugin_id='codex'`
	var args []any
	if own {
		fields += `CAST(c.channel_id AS text) AS name,`
		bindings = ` FROM upstream_channels ch JOIN user_group_codex_quota_visibility v ON v.channel_group_id=ch.group_id
 JOIN users u ON u.user_group_id=v.user_group_id WHERE u.id=$1 AND u.status='active' AND u.deleted_at IS NULL
 AND ch.credential_id=c.channel_id AND ch.deleted_at IS NULL`
		where += ` AND EXISTS(SELECT 1` + bindings + `)`
		order = ` ORDER BY c.channel_id`
		args = append(args, userID)
	} else {
		fields += `c.label,c.email,c.account_id,c.user_id,c.is_fedramp,c.access_token_expires_at,c.last_refreshed_at,
 c.quota_threshold_percent,c.runtime_status,c.quota_allowed,c.quota_limit_reached,c.quota_reset_credits_available,
 c.last_error_code,CASE WHEN c.last_error_summary IS NOT NULL THEN '[redacted]' END AS last_error_summary,
 c.proxy_id,c.enabled,c.available_models,c.created_at,c.updated_at,`
	}
	if id != "" {
		if own {
			where += ` AND c.channel_id=$2`
		} else {
			where += ` AND c.channel_id=$1`
		}
		args = append(args, id)
	}
	aggregate := `COALESCE(json_agg(ch.id ORDER BY ch.id),'[]')`
	if sqlite {
		aggregate = `json_group_array(ch.id ORDER BY ch.id)`
	}
	if !sqlite && limit == 0 {
		for _, kind := range []string{"primary", "secondary"} {
			fields += `(SELECT ` + pgWindowCost + ` FROM codex_quota_window_periods p WHERE p.credential_id=c.channel_id AND p.ended_at IS NULL AND p.window_kind='` + kind + `') AS ` + kind + `_window_cost_amount,`
		}
	}
	q := `SELECT ` + fields + `(SELECT ` + aggregate + bindings + `) AS channel_ids FROM codex_oauth_credentials c` + where + order
	views, err := query(ctx, tx, q, args...)
	if err != nil {
		return nil, "", err
	}
	if id != "" && len(views) == 0 {
		return nil, "", sql.ErrNoRows
	}
	if limit != 0 {
		periods, err := windows(ctx, tx, sqlite, id, limit)
		if err != nil {
			return nil, "", err
		}
		body := object{"credential_id": id, "periods": periods}
		if own {
			for _, k := range []string{"name", "channel_ids", "plan_type"} {
				body[k] = views[0][k]
			}
			for _, p := range periods {
				delete(p, "id")
				delete(p, "credential_id")
			}
		}
		return body, "", nil
	}
	if sqlite {
		for _, v := range views {
			v["primary_window_cost_amount"] = nil
			v["secondary_window_cost_amount"] = nil
			periods, err := windows(ctx, tx, sqlite, v["id"].(string), 0)
			if err != nil {
				return nil, "", err
			}
			for _, p := range periods {
				v[p["window_kind"].(string)+"_window_cost_amount"] = p["cost_amount"]
			}
		}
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
				v = x.UTC().Format("2006-01-02T15:04:05.000000Z")
			}
			switch name {
			case "channel_ids", "available_models":
				var list []string
				if err = json.Unmarshal([]byte(v.(string)), &list); err != nil {
					return nil, err
				}
				v = list
			case "enabled", "quota_allowed", "quota_limit_reached", "is_fedramp":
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

const pgWindowCost = `(SELECT CAST(COALESCE(sum(f.cost_amount),0) AS text)
 FROM request_metering_facts f WHERE f.upstream_credential_id=p.credential_id AND f.cost_amount IS NOT NULL
 AND f.started_at>=p.started_at AND f.started_at<COALESCE(p.ended_at,LEAST(now(),p.scheduled_reset_at)))`

func windows(ctx context.Context, tx *sql.Tx, sqlite bool, id string, limit int) ([]object, error) {
	const fields = `id,credential_id,window_kind,window_seconds,started_at,scheduled_reset_at,ended_at,reset_reason,
 initial_used_percent,last_used_percent,first_observed_at,last_observed_at`
	q := `SELECT ` + fields + ` FROM codex_quota_window_periods WHERE credential_id=$1 AND ended_at IS NULL`
	args := []any{id}
	if limit != 0 {
		project := fields
		if !sqlite {
			project += `,` + pgWindowCost + ` AS cost_amount`
		}
		q = `WITH ranked AS (SELECT ` + fields + `,ROW_NUMBER() OVER(PARTITION BY window_kind ORDER BY started_at DESC,id DESC) AS pos
 FROM codex_quota_window_periods WHERE credential_id=$1 AND (reset_reason IS DISTINCT FROM 'openai_official' OR initial_used_percent<>0 OR last_used_percent<>0))
 SELECT ` + project + ` FROM ranked p WHERE pos<=$2 ORDER BY window_kind,started_at DESC,id DESC`
		args = append(args, limit)
	}
	periods, err := query(ctx, tx, q, args...)
	if err != nil {
		return nil, err
	}
	if !sqlite {
		return periods, nil
	}
	for _, p := range periods {
		end := p["ended_at"]
		open := end == nil
		if open {
			end = p["scheduled_reset_at"]
		}
		cost, err := sqliteCost(ctx, tx, id, p["started_at"].(string), end.(string), open)
		if err != nil {
			return nil, err
		}
		p["cost_amount"] = cost
	}
	return periods, nil
}

func sqliteCost(ctx context.Context, tx *sql.Tx, id, start, end string, open bool) (string, error) {
	const bounds = ` FROM request_metering_facts WHERE upstream_credential_id=$1 AND cost_amount IS NOT NULL AND started_at>=$2 AND started_at<$3`
	q := `SELECT cost_amount` + bounds
	if open {
		q += ` AND started_at<ag_now()`
	}
	rows, err := tx.QueryContext(ctx, q, id, start, end)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var total, amount big.Rat
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return "", err
		}
		if _, ok := amount.SetString(text); !ok {
			return "", errors.New("invalid stored cost")
		}
		total.Add(&total, &amount)
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	if total.Sign() == 0 {
		return "0", nil
	}
	return total.FloatString(8), nil
}
