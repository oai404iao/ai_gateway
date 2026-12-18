package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

var errConflict = errors.New("credential conflict")

type existing struct {
	id, revision, label, scope string
	generation                 int64
}

func (h handler) lookup(ctx context.Context, tx *sql.Tx, c credential) (existing, error) {
	lock := " FOR UPDATE OF c,u"
	if h.sqlite {
		lock = ""
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.channel_id,u.revision,c.label,u.allowed_base_urls,c.refresh_generation,c.user_id,c.email
 FROM codex_oauth_credentials c JOIN upstream_credentials u ON c.channel_id=u.id
 WHERE c.plugin_id='codex' AND c.account_id IS NOT DISTINCT FROM $1 AND c.deleted_at IS NULL
 AND u.deleted_at IS NULL AND u.kind='codex_oauth' AND u.connector_kind='codex' ORDER BY c.channel_id`+lock, c.Identity.Account)
	if err != nil {
		return existing{}, err
	}
	defer rows.Close()
	var exact, legacy []existing
	user, email := c.Identity.User, c.Identity.Email
	for rows.Next() {
		var row existing
		var uid, mail *string
		if err := rows.Scan(&row.id, &row.revision, &row.label, &row.scope, &row.generation, &uid, &mail); err != nil {
			return existing{}, err
		}
		if (user == nil && uid == nil) || (user != nil && uid != nil && *user == *uid) {
			exact = append(exact, row)
		}
		if email != nil && mail != nil && strings.EqualFold(*email, *mail) && (user == nil || uid == nil) {
			legacy = append(legacy, row)
		}
	}
	if err := rows.Err(); err != nil {
		return existing{}, err
	}
	matches := exact
	if email != nil && (len(exact) == 0 || user == nil && c.Identity.Account != nil) {
		matches = legacy
	}
	if len(matches) == 0 {
		return existing{}, nil
	}
	if len(matches) != 1 {
		return existing{}, errConflict
	}
	var allowed []string
	if json.Unmarshal([]byte(matches[0].scope), &allowed) != nil || !slices.Contains(allowed, c.Base) {
		return existing{}, errConflict
	}
	return matches[0], nil
}

func (h handler) persist(ctx context.Context, p auth.Principal, flowID string, c credential) (string, string, string, error) {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", "", err
	}
	defer tx.Rollback()
	lock := ""
	if !h.sqlite {
		// Serialize identity lookup and insert even when no matching credential exists yet.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(5270932423974)`); err != nil {
			return "", "", "", err
		}
		lock = " FOR SHARE OF u,s"
	}
	var live int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users u JOIN user_sessions s ON u.id=s.user_id JOIN codex_oauth_flows f ON f.actor_user_id=u.id
 WHERE u.id=$1 AND s.id=$2 AND u.auth_version=$3 AND f.id=$4 AND f.plugin_id='codex' AND f.completed_at IS NOT NULL
 AND u.role='admin' AND u.status='active' AND NOT u.password_change_required AND u.deleted_at IS NULL
 AND s.revoked_at IS NULL AND s.purpose='normal' AND s.expires_at>`+h.now()+`
 AND (f.proxy_id IS NULL OR EXISTS(SELECT 1 FROM proxies WHERE id=f.proxy_id AND enabled))`+lock, p.UserID, p.SessionID, p.AuthVersion, flowID).Scan(&live)
	if err != nil {
		return "", "", "", errConflict
	}
	before, err := h.lookup(ctx, tx, c)
	if err != nil {
		return "", "", "", err
	}
	id, action := before.id, "update"
	if id == "" {
		id = uuid.NewString()
		action = "create"
	}
	if err = h.save(ctx, tx, c, before, id, flowID); err != nil {
		return "", "", "", err
	}
	previous := map[string]any{}
	if action == "update" {
		previous["label"] = before.label
		previous["refresh_generation"] = before.generation
	}
	old, _ := json.Marshal(previous)
	after, _ := json.Marshal(map[string]any{"label": c.Label, "enabled": true, "plugin_id": "codex", "quota_threshold_percent": c.Threshold, "proxy_id": c.Proxy})
	correlation := uuid.NewString()
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id) VALUES($1,$2,'user','admin',$3,'codex_oauth_credential',$4,$5,$6,$7)`, uuid.NewString(), p.UserID, action, id, string(old), string(after), correlation)
	if err != nil {
		return "", "", "", err
	}
	return id, action, correlation, tx.Commit()
}

func (h handler) save(ctx context.Context, tx *sql.Tx, c credential, before existing, id, flowID string) error {
	models, _ := json.Marshal(c.Models)
	var expiry any
	if c.Expiry != nil {
		expiry = h.stamp(*c.Expiry)
	}
	args := []any{c.Label, c.Proxy, c.Identity.Email, c.Identity.Plan, c.Identity.Fedramp, c.Tokens.ID, c.Tokens.Access, c.Tokens.Refresh, expiry, c.Threshold, string(models), c.Identity.User, id}
	if before.id == "" {
		scope, _ := json.Marshal([]string{c.Base})
		if _, err := tx.ExecContext(ctx, `INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,connector_kind) VALUES($1,$2,'codex_oauth',$3,'codex')`, id, c.Label, string(scope)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO codex_oauth_credentials(label,proxy_id,email,plan_type,is_fedramp,id_token,access_token,refresh_token,access_token_expires_at,quota_threshold_percent,available_models,user_id,channel_id,account_id,last_refreshed_at,plugin_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,`+h.now()+`,'codex')`, append(args, c.Identity.Account)...)
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE upstream_credentials SET name=$1,revision=$2,enabled=true,updated_at=`+h.now()+` WHERE id=$3 AND revision=$4 AND deleted_at IS NULL`, c.Label, uuid.NewString(), id, before.revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	res, err = tx.ExecContext(ctx, `UPDATE codex_oauth_credentials SET label=$1,proxy_id=$2,email=$3,plan_type=$4,is_fedramp=$5,id_token=$6,access_token=$7,refresh_token=$8,access_token_expires_at=$9,quota_threshold_percent=CAST($10 AS SMALLINT),available_models=$11,user_id=COALESCE($12,user_id),
 updated_at=`+h.now()+`,last_refreshed_at=`+h.now()+`,enabled=true,reauth_required=false,last_error_code=NULL,last_error_summary=NULL,refresh_generation=refresh_generation+1,
 runtime_status=CASE WHEN NOT quota_allowed OR quota_limit_reached THEN 'unavailable' WHEN primary_used_percent >= CAST($10 AS SMALLINT) OR secondary_used_percent >= CAST($10 AS SMALLINT) THEN 'draining' ELSE 'active' END
 WHERE channel_id=$13 AND refresh_generation=$14 AND deleted_at IS NULL AND last_refreshed_at <= (SELECT created_at FROM codex_oauth_flows WHERE id=$15)`, append(args, before.generation, flowID)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	return nil
}
