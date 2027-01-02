package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

type Config struct {
	Issuer                 string `toml:"issuer"`
	Audience               string `toml:"audience"`
	KeyID                  string `toml:"key_id"`
	SigningKeyPath         string `toml:"signing_key_path"`
	VerificationKeyPath    string `toml:"verification_key_path"`
	AccessTokenTTLSeconds  int64  `toml:"access_token_ttl_seconds"`
	RefreshTokenTTLSeconds int64  `toml:"refresh_token_ttl_seconds"`
	AuthBodyBytes          int64  `toml:"-"`
}

type Principal struct {
	UserID, SessionID, Role string
	AuthVersion             int64
}

type Service struct {
	cfg      Config
	db       *sql.DB
	sqlite   bool
	key      ed25519.PrivateKey
	hashes   chan struct{}
	mu       sync.Mutex
	attempts map[string]window
}

type window struct {
	start time.Time
	count int
}

func Prepare(cfg Config) (func(*sql.DB, bool) *Service, error) {
	if strings.TrimSpace(cfg.Issuer) == "" || strings.TrimSpace(cfg.Audience) == "" || strings.TrimSpace(cfg.KeyID) == "" || cfg.AccessTokenTTLSeconds <= 0 || cfg.RefreshTokenTTLSeconds <= cfg.AccessTokenTTLSeconds || cfg.RefreshTokenTTLSeconds > int64((1<<63-1)/time.Second) || cfg.AuthBodyBytes < 0 {
		return nil, errors.New("invalid console auth configuration")
	}
	if cfg.AuthBodyBytes == 0 {
		cfg.AuthBodyBytes = 16384
	}
	key, err := loadKey(cfg)
	if err != nil {
		return nil, err
	}
	return func(db *sql.DB, sqlite bool) *Service {
		return &Service{cfg: cfg, db: db, sqlite: sqlite, key: key, hashes: make(chan struct{}, 2), attempts: make(map[string]window)}
	}, nil
}

var errUnauthorized = errors.New("unauthorized")
var ErrPasswordChangeRequired = errors.New("password_change_required")
var errRateLimited = errors.New("too many authentication attempts")

type user struct {
	ID              string     `json:"id"`
	Email           string     `json:"email"`
	DisplayName     string     `json:"display_name"`
	Role            string     `json:"role"`
	ChangeRequired  bool       `json:"password_change_required"`
	TemporaryExpiry *time.Time `json:"temporary_password_expires_at"`
	version         int64
}

func (u user) purpose() string {
	if u.ChangeRequired {
		return "password_change"
	}
	return "normal"
}

func (s *Service) stamp(t time.Time) any {
	if s.sqlite {
		return t.UTC().Format(consolehttp.Micros)
	}
	return t.UTC()
}

const userColumns = `u.id,COALESCE(u.email,''),u.display_name,u.role,u.auth_version,u.password_change_required,u.temporary_password_expires_at`
const active = `u.status='active' AND u.deleted_at IS NULL AND u.role IN ('admin','user')`

