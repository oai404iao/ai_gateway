package invitations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

type service struct {
	db       *sql.DB
	sqlite   bool
	svc      *auth.Service
	now      string
	reload   func(context.Context) error
	mu       sync.Mutex
	attempts map[string]window
	hashes   chan struct{}
}

type window struct {
	start time.Time
	count int
}

type object map[string]any
type failure struct {
	status  int
	message string
}

func (e failure) Error() string { return e.message }

var invalid = failure{422, "request rejected"}
var unauthorized = failure{401, "unauthorized"}

var conflict = failure{409, "conflict"}
var codeConflict = failure{409, "registration_invitation_code_conflict"}
var limited = failure{429, "too many authentication attempts"}

type action func(*http.Request, auth.Principal) (object, error)

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	s := &service{db: db, sqlite: sqlite, svc: svc, now: "now()", reload: reload, attempts: make(map[string]window), hashes: make(chan struct{}, 2)}
	if sqlite {
		s.now = "ag_now()"
	}
	admin := func(route string, status int, fn action) {
		m.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			p, admitted := auth.RequireAdmin(w, r, svc.Authenticate)
			if !admitted {
				return
			}

			if id := r.PathValue("id"); id != "" {
				u, err := uuid.Parse(id)
				if err != nil {
					reject(w, failure{422, "invalid id"})
					return
				}
				r.SetPathValue("id", u.String())
			}
			out, err := fn(r, p)
			if err != nil {
				reject(w, err)
				return
			}
			consolehttp.Write(w, status, out)
		})
	}
	admin("POST /console/v1/users", 201, s.invite)
	admin("POST /console/v1/users/{id}/invitation", 201, s.invite)
	admin("POST /console/v1/users/{id}/temporary-password", 201, s.temporary)
	admin("POST /console/v1/registration-invitation-codes", 201, s.code)
	admin("PUT /console/v1/registration-invitation-codes/{id}", 200, s.code)
	m.HandleFunc("POST /console/v1/auth/register", s.enroll)
	m.HandleFunc("POST /console/v1/auth/activate-invitation", s.enroll)
}

func reject(w http.ResponseWriter, err error) {
	if consolehttp.RequestError(w, err) {
		return
	}
	var e failure
	if !errors.As(err, &e) {
		switch {
		case errors.Is(err, auth.ErrForbidden):
			e = failure{403, "forbidden"}
		case errors.Is(err, sql.ErrNoRows):
			e = failure{404, "not found"}
		case store.IsConflict(err):
			e = conflict
		default:
			e = failure{500, "Console operation failed"}
		}
	}
	consolehttp.Error(w, e.status, e.message)
}

func (s *service) stamp(t time.Time) any {
	if s.sqlite {
		return t.UTC().Format(consolehttp.Micros)
	}
	return t.UTC()
}

func (s *service) begin(ctx context.Context, p auth.Principal, config bool) (*routing.WriteTx, error) {
	tx, err := routing.BeginConditionalWrite(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelSerializable}, config)
	if err != nil {
		return nil, err
	}
	if err := auth.CheckAdmin(tx.SQL, tx.Tx, s.sqlite, p, auth.ShareAdmin); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s *service) publish(ctx context.Context) {
	ctx, cancel := routing.CompletionContext(ctx, 10*time.Second)
	defer cancel()
	if err := s.reload(ctx); err != nil {
		slog.Warn("invitation committed but runtime configuration reload failed")
	}
}

func auditChange(ctx context.Context, tx *sql.Tx, p auth.Principal, action, kind, id, corr string, before, after object) error {
	b, err := json.Marshal(before)
	if err != nil {
		return err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	return audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(p.UserID, p.Role),
		Action: action, ObjectType: kind, ObjectID: id,
		CorrelationID: corr,
		Before:        string(b), After: string(a),
	})
}

func digest(v string) []byte { d := sha256.Sum256([]byte(v)); return d[:] }
func validCode(v string) bool {
	return len(v) >= 12 && len(v) <= 128 && strings.IndexFunc(v, unicode.IsSpace) < 0
}

func validUser(email, name string) bool {
	return len(email) <= 320 && strings.Contains(email, "@") && strings.IndexFunc(email, unicode.IsSpace) < 0 && len(name) <= 200 && strings.TrimSpace(name) != ""
}

var money = regexp.MustCompile(`^[0-9]{1,16}(\.[0-9]{1,8})?$`)

func balance(v string) (string, error) {
	if v == "" {
		return "0", nil
	}
	if !money.MatchString(v) {
		return "", invalid
	}
	if strings.Contains(v, ".") {
		v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	}
	v = strings.TrimLeft(v, "0")
	if v == "" || v[0] == '.' {
		v = "0" + v
	}
	return v, nil
}

func checkGroup(ctx context.Context, tx *sql.Tx, id string) error {
	if uuid.Validate(id) != nil {
		return invalid
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM user_groups WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return invalid
	}
	return nil
}

func (s *service) reserve(keys ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, v := range s.attempts {
		if time.Since(v.start) >= time.Minute {
			delete(s.attempts, id)
		}
	}
	if len(s.attempts)+len(keys) > 4096 {
		return false
	}
	for _, key := range keys {
		if s.attempts[key].count >= 10 {
			return false
		}
	}
	for _, key := range keys {
		v := s.attempts[key]
		if v.count == 0 {
			v.start = time.Now()
		}
		v.count++
		s.attempts[key] = v
	}
	return true
}

func (s *service) clear(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		delete(s.attempts, key)
	}
}
