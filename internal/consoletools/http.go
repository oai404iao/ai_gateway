package consoletools

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/auth"
)

type server struct {
	db        *sql.DB
	sqlite    bool
	mu        sync.Mutex
	cooldowns map[[32]byte]time.Time
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service) {
	s := &server{db: db, sqlite: sqlite, cooldowns: make(map[[32]byte]time.Time)}
	admin := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			actor, err := svc.Authenticate(r)
			if errors.Is(err, auth.ErrPasswordChangeRequired) {
				fail(w, 403, "forbidden")
				return
			}
			if err != nil {
				fail(w, 401, "unauthorized")
				return
			}
			if actor.Role != "admin" {
				fail(w, 403, "forbidden")
				return
			}
			next(w, r)
		}
	}
	m.HandleFunc("GET /console/v1/search", admin(s.search))
	m.HandleFunc("POST /console/v1/network/proxies/test", admin(s.proxyTest))
}

func fail(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

type item struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Subtitle *string `json:"subtitle,omitempty"`
	Href     string  `json:"href"`
}

const entities = `WITH entities(rank,kind,id,title,subtitle,href,match_subtitle,created) AS (
 SELECT 1,'model',id,display_name,source_model_id,'/admin/models?model=',true,created_at FROM models WHERE deleted_at IS NULL
 UNION ALL SELECT 2,'logical_channel',c.id,c.name,g.name,'/admin/routing/logical-channels/',false,c.created_at FROM upstream_channels c LEFT JOIN routing_groups g ON g.id=c.group_id AND g.deleted_at IS NULL WHERE c.deleted_at IS NULL
 UNION ALL SELECT 3,'routing_group',id,name,NULL,'/admin/routing/groups/',false,created_at FROM routing_groups WHERE deleted_at IS NULL
 UNION ALL SELECT 4,'upstream_access',id,name,base_url,'/admin/routing/accesses/',true,created_at FROM upstream_accesses WHERE deleted_at IS NULL
 UNION ALL SELECT 5,'upstream_credential',id,name,kind,'/admin/routing/upstream-credentials/',false,created_at FROM upstream_credentials WHERE deleted_at IS NULL
 UNION ALL SELECT 6,'user',id,display_name,email,'/admin/users/',true,created_at FROM users WHERE NOT is_system AND deleted_at IS NULL AND EXISTS (SELECT 1 FROM user_groups WHERE user_groups.id=users.user_group_id AND user_groups.deleted_at IS NULL)
) SELECT kind,id,title,subtitle,href FROM entities WHERE `

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, 400, "invalid query")
		return
	}
	for k, v := range query {
		if len(v) != 1 || k != "q" && k != "limit" {
			fail(w, 400, "invalid query")
			return
		}
	}
	limit := uint64(12)
	if query.Has("limit") {
		limit, err = strconv.ParseUint(query.Get("limit"), 10, 64)
		if err != nil {
			fail(w, 400, "invalid query")
			return
		}
		limit = max(1, min(20, limit))
	}
	q := strings.TrimSpace(query.Get("q"))
	if !utf8.ValidString(q) || strings.IndexByte(q, 0) >= 0 || utf8.RuneCountInString(q) > 200 {
		fail(w, 422, "invalid query")
		return
	}
	items := make([]item, 0, limit)
	if q != "" {
		where := `strpos(lower(title),$1)>0 OR (match_subtitle AND strpos(lower(subtitle),$1)>0)`
		if s.sqlite {
			where = `instr(ag_lower(title),$1)>0 OR (match_subtitle AND instr(ag_lower(subtitle),$1)>0)`
		}
		rows, e := s.db.QueryContext(r.Context(), entities+where+` ORDER BY rank,CASE WHEN rank=6 THEN created END DESC,CASE WHEN rank=6 THEN id END DESC,id LIMIT $2`, strings.ToLower(q), int(limit))
		if e != nil {
			fail(w, 500, "search failed")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var v item
			if rows.Scan(&v.Kind, &v.ID, &v.Title, &v.Subtitle, &v.Href) != nil {
				fail(w, 500, "search failed")
				return
			}
			v.Href += v.ID
			items = append(items, v)
		}
		if rows.Err() != nil {
			fail(w, 500, "search failed")
			return
		}
	}
	_ = json.NewEncoder(w).Encode(map[string][]item{"items": items})
}