func scanUser(row *sql.Row, extra ...any) (user, error) {
	var u user
	var expiry sql.NullString
	args := []any{&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.version, &u.ChangeRequired, &expiry}
	err := row.Scan(append(args, extra...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return user{}, errUnauthorized
	}
	if err != nil {
		return user{}, err
	}
	if expiry.Valid {
		t, err := time.Parse(time.RFC3339Nano, expiry.String)
		if err != nil {
			return user{}, err
		}
		t = t.UTC()
		u.TemporaryExpiry = &t
	}
	if u.ChangeRequired && (u.TemporaryExpiry == nil || !u.TemporaryExpiry.After(time.Now())) {
		return user{}, errUnauthorized
	}
	return u, nil
}

func (s *Service) reserve(email string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, w := range s.attempts {
		if now.Sub(w.start) >= time.Minute {
			delete(s.attempts, key)
		}
	}
	w := s.attempts[email]
	if w.count >= 10 {
		return false
	}
	if w.count == 0 {
		if len(s.attempts) >= 4096 {
			return false
		}
		w.start = now
	}
	w.count++
	s.attempts[email] = w
	return true
}

func (s *Service) login(ctx context.Context, email, password string, agent any) (issued, error) {
	email = strings.ToLower(email)
	if !s.reserve(email) {
		return issued{}, errRateLimited
	}
	select {
	case s.hashes <- struct{}{}:
		defer func() { <-s.hashes }()
	case <-ctx.Done():
		return issued{}, ctx.Err()
	}
	lower := "lower"
	if s.sqlite {
		lower = "ag_lower"
	}
	var hash string
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+`,u.password_hash FROM users u WHERE `+active+` AND u.password_hash IS NOT NULL AND `+lower+`(u.email)=`+lower+`($1)`, email), &hash)
	if err != nil {
		return issued{}, err
	}
	if !VerifyPassword(hash, password) {
		return issued{}, errUnauthorized
	}
	s.mu.Lock()
	delete(s.attempts, email)
	s.mu.Unlock()
	sid := uuid.NewString()
	i, err := s.issue(u, sid)
	if err != nil {
		return issued{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return issued{}, err
	}
	defer tx.Rollback()
	lock := ""
	if !s.sqlite {
		lock = " FOR UPDATE"
	}
	var ok int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users u WHERE `+active+` AND u.id=$1 AND u.auth_version=$2 AND u.password_hash=$3 AND u.password_change_required=$4`+lock, u.ID, u.version, hash, u.ChangeRequired).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return issued{}, errUnauthorized
	}
	if err != nil {
		return issued{}, err
	}
	if err = s.insertSession(ctx, tx, sid, i, agent); err != nil {
		return issued{}, err
	}
	return i, tx.Commit()
}

func (s *Service) insertSession(ctx context.Context, tx *sql.Tx, sid string, i issued, agent any) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at,user_agent,purpose,created_at,last_seen_at) VALUES($1,$2,$3,$4,$5,$6,$7,$7)`, sid, i.User.ID, i.hash(), s.stamp(i.refreshExpiry), agent, i.User.purpose(), s.stamp(time.Now()))
	return err
}

const sessionJoin = ` FROM users u JOIN user_sessions s ON u.id=s.user_id WHERE ` + active + ` AND s.revoked_at IS NULL AND s.id=$1 AND s.expires_at>$2 AND ((s.purpose='normal' AND NOT u.password_change_required) OR (s.purpose='password_change' AND u.password_change_required AND u.temporary_password_expires_at>$2))`

func (s *Service) authenticate(r *http.Request) (claims, error) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		return claims{}, errUnauthorized
	}
	c, err := s.parseToken(raw)
	if err != nil {
		return claims{}, err
	}
	var live int
	err = s.db.QueryRowContext(r.Context(), `SELECT 1`+sessionJoin+` AND u.id=$3 AND u.auth_version=$4 AND u.role=$5 AND s.purpose=$6`, c.SessionID, s.stamp(time.Now()), c.Subject, c.AuthVersion, c.Role, c.Purpose).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return claims{}, errUnauthorized
	}
	return c, err
}

func (s *Service) Authenticate(r *http.Request) (Principal, error) {
	c, err := s.authenticate(r)
	if err != nil {
		return Principal{}, err
	}
	if c.Purpose != "normal" {
		return Principal{}, ErrPasswordChangeRequired
	}
	return Principal{UserID: c.Subject, SessionID: c.SessionID, Role: c.Role, AuthVersion: c.AuthVersion}, nil
}

func (s *Service) refresh(ctx context.Context, raw string, agent any) (issued, error) {
	sid, secret, ok := strings.Cut(raw, ".")
	if !ok || len(secret) != 64 || len(sid) != 36 || uuid.Validate(sid) != nil {
		return issued{}, errUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return issued{}, err
	}
	defer tx.Rollback()
	lock := " FOR UPDATE"
	if s.sqlite {
		lock = ""
		if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET id=id WHERE FALSE`); err != nil {
			return issued{}, err
		}
	}
	var hash []byte
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+`,s.refresh_token_hash`+sessionJoin+lock, sid, s.stamp(time.Now())), &hash)
	if err != nil {
		return issued{}, err
	}
	presented := sha256.Sum256([]byte(raw))
	now := s.stamp(time.Now())
	if subtle.ConstantTimeCompare(hash, presented[:]) != 1 {
		if _, err = tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at=$1 WHERE id=$2`, now, sid); err != nil {
			return issued{}, err
		}
		if err = tx.Commit(); err != nil {
			return issued{}, err
		}
		return issued{}, errUnauthorized
	}
	i, err := s.issue(u, sid)
	if err != nil {
		return issued{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE user_sessions SET refresh_token_hash=$1,expires_at=$2,rotated_at=$3,last_seen_at=$3,user_agent=COALESCE($4,user_agent) WHERE id=$5`, i.hash(), s.stamp(i.refreshExpiry), now, agent, sid)
	if err != nil {
		return issued{}, err
	}
	return i, tx.Commit()
}
