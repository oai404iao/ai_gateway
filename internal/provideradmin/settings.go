package provideradmin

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
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type values = map[string]json.RawMessage
type input struct {
	Schema int    `json:"schema_version"`
	Values values `json:"values"`
}
type descriptor struct {
	Schema   int               `json:"schema_version"`
	Title    map[string]string `json:"title"`
	Fields   []object          `json:"fields"`
	Defaults values            `json:"defaults"`
}
type view struct {
	input
	ID          string     `json:"provider"`
	Unpublished bool       `json:"reload_failed,omitempty"`
	Revision    int64      `json:"revision"`
	Descriptor  descriptor `json:"descriptor"`
}

func (v view) tag() string { return fmt.Sprintf(`"%s-%d-%d"`, v.ID, v.Revision, v.Schema) }

type settingsPanel struct {
	provider.SettingsValidator
	provider.Descriptor
}

func (p settingsPanel) describe() (descriptor, error) {
	var v values
	if err := json.Unmarshal(p.DefaultSettings(), &v); err != nil {
		return descriptor{}, err
	}
	d := descriptor{Schema: 1, Title: map[string]string{"zh-CN": p.DisplayName + " 设置", "en": p.DisplayName + " settings"}, Defaults: v, Fields: []object{}}
	if p.ID != "codex" {
		return d, nil
	}

	field := func(key, zh, en string, max int) object {
		return object{"key": key, "label": object{"zh-CN": zh, "en": en}, "required": true, "type": "string", "max_length": max}
	}
	d.Fields = []object{
		field("workspace_path", "合成工作区路径", "Synthetic workspace path", 1024),
		field("git_remote_url", "合成 Git 地址", "Synthetic Git origin", 2048),
		field("originator", "来源标识", "Originator", 256),
		field("client_version", "客户端版本", "Client version", 128),
		field("user_agent", "User-Agent", "User-Agent", 1024),
	}
	return d, nil
}
func (h *handler) current(ctx context.Context, panel settingsPanel) (*view, error) {
	desc, err := panel.describe()
	if err != nil {
		return nil, err
	}
	v := view{ID: panel.ID, Descriptor: desc, Unpublished: h.unpublished}
	var raw []byte
	err = h.db.QueryRowContext(ctx, `SELECT schema_version,settings_value,revision FROM provider_settings WHERE provider_kind=$1`, panel.ID).Scan(&v.Schema, &raw, &v.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		v.Schema = v.Descriptor.Schema
		v.Values = v.Descriptor.Defaults
		return &v, nil
	}
	if err != nil {
		return nil, err
	}
	if v.Schema != v.Descriptor.Schema {
		return nil, errors.New("invalid settings schema")
	}
	if err := panel.ValidateSettings(raw); err != nil {
		return nil, err
	}
	return &v, json.Unmarshal(raw, &v.Values)
}
func (h *handler) update(w http.ResponseWriter, r *http.Request, p auth.Principal, panel settingsPanel) {
	var in input
	if !consolehttp.Read(w, r, 128<<10, &in) {
		return
	}
	if len(r.Header.Values("X-Provider-Authorization")) != 1 || !h.grants.consume(r.Header.Get("X-Provider-Authorization"), p) {
		consolehttp.Error(w, 401, "unauthorized")
		return
	}
	raw, err := json.Marshal(in.Values)
	if err != nil || len(raw) > 65536 || in.Values == nil || len(in.Values) > 64 || len(r.Header.Values("If-Match")) != 1 {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	h.save.Lock()
	defer h.save.Unlock()
	ctx := r.Context()
	current, err := h.current(ctx, panel)
	if err != nil {
		consolehttp.Error(w, 500, "Console operation failed")
		return
	}
	if current == nil || h.reload == nil {
		consolehttp.Error(w, 503, "provider_unavailable")
		return
	}
	if r.Header.Get("If-Match") != current.tag() {
		consolehttp.Error(w, 409, "conflict")
		return
	}
	if in.Schema != current.Schema || len(current.Descriptor.Fields) > 0 && len(in.Values) != len(current.Descriptor.Fields) {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	for _, field := range current.Descriptor.Fields {
		k := field["key"].(string)
		if _, ok := in.Values[k]; !ok {
			consolehttp.Error(w, 422, "request rejected")
			return
		}
	}
	if err = panel.ValidateSettings(raw); err != nil {
		consolehttp.Error(w, 422, "request rejected")
		return
	}
	result, err := h.persist(ctx, p, current, raw)
	switch {
	case errors.Is(err, auth.ErrForbidden):
		consolehttp.Error(w, 403, "forbidden")
		return
	case errors.Is(err, sql.ErrNoRows):
		consolehttp.Error(w, 409, "conflict")
		return
	case err != nil:
		consolehttp.Error(w, 500, "Console operation failed")
		return
	}
	reload, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if err = h.reload(reload); err != nil {
		h.unpublished = true
		consolehttp.Error(w, 503, "settings_committed_reload_failed")
		return
	}
	h.unpublished = false
	consolehttp.Write(w, 200, result)
}

func (h *handler) persist(ctx context.Context, p auth.Principal, current *view, raw []byte) (object, error) {
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, h.db, nil)
	if err != nil {
		return nil, err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	now := "now()"
	if h.sqlite {
		now = "ag_now()"
	}
	if err := auth.CheckAdmin(ctx, tx, h.sqlite, p, auth.UpdateAdmin); err != nil {
		return nil, err
	}
	var rev int64
	if current.Revision == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO provider_settings(provider_kind,schema_version,settings_value) VALUES($1,$2,$3) ON CONFLICT(provider_kind) DO NOTHING RETURNING revision`, current.ID, current.Schema, string(raw)).Scan(&rev)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE provider_settings SET settings_value=$1,revision=revision+1,updated_at=`+now+` WHERE revision=$2 AND schema_version=$3 AND provider_kind=$4 RETURNING revision`, string(raw), current.Revision, current.Schema, current.ID).Scan(&rev)
	}
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte("ai-gateway/provider/" + current.ID))
	id := uuid.UUID(digest[:16]).String()
	correlation := uuid.NewString()
	revisionView := func(revision int64) string {
		b, _ := json.Marshal(object{"provider_kind": current.ID, "schema_version": current.Schema, "revision": revision})
		return string(b)
	}
	err = audit.Insert(ctx, tx, audit.Entry{
		Actor:  audit.User(p.UserID, p.Role),
		Action: "update", ObjectType: "provider", ObjectID: id,
		CorrelationID: correlation,
		Before:        revisionView(current.Revision), After: revisionView(rev),
	})
	if err != nil {
		return nil, err
	}
	return object{"id": id, "correlation_id": correlation}, routing.Commit(ctx, write)
}
