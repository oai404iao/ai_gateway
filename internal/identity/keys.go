package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type createInput struct {
	targets
	User       string     `json:"user_id"`
	Expiry     *time.Time `json:"expires_at"`
	RPM        *int32     `json:"requests_per_minute"`
	Concurrent *int32     `json:"max_concurrent_requests"`
	Quota      *string    `json:"quota_limit_amount"`
}

var amount = regexp.MustCompile(`^(0|[1-9][0-9]{0,15})(\.[0-9]{1,8})?$`)

func (in *createInput) validate() error {
	if !consolehttp.ValidID(in.User) || !in.targets.valid() {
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

func (s server) createOrRevoke(w http.ResponseWriter, r *http.Request, actor auth.Principal) error {
	ctx := r.Context()
	id := r.PathValue("id")
	var input createInput
	var revoke struct {
		Reason string `json:"reason"`
	}
	if id == "" {
		if err := consolehttp.Bind(r, consolehttp.BodyLimit, &input); err != nil {
			return err
		}
		if input.validate() != nil {
			return invalid
		}
	} else {
		if err := consolehttp.Bind(r, consolehttp.BodyLimit, &revoke); err != nil {
			return err
		}
		if !consolehttp.ValidID(id) || strings.TrimSpace(revoke.Reason) == "" || strings.ContainsRune(revoke.Reason, 0) || utf8.RuneCountInString(revoke.Reason) > 500 {
			return invalid
		}
	}
	if s.reload == nil {
		return unavailable
	}
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	if err := auth.CheckAdmin(ctx, tx, s.sqlite, actor, auth.ShareAdmin); err != nil {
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
		after = encoded(map[string]any{"id": id, "status": "active", "user_id": input.User,
			"allowed_group_ids": input.Groups, "allowed_channel_ids": input.Channels,
			"quota_limit_amount": input.Quota, "requests_per_minute": input.RPM,
			"max_concurrent_requests": input.Concurrent, "expires_at": input.Expiry,
		})
	} else {
		var old string
		lock := " FOR UPDATE"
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
		before = encoded(map[string]string{"id": id, "status": old})
		after = encoded(map[string]string{"id": id, "status": "revoked"})
	}
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(actor.UserID, "admin"),
		Action: action, ObjectType: "api_key", ObjectID: id,
		CorrelationID: correlation,
		Before:        before, After: after, Reason: reason,
	})
	if err != nil {
		return err
	}
	if err = routing.Validate(ctx, tx, s.sqlite); err != nil {
		return err
	}
	if err = routing.Commit(ctx, write); err != nil {
		return err
	}
	result["id"] = id
	reloadCtx, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if err = s.reload(reloadCtx); err != nil {
		delete(result, "secret")
		result["error"] = "committed_reload_failed"
		status = 503
	}
	consolehttp.Write(w, status, result)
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
	if err := input.targets.check(ctx, tx, s.sqlite); err != nil {
		return err
	}
	groups, channels := encoded(input.Groups), encoded(input.Channels)
	var expiry any
	if input.Expiry != nil {
		expiry = s.timestamp(*input.Expiry)
	}
	arrays := `ARRAY(SELECT value::uuid FROM jsonb_array_elements_text($6::jsonb)),ARRAY(SELECT value::uuid FROM jsonb_array_elements_text($7::jsonb))`
	quota := `CAST($10 AS text)::numeric`
	if s.sqlite {
		arrays = `$6,$7`
		quota = `$10`
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO api_keys(id,user_id,name,secret_value,status,expires_at,
 allowed_group_ids,allowed_channel_ids,requests_per_minute,max_concurrent_requests,quota_limit_amount)
 VALUES($1,$2,$3,$4,'active',$5,`+arrays+`,$8,$9,`+quota+`)`, id, input.User, input.Name, secret, expiry, groups, channels, input.RPM, input.Concurrent, input.Quota)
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

func (x *mutation) eraseKeys(column, id string) error {
	return x.run(`UPDATE api_keys SET status='revoked',secret_value='deleted-api-key-' || CAST(id AS TEXT),deleted_at=`+x.now+`,deleted_by=$1,updated_at=`+x.now+` WHERE `+column+`=$2 AND NOT is_system AND deleted_at IS NULL`, x.actor, id)
}

func (x *mutation) key(id, action string, b []byte) error {
	if action == "delete" {
		return x.eraseKeys("id", id)
	}
	var in struct {
		targets
		Status     string     `json:"status"`
		Expiry     *time.Time `json:"expires_at"`
		RPM        *int32     `json:"requests_per_minute"`
		Concurrent *int32     `json:"max_concurrent_requests"`
		Quota      *string    `json:"quota_limit_amount"`
	}
	if !consolehttp.Decode(b, &in) || !in.targets.valid() || !slices.Contains([]string{"active", "disabled", "revoked", "expired"}, in.Status) || in.RPM != nil && *in.RPM < 1 || in.Concurrent != nil && *in.Concurrent < 1 {
		return invalid
	}
	if err := in.targets.check(x.ctx, x.tx, x.sqlite); err != nil {
		return err
	}
	if in.Status != "revoked" {
		if err := x.require(conflict, `SELECT 1 FROM api_keys WHERE id=$1 AND status<>'revoked'`, id); err != nil {
			return err
		}
	}
	var expires, quota any
	if in.Expiry != nil {
		expires = in.Expiry.UTC()
		if x.sqlite {
			expires = in.Expiry.UTC().Format(consolehttp.Micros)
		}
	}
	if in.Quota != nil {
		if strings.HasPrefix(*in.Quota, "-") {
			return invalid
		}
		v, e := adjust("0", adjustment{"set", *in.Quota})
		if e != nil {
			return e
		}
		quota = v
	}
	limit := "$8::text::numeric"
	if x.sqlite {
		limit = "$8"
	}
	if e := x.run(`UPDATE api_keys SET name=$1,status=$2,expires_at=$3,allowed_group_ids=`+x.array("$4")+`,allowed_channel_ids=`+x.array("$5")+`,requests_per_minute=$6,max_concurrent_requests=$7,quota_limit_amount=`+limit+`,updated_at=`+x.now+` WHERE id=$9`, in.Name, in.Status, expires, encoded(in.Groups), encoded(in.Channels), in.RPM, in.Concurrent, quota, id); e != nil {
		return e
	}
	return x.grants(id, in.targets)
}
