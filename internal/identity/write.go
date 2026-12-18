package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type createInput struct {
	User        string     `json:"user_id"`
	Name        string     `json:"name"`
	Permissions []string   `json:"permissions"`
	Groups      []string   `json:"allowed_group_ids"`
	Channels    []string   `json:"allowed_channel_ids"`
	Expiry      *time.Time `json:"expires_at"`
	RPM         *int32     `json:"requests_per_minute"`
	Concurrent  *int32     `json:"max_concurrent_requests"`
	Quota       *string    `json:"quota_limit_amount"`
}

var amount = regexp.MustCompile(`^(0|[1-9][0-9]{0,15})(\.[0-9]{1,8})?$`)

func unique(values []string, valid func(string) bool) bool {
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] || !valid(v) {
			return false
		}
		seen[v] = true
	}
	return values != nil
}

func (in *createInput) validate() error {
	if !validID(in.User) || strings.TrimSpace(in.Name) == "" || strings.ContainsRune(in.Name, 0) || utf8.RuneCountInString(in.Name) > 100 || len(in.Permissions) == 0 || !unique(in.Permissions, func(p string) bool { return p == "proxy" || p == "models.read" }) {
		return invalid
	}
	if len(in.Groups)+len(in.Channels) == 0 || !unique(in.Groups, validID) || !unique(in.Channels, validID) {
		return invalid
	}
	if in.RPM != nil && *in.RPM <= 0 || in.Concurrent != nil && *in.Concurrent <= 0 || in.Expiry != nil && !in.Expiry.After(time.Now()) {
		return invalid
	}
	if in.Quota != nil {
		if !amount.MatchString(*in.Quota) {
			return invalid
		}
		if strings.Contains(*in.Quota, ".") {
			*in.Quota = strings.TrimSuffix(strings.TrimRight(*in.Quota, "0"), ".")
		}
	}
	return nil
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func (s server) mutate(w http.ResponseWriter, r *http.Request, actor auth.Principal) error {
	ctx := r.Context()
	id := r.PathValue("id")
	var input createInput
	var revoke struct {
		Reason string `json:"reason"`
	}
	if id == "" {
		if decode(w, r, &input) != nil || input.validate() != nil {
			return invalid
		}
	} else if !validID(id) || decode(w, r, &revoke) != nil || strings.TrimSpace(revoke.Reason) == "" || strings.ContainsRune(revoke.Reason, 0) || utf8.RuneCountInString(revoke.Reason) > 500 {
		return invalid
	}
	if s.reload == nil {
		return errors.New("reload unavailable")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lock := " FOR SHARE"
	if s.sqlite {
		lock = ""
	}
	var live int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id
 WHERE u.id=$1 AND u.auth_version=$2 AND u.role='admin' AND u.status='active'
 AND u.deleted_at IS NULL AND NOT u.password_change_required AND NOT u.is_system
 AND s.id=$3 AND s.purpose='normal' AND s.revoked_at IS NULL AND s.expires_at>$4`+lock, actor.UserID, actor.AuthVersion, actor.SessionID, s.timestamp(time.Now())).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return forbidden
	}
	if err != nil {
		return err
	}
	correlation := uuid.NewString()
	result := map[string]string{"correlation_id": correlation}
	status := http.StatusCreated
	action := "create"
	var reason any
	before := "{}"
	var after string
	if id == "" {
		id = uuid.NewString()
		var b [32]byte
		rand.Read(b[:])
		secret := "sk-" + hex.EncodeToString(b[:])
		if err = s.create(ctx, tx, id, secret, input); err != nil {
			return err
		}
		result["secret"] = secret
		after = asJSON(map[string]any{"id": id, "status": "active", "user_id": input.User,
			"permissions": input.Permissions, "allowed_group_ids": input.Groups, "allowed_channel_ids": input.Channels,
			"quota_limit_amount": input.Quota, "requests_per_minute": input.RPM,
			"max_concurrent_requests": input.Concurrent, "expires_at": input.Expiry,
		})
	} else {
		var old string
		lock = " FOR UPDATE"
		now := "now()"
		if s.sqlite {
			lock = ""
			now = "ag_now()"
		}
		err = tx.QueryRowContext(ctx, `SELECT status FROM api_keys WHERE id=$1 AND NOT is_system AND deleted_at IS NULL`+lock, id).Scan(&old)
		if err != nil {
			return err
		}
		if old == "revoked" {
			return conflict
		}
		if _, err = tx.ExecContext(ctx, `UPDATE api_keys SET status='revoked',updated_at=`+now+` WHERE id=$1 AND NOT is_system AND deleted_at IS NULL`, id); err != nil {
			return err
		}
		status = http.StatusOK
		action = "revoke"
		reason = revoke.Reason
		before = asJSON(map[string]string{"id": id, "status": old})
		after = asJSON(map[string]string{"id": id, "status": "revoked"})
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,
 before_redacted,after_redacted,correlation_id,reason)
 VALUES($1,$2,'user','admin',$3,'api_key',$4,$5,$6,$7,$8)`, uuid.NewString(), actor.UserID, action, id, before, after, correlation, reason)
	if err != nil {
		return err
	}
	if err = routing.Validate(ctx, tx, s.sqlite); err != nil {
		return invalid
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	result["id"] = id
	reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err = s.reload(reloadCtx); err != nil {
		delete(result, "secret")
		result["error"] = "committed_reload_failed"
		status = 503
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
	return nil
}

func (s server) create(ctx context.Context, tx *sql.Tx, id, secret string, input createInput) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND deleted_at IS NULL AND NOT is_system)`, input.User).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return invalid
	}
	groups, channels := asJSON(input.Groups), asJSON(input.Channels)
	targets := `SELECT value::uuid FROM jsonb_array_elements_text($1::jsonb)`
	if s.sqlite {
		targets = `SELECT value FROM json_each($1)`
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM routing_groups WHERE deleted_at IS NULL AND id IN (`+targets+`)`, groups).Scan(&n); err != nil {
		return err
	}
	if n != len(input.Groups) {
		return invalid
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM upstream_channels c JOIN routing_groups g ON c.group_id=g.id WHERE c.deleted_at IS NULL AND g.deleted_at IS NULL AND c.id IN (`+targets+`)`, channels).Scan(&n); err != nil {
		return err
	}
	if n != len(input.Channels) {
		return invalid
	}
	var expiry any
	if input.Expiry != nil {
		expiry = s.timestamp(*input.Expiry)
	}
	arrays := `ARRAY(SELECT jsonb_array_elements_text($6::jsonb)),ARRAY(SELECT value::uuid FROM jsonb_array_elements_text($7::jsonb)),ARRAY(SELECT value::uuid FROM jsonb_array_elements_text($8::jsonb))`
	quota := `CAST($11 AS text)::numeric`
	if s.sqlite {
		arrays = `$6,$7,$8`
		quota = `$11`
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO api_keys(id,user_id,name,secret_value,status,expires_at,permissions,
 allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests,quota_limit_amount)
 VALUES($1,$2,$3,$4,'active',$5,`+arrays+`,$9,$10,`+quota+`)`, id, input.User, input.Name, secret, expiry, asJSON(input.Permissions), groups, channels, input.RPM, input.Concurrent, input.Quota)
	if err != nil {
		return err
	}
	if len(input.Channels) > 0 {
		list := `SELECT value::uuid FROM jsonb_array_elements_text($2::jsonb)`
		if s.sqlite {
			list = `SELECT value FROM json_each($2)`
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO api_key_channel_grants(api_key_id,channel_id) SELECT $1,value FROM (`+list+`) AS ids`, id, channels)
	}
	return err
}
