package report

import (
	"database/sql"
	"errors"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
)

type metric struct {
	requests, priced, success, terminal, input, cached, write, output int64
	cost                                                              big.Rat
}
type totals map[string]*metric

func (a totals) get(key string) *metric {
	if a[key] == nil {
		a[key] = new(metric)
	}
	return a[key]
}

func (m *metric) tokens() int64 { return m.input + min(m.output, math.MaxInt64-m.input) }

func (m *metric) base() object {
	return object{"request_count": m.requests, "total_tokens": m.tokens(), "cost_amount": m.cost.FloatString(8)}
}

func (m *metric) detail() object {
	v := m.base()
	v["input_tokens"] = m.input
	v["cached_input_tokens"] = m.cached
	v["cache_write_tokens"] = m.write
	v["output_tokens"] = m.output
	return v
}

func rate(a, b int64) any {
	if b == 0 {
		return nil
	}
	return float64(a) / float64(b)
}

func (a totals) list(channel, detail bool) []object {
	out := []object{}
	for _, key := range slices.Sorted(maps.Keys(a)) {
		m := a[key]
		var v object
		if detail {
			v = m.detail()
			v["success_rate"] = rate(m.success, m.terminal)
		} else {
			v = m.base()
		}
		x, y, _ := strings.Cut(key, "\x00")
		if channel {
			v["id"] = x
			v["name"] = y
		} else {
			v["api_format"] = x
			v["model"] = y
		}
		out = append(out, v)
	}
	return out
}

func parseTime(v any) (time.Time, error) {
	switch t := v.(type) {
	case time.Time:
		return t.UTC(), nil
	case string:
		return time.Parse(time.RFC3339Nano, t)
	}
	return time.Time{}, errors.New("invalid timestamp")
}

