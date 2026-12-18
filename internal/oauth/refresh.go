package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/quota"
)

type managed struct {
	id, access, refresh  string
	proxy, account, user *string
	fedramp              bool
	generation           int64
	scope                string
}

var operations sync.Map
var errReauth = errors.New("credential requires reauthorization")

func CheckLegacyOperations(ctx context.Context, db *sql.DB, sqlite bool) error {
	if !sqlite {
		return nil
	}
	var pending bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM _gateway_codex_operations)`).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return errors.New("unresolved SQLite Codex operations require offline reconciliation")
	}
	return nil
}

func (h handler) load(ctx context.Context, id string) (managed, error) {
	var m managed
	m.id = id
	var reauth bool
	err := h.db.QueryRowContext(ctx, `SELECT c.access_token,c.refresh_token,c.proxy_id,c.account_id,c.user_id,c.is_fedramp,c.refresh_generation,u.allowed_base_urls,c.reauth_required FROM codex_oauth_credentials c JOIN upstream_credentials u ON u.id=c.channel_id AND u.connector_kind='codex' AND u.kind='codex_oauth' AND u.enabled AND u.deleted_at IS NULL WHERE c.channel_id=$1 AND c.plugin_id='codex' AND c.enabled AND c.deleted_at IS NULL AND c.runtime_status!='disabled'`, id).Scan(&m.access, &m.refresh, &m.proxy, &m.account, &m.user, &m.fedramp, &m.generation, &m.scope, &reauth)
	if err == nil && reauth {
		return m, errReauth
	}
	return m, err
}
func (h handler) actions(m *http.ServeMux) {
	for path, action := range map[string]string{"refresh": "refresh", "quota/refresh": "quota", "quota/reset": "quota_reset"} {
		m.HandleFunc("POST /console/v1/routing/upstream-credentials/codex/{id}/"+path, h.admin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
			id, err := uuid.Parse(r.PathValue("id"))
			if err != nil {
				reject(w, 422, "invalid_id")
				return
			}
			result, err := h.execute(r.Context(), id, action, p.UserID, -1)
			switch {
			case errors.Is(err, errReauth):
				reject(w, 422, "codex_reauthentication_required")
			case errors.Is(err, sql.ErrNoRows):
				reject(w, 404, "not_found")
			case err != nil:
				reject(w, 502, "credential_operation_failed")
			case result == nil:
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(204)
			default:
				reply(w, 200, result)
			}
		}))
	}
}
func (h handler) execute(ctx context.Context, id uuid.UUID, action, actor string, expected int64) (result any, err error) {
	if _, busy := operations.LoadOrStore(id, struct{}{}); busy {
		return nil, errConflict
	}
	defer operations.Delete(id)
	if err := CheckLegacyOperations(ctx, h.db, h.sqlite); err != nil {
		return nil, err
	}
	m, err := h.load(ctx, id.String())
	if err != nil {
		return nil, err
	}
	if expected >= 0 && m.generation != expected {
		return nil, nil
	}
	ep, err := h.endpoints(ctx)
	if err != nil {
		return nil, err
	}
	var scope []string
	if json.Unmarshal([]byte(m.scope), &scope) != nil || !slices.Contains(scope, ep.Base) {
		return nil, errConflict
	}
	target := ep.Base
	if action == "refresh" {
		target = ep.Issuer
	}
	proxy, err := h.proxy(ctx, m.proxy, target)
	if err != nil {
		return nil, err
	}
	correlation := uuid.NewString()
	audit := func(ctx context.Context, suffix string) error {
		if actor == "" && action == "quota" {
			return nil
		}
		var user, role any
		kind := "system"
		if actor != "" {
			user, role, kind = actor, "admin", "user"
		}
		_, err := h.db.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,correlation_id) VALUES($1,$2,$3,$4,$5,'codex_oauth_credential',$6,$7)`, uuid.NewString(), user, kind, role, action+suffix, m.id, correlation)
		return err
	}
	if err = audit(ctx, "_requested"); err != nil {
		return nil, err
	}
	defer func() {
		if action == "quota_reset" && err == nil {
			return
		}
		suffix := "_completed"
		if err != nil {
			suffix = "_failed"
		}
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if audit(save, suffix) != nil {
			slog.Warn("credential operation outcome audit failed", "correlation_id", correlation)
		}
	}()
	switch action {
	case "refresh":
		err = h.rotate(ctx, m, proxy)
	case "quota":
		err = h.observeQuota(ctx, m, proxy)
	case "quota_reset":
		if actor == "" {
			return nil, errConflict
		}
		result, err = h.resetQuota(ctx, m, actor, correlation, proxy)
	default:
		return nil, errConflict
	}
	if h.reload != nil {
		publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if h.reload(publish) != nil {
			slog.Warn("credential snapshot reload failed", "correlation_id", correlation)
		}
	}
	return result, err
}
func (h handler) resetQuota(ctx context.Context, m managed, actor, correlation string, proxy any) (any, error) {
	var out struct {
		Outcome string `json:"outcome"`
		Count   *int   `json:"windows_reset"`
	}
	input := m.input()
	input["redeem_request_id"] = correlation
	at := time.Now()
	redeem, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer stop()
	if err := h.child.ControlProxy(redeem, "quota_reset", input, proxy, &out); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{"reset", "nothing_to_reset", "already_redeemed", "no_credit"}, out.Outcome) || out.Count == nil || *out.Count < 0 || *out.Count > 2 {
		return nil, connector.ErrProtocol
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	tx, err := h.db.BeginTx(save, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(save, `INSERT INTO codex_quota_reset_events(id,credential_id,actor_user_id,requested_at,outcome,windows_reset,correlation_id) VALUES($1,$2,$3,$4,$5,$6,$7)`, correlation, m.id, actor, h.stamp(at), out.Outcome, *out.Count, correlation)
	if err != nil {
		return nil, err
	}
	after, _ := json.Marshal(map[string]any{"outcome": out.Outcome, "windows_reset": *out.Count, "redeem_request_id": correlation})
	_, err = tx.ExecContext(save, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,correlation_id,after_redacted,reason) VALUES($1,$2,'user','admin','reset_quota','codex_oauth_credential',$3,$4,$5,'manual_reset_credit')`, uuid.NewString(), actor, m.id, correlation, string(after))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"outcome": out.Outcome, "windows_reset": *out.Count, "correlation_id": correlation, "quota_refreshed": h.observeQuota(save, m, proxy) == nil}, nil
}

func (m managed) input() map[string]any {
	return map[string]any{"access_token": m.access, "account_id": m.account, "is_fedramp": m.fedramp}
}
func (h handler) observeQuota(ctx context.Context, m managed, proxy any) error {
	var raw json.RawMessage
	at := time.Now()
	if err := h.child.ControlProxy(ctx, "quota", m.input(), proxy, &raw); err != nil {
		return err
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = quota.Apply(ctx, tx, h.sqlite, m.id, m.generation, at, raw); err != nil {
		return err
	}
	return tx.Commit()
}

const quotaStatus = `CASE WHEN NOT enabled THEN 'disabled' WHEN NOT quota_allowed OR quota_limit_reached THEN 'unavailable' WHEN primary_used_percent>=quota_threshold_percent OR secondary_used_percent>=quota_threshold_percent THEN 'draining' ELSE 'active' END`

func (h handler) rotate(ctx context.Context, m managed, proxy any) error {
	// A lost refresh reply must not cause the previous refresh token to be sent again.
	res, err := h.db.ExecContext(ctx, `UPDATE codex_oauth_credentials SET reauth_required=true,runtime_status='unavailable',last_error_code='refresh_uncertain',last_error_summary=NULL,updated_at=`+h.now()+` WHERE channel_id=$1 AND refresh_generation=$2 AND proxy_id IS NOT DISTINCT FROM $3 AND plugin_id='codex' AND enabled AND NOT reauth_required AND deleted_at IS NULL`, m.id, m.generation, m.proxy)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	var tokens struct {
		ID      *string `json:"id_token"`
		Access  *string `json:"access_token"`
		Refresh *string `json:"refresh_token"`
	}
	dispatch, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer stop()
	err = h.child.ControlProxy(dispatch, "oauth.refresh/v1", map[string]string{"refresh_token": m.refresh}, proxy, &tokens)
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err != nil {
		if errors.Is(err, connector.ErrUnavailable) {
			// Only a definite pre-dispatch failure permits retrying the same token.
			_, recoveryErr := h.db.ExecContext(save, `UPDATE codex_oauth_credentials SET reauth_required=false,last_error_code='refresh_unavailable',runtime_status=`+quotaStatus+`,updated_at=`+h.now()+` WHERE channel_id=$1 AND refresh_generation=$2 AND plugin_id='codex' AND deleted_at IS NULL AND reauth_required AND last_error_code='refresh_uncertain'`, m.id, m.generation)
			return errors.Join(err, recoveryErr)
		}
		return err
	}
	if tokens.Access == nil && tokens.ID == nil && tokens.Refresh == nil {
		return connector.ErrProtocol
	}
	for _, v := range []*string{tokens.Access, tokens.Refresh, tokens.ID} {
		if v != nil && (strings.TrimSpace(*v) == "" || strings.ContainsAny(*v, "\r\n\x00")) {
			return connector.ErrProtocol
		}
	}
	var v credential
	var expiry any
	var fedramp *bool
	if tokens.ID != nil {
		if err = h.child.ControlProxy(save, "parse_identity", map[string]string{"token": *tokens.ID}, nil, &v.Identity); err != nil {
			return err
		}
		if (v.Identity.Account == nil && v.Identity.User == nil) || changed(m.account, v.Identity.Account) || changed(m.user, v.Identity.User) {
			return errConflict
		}
		fedramp = &v.Identity.Fedramp
	}
	if tokens.Access != nil {
		if err = h.child.ControlProxy(save, "parse_expiration", map[string]string{"token": *tokens.Access}, nil, &v.Expiry); err != nil {
			return err
		}
		if v.Expiry != nil {
			expiry = h.stamp(*v.Expiry)
		}
	}
	res, err = h.db.ExecContext(save, `UPDATE codex_oauth_credentials SET id_token=coalesce($1,id_token),access_token=coalesce($2,access_token),refresh_token=coalesce($3,refresh_token),access_token_expires_at=CASE WHEN $4 THEN $5 ELSE access_token_expires_at END,last_refreshed_at=$6,updated_at=`+h.now()+`,refresh_generation=refresh_generation+1,reauth_required=false,last_error_code=NULL,last_error_summary=NULL,
 email=coalesce($7,email),account_id=coalesce($8,account_id),user_id=coalesce($9,user_id),plan_type=coalesce($10,plan_type),is_fedramp=coalesce($11,is_fedramp),runtime_status=`+quotaStatus+`
 WHERE channel_id=$12 AND refresh_generation=$13 AND plugin_id='codex' AND reauth_required AND deleted_at IS NULL AND last_error_code='refresh_uncertain'`, tokens.ID, tokens.Access, tokens.Refresh, tokens.Access != nil, expiry, h.stamp(time.Now()), v.Identity.Email, v.Identity.Account, v.Identity.User, v.Identity.Plan, fedramp, m.id, m.generation)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	return nil
}
func changed(before, after *string) bool { return before != nil && after != nil && *before != *after }
func Run(ctx context.Context, db *sql.DB, sqlite bool, client *connector.Client, reload func(context.Context) error) {
	h := handler{db: db, sqlite: sqlite, child: client, reload: reload}
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-timer.C:
			if err := h.tick(ctx, now); err != nil && ctx.Err() == nil {
				slog.Warn("credential maintenance incomplete")
			}
		}
	}
}
func (h handler) tick(ctx context.Context, now time.Time) error {
	rows, err := h.db.QueryContext(ctx, `SELECT channel_id,refresh_generation,CASE WHEN access_token_expires_at IS NULL THEN last_refreshed_at<=$1 ELSE access_token_expires_at<=$2 END,quota_checked_at IS NULL OR quota_checked_at<=$3 FROM codex_oauth_credentials c WHERE enabled AND NOT reauth_required AND plugin_id='codex' AND deleted_at IS NULL AND runtime_status!='disabled' AND EXISTS(SELECT 1 FROM upstream_credentials u WHERE u.id=c.channel_id AND u.enabled AND u.deleted_at IS NULL AND u.connector_kind='codex' AND u.kind='codex_oauth')`, h.stamp(now.Add(-8*24*time.Hour)), h.stamp(now.Add(5*time.Minute)), h.stamp(now.Add(-15*time.Minute)))
	if err != nil {
		return err
	}
	defer rows.Close()
	type item struct {
		id             uuid.UUID
		gen            int64
		refresh, quota bool
	}
	var due []item
	for rows.Next() {
		var x item
		if err = rows.Scan(&x.id, &x.gen, &x.refresh, &x.quota); err != nil {
			return err
		}
		if x.refresh || x.quota {
			due = append(due, x)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var first error
	for _, x := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if x.refresh {
			if _, err = h.execute(ctx, x.id, "refresh", "", x.gen); err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			x.gen++
		}
		if x.quota {
			if _, err = h.execute(ctx, x.id, "quota", "", x.gen); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}
