package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

var errConflict = errors.New("credential conflict")

type existing struct {
	networkPolicy
	id, revision, label, scope string
	generation                 int64
	enabled                    bool
	user                       *string
}

func (h handler) lookup(ctx context.Context, tx *sql.Tx, c credential) (existing, error) {
	if c.Identity.Account == nil && c.Identity.User == nil {
		return existing{}, nil
	}
	lock := " FOR UPDATE OF c,u"
	if h.sqlite {
		lock = ""
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.credential_id,u.revision,c.label,u.allowed_base_urls,c.refresh_generation,c.user_id,c.email,u.enabled,u.proxy_id,u.transport_kind
 FROM oauth_credentials c JOIN upstream_credentials u ON c.credential_id=u.id
 WHERE c.account_id IS NOT DISTINCT FROM $1 AND c.provider_kind=$2 AND c.deleted_at IS NULL
 AND u.deleted_at IS NULL AND u.kind='oauth' AND u.provider_kind=c.provider_kind ORDER BY c.credential_id`+lock, c.Identity.Account, c.Kind)
	if err != nil {
		return existing{}, err
	}
	defer rows.Close()
	var records []existing
	var candidates []maintenance.IdentityCandidate
	for rows.Next() {
		var row existing
		var email *string
		if err := rows.Scan(&row.id, &row.revision, &row.label, &row.scope, &row.generation, &row.user, &email, &row.enabled, &row.Proxy, &row.Transport); err != nil {
			return existing{}, err
		}
		records = append(records, row)
		candidates = append(candidates, maintenance.IdentityCandidate{User: row.user, Email: email})
	}
	if err := rows.Err(); err != nil {
		return existing{}, err
	}
	index, err := maintenance.IdentityMatch(c.Identity.User, c.Identity.Email, candidates)
	if err != nil {
		return existing{}, errConflict
	}
	if index < 0 {
		return existing{}, nil
	}
	match := records[index]
	var allowed []string
	if json.Unmarshal([]byte(match.scope), &allowed) != nil || !slices.Contains(allowed, c.Base) {
		return existing{}, errConflict
	}
	return match, nil
}

func (h handler) persist(ctx context.Context, p auth.Principal, flowID string, c credential) (string, string, string, error) {
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, h.db, nil)
	if err != nil {
		return "", "", "", err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	if !h.sqlite {
		// Serialize identity lookup and insert even when no matching credential exists yet.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(5270932423974)`); err != nil {
			return "", "", "", err
		}
	}
	if err := auth.CheckAdmin(ctx, tx, h.sqlite, p, auth.ShareAdmin); err != nil {
		return "", "", "", err
	}
	var live int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM oauth_flows f WHERE f.actor_user_id=$1 AND f.id=$2 AND f.provider_kind=$3 AND f.completed_at IS NOT NULL
 AND (f.proxy_id IS NULL OR EXISTS(SELECT 1 FROM proxies WHERE id=f.proxy_id AND enabled))`, p.UserID, flowID, c.Kind).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", errConflict
	}
	if err != nil {
		return "", "", "", err
	}
	before, err := h.lookup(ctx, tx, c)
	if err != nil {
		return "", "", "", err
	}
	id, action := before.id, "update"
	if id == "" {
		id = uuid.NewString()
		action = "create"
	} else if before.user != nil && c.Identity.User == nil {
		impl, _ := builtin.From(ctx).Lookup(c.Kind)
		c.Tokens, err = provider.MergeIdentity(impl.Provider(), provider.Identity{Account: c.Identity.Account, User: before.user}, c.Tokens)
		if err != nil {
			return "", "", "", errConflict
		}
	}
	if c.Proxy == nil {
		c.Proxy = before.Proxy
	}
	if c.Transport == nil {
		c.Transport = before.Transport
	}
	if err = h.save(ctx, tx, c, before, id, flowID); err != nil {
		return "", "", "", err
	}
	previous := map[string]any{}
	if action == "update" {
		previous["label"] = before.label
		previous["refresh_generation"] = before.generation
		previous["proxy_id"] = before.Proxy
		previous["transport_kind"] = before.Transport
	}
	old, _ := json.Marshal(previous)
	after, _ := json.Marshal(map[string]any{"label": c.Label, "enabled": action == "create" || before.enabled, "provider_kind": c.Kind, "quota_threshold_percent": c.Threshold, "proxy_id": c.Proxy, "transport_kind": c.Transport})
	correlation := uuid.NewString()
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(p.UserID, p.Role),
		Action: action, ObjectType: "oauth_credential", ObjectID: id,
		CorrelationID: correlation,
		Before:        string(old), After: string(after),
	})
	if err != nil {
		return "", "", "", err
	}
	return id, action, correlation, routing.Commit(ctx, write)
}

func (h handler) save(ctx context.Context, tx *sql.Tx, c credential, before existing, id, flowID string) error {
	models, _ := json.Marshal(c.Models)
	var expiry any
	if c.Expiry != nil {
		expiry = h.stamp(*c.Expiry)
	}
	args := []any{c.Label, c.Identity.Email, c.Identity.Plan, c.Tokens.ID, c.Tokens.Access, c.Tokens.Refresh, expiry, string(models), c.Identity.User, string(c.ProviderData), id, c.Kind}
	if before.id == "" {
		scope, _ := json.Marshal([]string{c.Base})
		mappingEnabled := c.Kind == "codex"
		if _, err := tx.ExecContext(ctx, `INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind,quota_threshold_percent,session_identity_mapping_enabled,proxy_id,transport_kind) VALUES($1,$2,'oauth',$3,$4,$5,$6,$7,$8)`, id, c.Label, string(scope), c.Kind, c.Threshold, mappingEnabled, c.Proxy, c.Transport); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oauth_credentials(label,email,plan_type,id_token,access_token,refresh_token,access_token_expires_at,available_models,user_id,provider_data,credential_id,provider_kind,account_id,last_refreshed_at)
 VALUES($1,$2,$3,coalesce($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13,`+h.now()+`)`, append(args, c.Identity.Account)...)
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE upstream_credentials SET name=$1,quota_threshold_percent=$2,proxy_id=$3,transport_kind=$4,revision=$5,updated_at=`+h.now()+` WHERE id=$6 AND revision=$7 AND deleted_at IS NULL`, c.Label, c.Threshold, c.Proxy, c.Transport, uuid.NewString(), id, before.revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	res, err = tx.ExecContext(ctx, `UPDATE oauth_credentials SET label=$1,email=$2,plan_type=$3,id_token=coalesce($4,''),access_token=$5,refresh_token=$6,access_token_expires_at=$7,available_models=$8,user_id=$9,provider_data=$10,
 updated_at=`+h.now()+`,last_refreshed_at=`+h.now()+`,refresh_state='idle',reauth_required=false,last_error_code=NULL,last_error_summary=NULL,refresh_generation=refresh_generation+1
 WHERE credential_id=$11 AND provider_kind=$12 AND refresh_generation=$13 AND deleted_at IS NULL AND last_refreshed_at <= (SELECT created_at FROM oauth_flows WHERE id=$14)`, append(args, before.generation, flowID)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	return nil
}