func (s service) cost(q query) (any, error) {
	summary := strings.HasSuffix(q.URL.Path, "/summary")
	if summary && (!q.Has("started_before") || !q.Has("started_after")) {
		return nil, invalid
	}
	end, err := q.date("started_before", time.Now().UTC())
	if err != nil {
		return nil, err
	}
	start, err := q.date("started_after", end.AddDate(0, 0, -7))
	if err != nil {
		return nil, err
	}
	gran := q.Get("granularity")
	if !q.Has("granularity") {
		gran = "day"
	}
	step := 24 * time.Hour
	days := 366
	if gran == "hour" {
		step = time.Hour
		days = 31
	} else if gran != "day" {
		return nil, validation
	}
	if !end.After(start) || end.Sub(start) > time.Duration(days)*24*time.Hour {
		return nil, validation
	}
	st := statement{text: `SELECT f.started_at,CAST(f.api_format AS TEXT),f.client_model,f.outcome,COALESCE(f.usage_state='final',false),COALESCE(f.input_tokens,0),COALESCE(f.cached_input_tokens,0),COALESCE(f.cache_write_tokens,0),COALESCE(f.output_tokens,0),CAST(f.cost_amount AS TEXT),CAST(COALESCE(d.canonical_channel_id,d.id) AS TEXT),COALESCE(c.name,d.label) FROM request_metering_facts f LEFT JOIN channel_identity_registry d ON d.id=f.channel_id LEFT JOIN upstream_channels c ON c.id=d.canonical_channel_id WHERE f.started_at>=$1 AND f.started_at<$2`, args: []any{stamp(start), stamp(end)}}
	if !q.admin {
		st.filter("f.user_id=", q.user)
	} else if q.Has("user_id") {
		st.filter("f.user_id=", q.Get("user_id"))
	}
	if q.Has("api_key_id") {
		st.filter("f.api_key_id=", q.Get("api_key_id"))
	}
	if q.admin && q.Has("channel_id") {
		st.filter("COALESCE(d.canonical_channel_id,d.id)=", q.Get("channel_id"))
	}
	rows, err := s.db.QueryContext(q.Context(), st.text, st.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all metric
	models, channels, buckets := totals{}, totals{}, totals{}
	byBucket := map[string]totals{}
	for rows.Next() {
		var t any
		var format, model, outcome string
		var final bool
		var in, cached, write, out int64
		var amount, id, name sql.NullString
		if err = rows.Scan(&t, &format, &model, &outcome, &final, &in, &cached, &write, &out, &amount, &id, &name); err != nil {
			return nil, err
		}
		group := []*metric{&all}
		if !summary {
			at, err := parseTime(t)
			if err != nil {
				return nil, err
			}
			key := stamp(at.Truncate(step))
			mk := format + "\x00" + model
			if byBucket[key] == nil {
				byBucket[key] = totals{}
			}
			group = append(group, models.get(mk), buckets.get(key), byBucket[key].get(mk))
			if q.admin && id.Valid {
				group = append(group, channels.get(id.String+"\x00"+name.String))
			}
		}
		var value big.Rat
		if amount.Valid {
			if _, ok := value.SetString(amount.String); !ok {
				return nil, errors.New("invalid cost")
			}
		}
		for _, m := range group {
			m.requests++
			if outcome != "cancelled" {
				m.terminal++
			}
			if outcome == "succeeded" {
				m.success++
			}
			if final {
				m.input += min(in, math.MaxInt64-m.input)
				m.cached += min(cached, math.MaxInt64-m.cached)
				m.write += min(write, math.MaxInt64-m.write)
				m.output += min(out, math.MaxInt64-m.output)
			}
			if amount.Valid {
				m.priced++
				m.cost.Add(&m.cost, &value)
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	v := all.detail()
	mins := float64(max(1, end.Sub(start).Milliseconds())) / 60000
	v["average_rpm"] = float64(all.requests) / mins
	v["average_tpm"] = float64(all.tokens()) / mins
	v["priced_request_count"] = all.priced
	if summary {
		return v, nil
	}
	list := []object{}
	for t := start.Truncate(step); t.Before(end); t = t.Add(step) {
		key := stamp(t)
		b := buckets.get(key).base()
		b["started_at"] = key
		b["models"] = byBucket[key].list(false, false)
		list = append(list, b)
	}
	return object{"started_at": start, "ended_at": end, "granularity": gran, "summary": v, "buckets": list, "models": models.list(false, true), "channels": channels.list(true, true)}, nil
}

func (s service) spend(q query) (any, error) {
	limit, err := q.limit()
	if err != nil {
		return nil, err
	}
	period := q.Get("period")
	if !q.Has("period") {
		period = "day"
	}
	start := time.Now().UTC().Add(time.Hour * 8)
	if q.Has("period_start") {
		start, err = time.Parse(time.DateOnly, q.Get("period_start"))
		if err != nil {
			return nil, invalid
		}
	}
	end := start.AddDate(0, 0, 1)
	switch period {
	case "day":
	case "week":
		start = start.AddDate(0, 0, -(int(start.Weekday())+6)%7)
		end = start.AddDate(0, 0, 7)
	case "month":
		start = start.AddDate(0, 0, 1-start.Day())
		end = start.AddDate(0, 1, 0)
	default:
		return nil, validation
	}
	date := start.Format(time.DateOnly)
	if q.Has("period_start") && q.Get("period_start") != date {
		return nil, validation
	}
	var prev, next *string
	var refreshed any
	amount := "0"
	endText := end.Format(time.DateOnly)
	err = s.db.QueryRowContext(q.Context(), `SELECT CAST(period_end AS TEXT),refreshed_at,CAST(total_cost_amount AS TEXT) FROM spend_leaderboard_periods WHERE period=$1 AND period_start=$2`, period, date).Scan(&endText, &refreshed, &amount)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	err = s.db.QueryRowContext(q.Context(), `SELECT CAST(max(period_start) FILTER(WHERE period_start<$1) AS TEXT),CAST(min(period_start) FILTER(WHERE period_start>$1) AS TEXT) FROM spend_leaderboard_periods WHERE period=$2`, date, period).Scan(&prev, &next)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(q.Context(), `SELECT e.rank,CAST(e.user_id AS TEXT) AS user_id,u.display_name,e.request_count,e.priced_request_count,e.total_tokens,CAST(e.cost_amount AS TEXT) AS cost_amount FROM spend_leaderboard_entries e JOIN users u ON u.id=e.user_id WHERE period=$1 AND period_start=$2 ORDER BY e.rank LIMIT $3`, period, date, limit)
	if err != nil {
		return nil, err
	}
	entries, err := read(rows)
	if err != nil {
		return nil, err
	}
	return object{"period": period, "period_start": date, "period_end": endText, "refreshed_at": refreshed, "total_cost_amount": amount, "previous_period_start": prev, "next_period_start": next, "entries": entries}, nil
}
