package pluginadmin

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

type plugin struct {
	ID            string  `json:"id"`
	BuiltIn       bool    `json:"built_in"`
	SupportsOAuth bool    `json:"supports_host_oauth"`
	Enabled       bool    `json:"enabled"`
	Revision      int64   `json:"revision"`
	Digest        *string `json:"artifact_digest"`
	Version       *string `json:"version"`
	Status        string  `json:"status"`
	Artifacts     []any   `json:"artifacts"`
	Error         *string `json:"error_code"`
}

func (p plugin) tag() string {
	digest := "none"
	if p.Digest != nil {
		digest = *p.Digest
	}
	return fmt.Sprintf(`"plugin-%d-%s"`, p.Revision, digest)
}

type values = map[string]json.RawMessage
type input struct {
	Schema int    `json:"schema_version"`
	Values values `json:"values"`
}
type descriptor struct {
	Schema   int               `json:"schema_version"`
	Title    map[string]string `json:"title"`
	Fields   []json.RawMessage `json:"fields"`
	Defaults values            `json:"defaults"`
}
type view struct {
	input
	ID         string     `json:"plugin_id"`
	Digest     string     `json:"artifact_digest"`
	Revision   int64      `json:"revision"`
	Descriptor descriptor `json:"descriptor"`
}

func (v view) tag() string { return fmt.Sprintf(`"settings-%d-%d-%s"`, v.Revision, v.Schema, v.Digest) }

func (h *handler) validate(ctx context.Context, in input) (bool, error) {
	var result struct {
		Valid bool `json:"valid"`
	}
	if err := h.child.Control(ctx, "settings.validate/v1", in, &result); err != nil {
		return false, err
	}
	if !result.Valid {
		return false, nil
	}
	var compiled struct {
		Config values `json:"config"`
	}
	if err := h.child.Control(ctx, "settings.compile/v1", in, &compiled); err != nil {
		return false, err
	}
	return compiled.Config != nil, nil
}

func (h *handler) current(ctx context.Context) (plugin, *view, error) {
	digest := h.child.Digest()
	code := "plugin_unavailable"
	p := plugin{ID: "codex", Enabled: true, Digest: &digest, Status: "unavailable", Artifacts: []any{}, Error: &code}
	v := view{ID: p.ID, Digest: digest}
	var raw []byte
	err := h.db.QueryRowContext(ctx, `SELECT schema_version,settings_value,revision FROM plugin_settings WHERE plugin_id='codex'`).Scan(&v.Schema, &raw, &p.Revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, nil, err
	}
	v.Revision = p.Revision
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err = h.child.Control(ctx, "settings.describe/v1", object{}, &v.Descriptor); err != nil || v.Descriptor.Schema != 1 || v.Descriptor.Defaults == nil || len(v.Descriptor.Fields) > 64 {
		return p, nil, nil
	}
	if p.Revision == 0 {
		v.Schema = v.Descriptor.Schema
		v.Values = v.Descriptor.Defaults
	} else if v.Schema != v.Descriptor.Schema || json.Unmarshal(raw, &v.Values) != nil {
		code = "invalid_settings"
		return p, nil, nil
	}
	ok, err := h.validate(ctx, v.input)
	if err != nil {
		return p, nil, nil
	}
	if !ok {
		code = "invalid_settings"
		return p, nil, nil
	}
	if h.unpublished {
		code = "reload_failed"
		return p, &v, nil
	}
	p.SupportsOAuth = true
	p.Status = "active"
	p.Error = nil
	return p, &v, nil
}

func (h *handler) update(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in input
	if !decode(w, r, 128<<10, &in) {
		return
	}
	if len(r.Header.Values("X-Plugin-Authorization")) != 1 || !h.grants.consume(r.Header.Get("X-Plugin-Authorization"), p) {
		reject(w, 401, "unauthorized")
		return
	}
	raw, err := json.Marshal(in.Values)
	if err != nil || len(raw) > 65536 || in.Values == nil || len(in.Values) > 64 || len(r.Header.Values("If-Match")) != 1 {
		reject(w, 422, "request rejected")
		return
	}
	h.save.Lock()
	defer h.save.Unlock()
	ctx := r.Context()
	_, current, err := h.current(ctx)
	if err != nil || current == nil || h.reload == nil {
		reject(w, 503, "plugin_unavailable")
		return
	}
	if r.Header.Get("If-Match") != current.tag() {
		reject(w, 409, "conflict")
		return
	}
	if in.Schema != current.Schema {
		reject(w, 422, "request rejected")
		return
	}
	validation, cancel := context.WithTimeout(ctx, 5*time.Second)
	ok, err := h.validate(validation, in)
	cancel()
	if err != nil {
		reject(w, 503, "plugin_unavailable")
		return
	}
	if !ok {
		reject(w, 422, "request rejected")
		return
	}
	result, err := h.persist(ctx, p, current, raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		reject(w, 409, "conflict")
		return
	case err != nil:
		reject(w, 500, "Console operation failed")
		return
	}
	reload, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err = h.reload(reload); err != nil {
		h.unpublished = true
		reject(w, 503, "settings_committed_reload_failed")
		return
	}
	h.unpublished = false
	write(w, 200, result)
}

func (h *handler) persist(ctx context.Context, p auth.Principal, current *view, raw []byte) (object, error) {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now, lock := "now()", " FOR UPDATE OF u,s"
	if h.sqlite {
		now, lock = "ag_now()", ""
	}
	var active int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users u JOIN user_sessions s ON s.user_id=u.id WHERE u.id=$1 AND s.id=$2 AND u.auth_version=$3 AND u.role='admin' AND u.status='active' AND NOT u.password_change_required AND u.deleted_at IS NULL AND s.purpose='normal' AND s.revoked_at IS NULL AND s.expires_at>`+now+lock, p.UserID, p.SessionID, p.AuthVersion).Scan(&active)
	if err != nil {
		return nil, err
	}
	var rev int64
	if current.Revision == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO plugin_settings(plugin_id,schema_version,settings_value) VALUES('codex',$1,$2) ON CONFLICT(plugin_id) DO NOTHING RETURNING revision`, current.Schema, string(raw)).Scan(&rev)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE plugin_settings SET settings_value=$1,revision=revision+1,updated_at=`+now+` WHERE plugin_id='codex' AND revision=$2 AND schema_version=$3 RETURNING revision`, string(raw), current.Revision, current.Schema).Scan(&rev)
	}
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte("ai-gateway/plugin/codex"))
	id := uuid.UUID(digest[:16]).String()
	correlation := uuid.NewString()
	audit := func(revision int64) string {
		b, _ := json.Marshal(object{"plugin_id": "codex", "artifact_digest": current.Digest, "schema_version": current.Schema, "revision": revision})
		return string(b)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(id,actor_user_id,actor_type,actor_role,action,object_type,object_id,before_redacted,after_redacted,correlation_id) VALUES($1,$2,'user','admin','update','plugin',$3,$4,$5,$6)`, uuid.NewString(), p.UserID, id, audit(current.Revision), audit(rev), correlation)
	if err != nil {
		return nil, err
	}
	return object{"id": id, "correlation_id": correlation}, tx.Commit()
}
