package report

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

//go:embed status_postgres.sql
var pgStatus string

//go:embed status_sqlite.sql
var sqliteStatus string

const statusCapabilities = `WITH capability_status AS (
 SELECT channel_id,operation,available_models,
 CASE operation WHEN 'chat_completion' THEN 'open_ai_chat_completions' WHEN 'images_generation' THEN 'open_ai_images' WHEN 'images_edit' THEN 'open_ai_images' WHEN 'anthropic_messages' THEN 'anthropic_messages' WHEN 'gemini_generate_content' THEN 'gemini_generate_content' ELSE 'open_ai_responses' END AS api_format
 FROM channel_capabilities WHERE deleted_at IS NULL AND status_statistics_enabled
)`

func empty(format, model string) object {
	return object{"api_format": format, "model": model, "request_count": 0, "success_rate": nil, "p90_ttft_ms": nil, "p50_tps": nil, "history": []object{}}
}

func sorted(v map[string]object) []object {
	out := []object{}
	for _, k := range slices.Sorted(maps.Keys(v)) {
		out = append(out, v[k])
	}
	return out
}

func (s service) status(q query) (any, error) {
	window := q.Get("window")
	if !q.Has("window") {
		window = "24h"
	}
	count, seconds := 48, 1800
	switch window {
	case "24h":
	case "3d":
		count, seconds = 36, 7200
	case "7d":
		count, seconds = 42, 14400
	default:
		return nil, validation
	}
	end := time.Now().UTC()
	step := time.Duration(seconds) * time.Second
	start := end.Truncate(step).Add(-time.Duration(count-1) * step)
	available := "CAST(array_to_json(c.available_models) AS TEXT)"
	if s.sqlite {
		available = "c.available_models"
	}
	tracked, err := s.db.QueryContext(q.Context(), statusCapabilities+` SELECT CAST(g.id AS TEXT),g.name,g.enabled,c.api_format AS format,`+available+` FROM routing_groups g JOIN upstream_channels u ON u.group_id=g.id AND u.deleted_at IS NULL JOIN capability_status c ON c.channel_id=u.id WHERE g.deleted_at IS NULL ORDER BY g.name,g.id,format`)
	if err != nil {
		return nil, err
	}
	defer tracked.Close()
	overall := map[string]object{}
	groups := []object{}
	models := map[string]map[string]object{}
	for tracked.Next() {
		var id, name, format string
		var enabled bool
		var text sql.NullString
		if err = tracked.Scan(&id, &name, &enabled, &format, &text); err != nil {
			return nil, err
		}
		key := id + format
		if models[key] == nil {
			groups = append(groups, object{"id": id, "api_format": format, "name": name, "enabled": enabled})
			models[key] = map[string]object{}
		}
		var list []string
		if text.Valid {
			if err = json.Unmarshal([]byte(text.String), &list); err != nil {
				return nil, err
			}
		}
		for _, m := range list {
			overall[format+m] = empty(format, m)
			models[key][m] = empty(format, m)
		}
	}
	if err = tracked.Err(); err != nil {
		return nil, err
	}
	stmt := pgStatus + " ORDER BY bucket_started_at"
	if s.sqlite {
		stmt = sqliteStatus + " ORDER BY c.bucket"
	}
	rows, err := s.db.QueryContext(q.Context(), statusCapabilities+", "+stmt, stamp(start), stamp(end), seconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id sql.NullString
		var format, model string
		var n, denom, success int64
		var ttft, tps *float64
		var bucket *time.Time
		var sec int64
		var scope int
		if s.sqlite {
			err = rows.Scan(&scope, &id, &format, &model, &sec, &n, &denom, &success, &ttft, &tps)
			if scope == 2 {
				t := time.Unix(sec, 0).UTC()
				bucket = &t
			}
		} else {
			err = rows.Scan(&id, &format, &model, &bucket, &n, &denom, &success, &ttft, &tps)
		}
		if err != nil {
			return nil, err
		}
		result := object{"request_count": n, "success_rate": rate(success, denom), "p90_ttft_ms": ttft, "p50_tps": tps}
		if !id.Valid {
			result["api_format"] = format
			result["model"] = model
			overall[format+model] = result
			continue
		}
		group := models[id.String+format]
		if group == nil {
			continue
		}
		if group[model] == nil {
			group[model] = empty(format, model)
		}
		v := group[model]
		if bucket == nil {
			maps.Copy(v, result)
		} else {
			result["started_at"] = bucket
			v["history"] = append(v["history"].([]object), result)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, group := range groups {
		group["models"] = sorted(models[group["id"].(string)+group["api_format"].(string)])
	}
	for _, v := range overall {
		delete(v, "history")
	}
	return object{"window": window, "started_at": start, "ended_at": end, "bucket_seconds": seconds, "groups": groups, "models": sorted(overall)}, nil
}
