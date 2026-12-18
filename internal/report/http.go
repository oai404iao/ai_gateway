package report

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

type object = map[string]any
type service struct {
	db     *sql.DB
	sqlite bool
}
type query struct {
	*http.Request
	url.Values
	user  string
	admin bool
}

var invalid = errors.New("invalid query")
var validation = errors.New("validation failed")

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, authSvc *auth.Service) {
	s := service{db, sqlite}
	register(m, authSvc.Authenticate, s)
}

func register(m *http.ServeMux, authenticate func(*http.Request) (auth.Principal, error), s service) {
	add := func(path string, admin bool, allowed string, handler func(query) (any, error)) {
		m.HandleFunc("GET /console/v1/"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			fail := func(code int, msg string) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(object{"error": msg}) }
			p, err := authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				fail(403, err.Error())
				return
			}
			if err != nil || p.UserID == "" {
				fail(401, "unauthorized")
				return
			}
			if admin && p.Role != "admin" {
				fail(403, "forbidden")
				return
			}
			params, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil {
				fail(400, "invalid query")
				return
			}
			for k, v := range params {
				if len(v) != 1 || !slices.Contains(strings.Fields(allowed), k) {
					fail(400, "invalid query")
					return
				}
				if strings.HasSuffix(k, "_id") && uuid.Validate(v[0]) != nil {
					fail(400, "invalid query")
					return
				}
			}
			result, err := handler(query{r, params, p.UserID, admin})
			switch err {
			case nil:
				_ = json.NewEncoder(w).Encode(result)
			case invalid:
				fail(400, err.Error())
			case validation:
				fail(422, err.Error())
			case sql.ErrNoRows:
				fail(404, "not found")
			default:
				fail(500, "Console operation failed")
			}
		})
	}
	const filters = "limit cursor api_key_id model api_format api_operation outcome started_after started_before billed"
	add("request-logs", true, filters+" user_id", s.logs)
	add("request-logs/{id}", true, "", s.logs)
	add("audit-logs", true, "limit cursor q", s.logs)
	add("statistics/spend-leaderboard", false, "period period_start limit", s.spend)
	add("statistics/channel-group-status", false, "window", s.status)
	const rangeParams = "started_after started_before"
	add("statistics/costs", false, rangeParams+" granularity api_key_id", s.cost)
	add("statistics/costs/summary", false, rangeParams, s.cost)
	add("system/statistics/costs", true, rangeParams+" granularity api_key_id user_id channel_id", s.cost)
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }
func (q query) limit() (int, error) {
	if !q.Has("limit") {
		return 50, nil
	}
	n, e := strconv.Atoi(q.Get("limit"))
	if e != nil {
		return 0, invalid
	}
	if n < 1 || n > 100 {
		return 0, validation
	}
	return n, nil
}

func (q query) date(name string, fallback time.Time) (time.Time, error) {
	if !q.Has(name) {
		return fallback, nil
	}
	v, e := time.Parse(time.RFC3339Nano, q.Get(name))
	if e != nil {
		return v, invalid
	}
	return v.UTC(), nil
}

type statement struct {
	text string
	args []any
}

func (st *statement) bind(v any) string {
	st.args = append(st.args, v)
	return "$" + strconv.Itoa(len(st.args))
}

func (st *statement) filter(col string, value any) { st.text += " AND " + col + st.bind(value) }
func read(rows *sql.Rows) ([]object, error) {
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	result := []object{}
	for rows.Next() {
		v := make([]any, len(names))
		ptr := make([]any, len(v))
		for i := range v {
			ptr[i] = &v[i]
		}
		if err := rows.Scan(ptr...); err != nil {
			return nil, err
		}
		item := object{}
		for i, k := range names {
			val := v[i]
			switch x := val.(type) {
			case time.Time:
				val = stamp(x)
			case []byte:
				val = string(x)
			case int64:
				if k == "peak_pricing" {
					val = x != 0
				}
			}
			if (k == "before_redacted" || k == "after_redacted") && val != nil {
				if raw, ok := val.(string); ok && json.Valid([]byte(raw)) {
					val = json.RawMessage(raw)
				} else {
					return nil, errors.New("invalid audit value")
				}
			}
			item[k] = val
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
