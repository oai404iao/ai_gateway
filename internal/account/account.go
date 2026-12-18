package account

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

type account struct {
	db     *sql.DB
	sqlite bool
}

type endpoint func(*http.Request, auth.Principal) (any, error)
type object map[string]any

var badQuery = errors.New("invalid query")
var invalid = errors.New("request rejected")

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, authSvc *auth.Service) {
	a := account{db, sqlite}
	get := func(path string, admin bool, fn endpoint) {
		m.HandleFunc("GET /console/v1/"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			reject := func(status int, msg string) {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(object{"error": msg})
			}
			p, err := authSvc.Authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				reject(403, err.Error())
				return
			}
			if err != nil {
				reject(401, "unauthorized")
				return
			}
			if admin && p.Role != "admin" {
				reject(403, "forbidden")
				return
			}
			if id := r.PathValue("id"); id != "" {
				u, err := uuid.Parse(id)
				if err != nil {
					reject(400, "invalid id")
					return
				}
				r.SetPathValue("id", u.String())
			}
			result, err := fn(r, p)
			switch err {
			case nil:
			case sql.ErrNoRows:
				reject(404, "not found")
				return
			case badQuery:
				reject(400, err.Error())
				return
			case invalid:
				reject(422, err.Error())
				return
			default:
				reject(500, "Console operation failed")
				return
			}
			if item, ok := result.(object); ok {
				if ts, ok := item["updated_at"].(string); ok {
					w.Header().Set("ETag", `"`+ts+`"`)
				}
			}
			_ = json.NewEncoder(w).Encode(result)
		})
	}
	get("me/api-keys", false, a.keys)
	get("me/api-keys/{id}", false, a.keys)
	get("me/request-logs", false, a.logs)
	get("me/request-logs/{id}", false, a.logs)
	get("me/usage", false, a.usage)
	get("me/sessions", false, a.sessions)
	get("registration-invitation-codes", true, a.invitations)
	get("registration-invitation-codes/{id}", true, a.invitations)
}

const micros = "2006-01-02T15:04:05.000000Z"

func (a account) stamp(t time.Time) any {
	if a.sqlite {
		return t.UTC().Format(micros)
	}
	return t.UTC()
}

func (a account) selectRows(ctx context.Context, query string, args ...any) ([]object, error) {
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	vals := make([]any, len(names))
	dest := make([]any, len(names))
	for i := range vals {
		dest[i] = &vals[i]
	}
	items := make([]object, 0)
	for rows.Next() {
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		item := make(object, len(names))
		for i, name := range names {
			v := vals[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			if t, ok := v.(time.Time); ok {
				v = t.UTC().Format(micros)
			}
			switch name {
			case "enabled", "peak_pricing", "is_current":
				if n, ok := v.(int64); ok {
					v = n != 0
				}
			case "permissions", "allowed_group_ids", "allowed_channel_ids":
				var arr []string
				raw, ok := v.(string)
				if !ok || json.Unmarshal([]byte(raw), &arr) != nil || arr == nil {
					return nil, errors.New("invalid stored array")
				}
				v = arr
			case "initial_balance_amount", "cost_amount", "quota_limit_amount", "quota_used_amount", "output_tokens_per_second":
				if v != nil {
					amount, ok := v.(string)
					if !ok {
						return nil, errors.New("expected decimal text")
					}
					digits := 8
					if name == "output_tokens_per_second" {
						digits = 4
					}
					whole, frac, _ := strings.Cut(amount, ".")
					if len(frac) > digits {
						return nil, errors.New("decimal exceeds column scale")
					}
					if strings.Trim(amount, "0.-") == "" {
						v = "0"
					} else {
						v = whole + "." + frac + strings.Repeat("0", digits-len(frac))
					}
				}
			}
			item[name] = v
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (a account) detail(ctx context.Context, query string, args ...any) (any, error) {
	rows, err := a.selectRows(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return rows[0], nil
}

func (a account) invitations(r *http.Request, _ auth.Principal) (any, error) {
	const q = `SELECT id,name,max_uses,used_count,expires_at,enabled,user_group_id,
 CAST(initial_balance_amount AS TEXT) AS initial_balance_amount,created_by,last_used_at,created_at,updated_at FROM registration_invitation_codes`
	if id := r.PathValue("id"); id != "" {
		return a.detail(r.Context(), q+` WHERE id=$1`, id)
	}
	return a.selectRows(r.Context(), q+` ORDER BY created_at DESC,id`)
}

func (a account) sessions(r *http.Request, p auth.Principal) (any, error) {
	return a.selectRows(r.Context(), `SELECT id,user_agent,created_at,last_seen_at,expires_at,revoked_at,
 CASE WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at<=$1 THEN 'expired' ELSE 'active' END AS state,
 id=$2 AS is_current FROM user_sessions WHERE user_id=$3 ORDER BY (id=$2) DESC,(revoked_at IS NULL AND expires_at>$1) DESC,created_at DESC`, a.stamp(time.Now()), p.SessionID, p.UserID)
}

func (a account) usage(r *http.Request, p auth.Principal) (any, error) {
	end := time.Now().UTC().Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -364)
	date := `to_char(started_at AT TIME ZONE 'UTC','YYYY-MM-DD')`
	if a.sqlite {
		date = `substr(started_at,1,10)`
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT `+date+`,count(*) FROM request_metering_facts WHERE user_id=$1 AND request_source='client' AND started_at>=$2 AND started_at<$3 GROUP BY 1`, p.UserID, a.stamp(start), a.stamp(end.AddDate(0, 0, 1)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var day string
		var count int64
		if err := rows.Scan(&day, &count); err != nil {
			return nil, err
		}
		counts[day] = count
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	days := make([]object, 365)
	var total int64
	var streak, longest int
	for i := range days {
		d := start.AddDate(0, 0, i).Format(time.DateOnly)
		n := counts[d]
		days[i] = object{"date": d, "request_count": n}
		total += n
		if n > 0 {
			streak++
			longest = max(streak, longest)
		} else {
			streak = 0
		}
	}
	return object{"days": days, "total_request_count": total, "started_on": start.Format(time.DateOnly), "ended_on": end.Format(time.DateOnly), "active_day_count": len(counts), "current_streak_days": streak, "longest_streak_days": longest}, nil
}
