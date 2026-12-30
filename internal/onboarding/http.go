package onboarding

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/catalog"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/discovery"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/topology"
)

type request struct {
	Model struct {
		Existing *struct {
			ID      string    `json:"id"`
			Updated time.Time `json:"updated_at"`
		} `json:"existing"`
		Create  json.RawMessage `json:"create"`
		Catalog json.RawMessage `json:"catalog"`
	} `json:"model"`
	Operations []operation `json:"operations"`
}
type operation struct {
	Name       string          `json:"operation"`
	Version    json.RawMessage `json:"rule_updated_at"`
	Candidates []candidate     `json:"candidates"`
}
type candidate struct {
	ID       string    `json:"capability_id"`
	Updated  time.Time `json:"updated_at"`
	Model    string    `json:"upstream_model"`
	Priority *int32    `json:"priority"`
	Register *bool     `json:"register_model"`
}

func (in *request) valid() bool {
	choices := 0
	if e := in.Model.Existing; e != nil {
		id, err := uuid.Parse(e.ID)
		if err != nil || e.Updated.IsZero() {
			return false
		}
		e.ID = id.String()
		choices++
	}
	for _, raw := range []json.RawMessage{in.Model.Create, in.Model.Catalog} {
		if raw != nil {
			if raw[0] != '{' {
				return false
			}
			choices++
		}
	}
	if choices != 1 || len(in.Operations) == 0 || len(in.Operations) > 6 {
		return false
	}
	versions := map[string]time.Time{}
	seen := map[string]bool{}
	total := 0
	for _, op := range in.Operations {
		switch op.Name {
		case "chat_completion", "responses", "responses-ws", "web_search", "images_generation", "images_edit", "anthropic_messages", "gemini_generate_content":
		default:
			return false
		}
		var version *time.Time
		total += len(op.Candidates)
		if seen[op.Name] || json.Unmarshal(op.Version, &version) != nil || len(op.Candidates) == 0 || total > 100 {
			return false
		}
		seen[op.Name] = true
		type key struct {
			id, model string
			priority  int32
		}
		pairs := map[key]bool{}
		for i := range op.Candidates {
			target := &op.Candidates[i]
			id, err := uuid.Parse(target.ID)
			if err != nil || target.Updated.IsZero() || target.Priority == nil || *target.Priority < 0 || target.Register == nil || strings.TrimSpace(target.Model) == "" || strings.ContainsRune(target.Model, 0) || utf8.RuneCountInString(target.Model) > 300 {
				return false
			}
			target.ID = id.String()
			k := key{target.ID, target.Model, *target.Priority}
			if pairs[k] {
				return false
			}
			pairs[k] = true
			if prior, ok := versions[target.ID]; ok && !prior.Equal(target.Updated) {
				return false
			}
			versions[target.ID] = target.Updated
		}
	}
	return true
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	handle := func(w http.ResponseWriter, r *http.Request) {
		reject := func(status int) {
			consolehttp.Error(w, status, http.StatusText(status))
		}
		user, admitted := auth.RequireAdmin(w, r, svc.Authenticate)
		if !admitted {
			return
		}

		ctx := r.Context()
		if r.Method != "POST" {
			id, err := uuid.Parse(r.PathValue("id"))
			if err != nil {
				reject(422)
				return
			}
			value, tag, err := workspace(ctx, db, sqlite, id.String())
			if errors.Is(err, sql.ErrNoRows) {
				reject(404)
				return
			}
			if err != nil {
				reject(500)
				return
			}
			w.Header().Set("ETag", tag)
			consolehttp.Write(w, 200, value)
			return
		}
		var in request
		if !consolehttp.Read(w, r, consolehttp.ConsoleLimitOnly, &in) {
			return
		}
		var err error
		if !in.valid() {
			reject(422)
			return
		}
		if in.Model.Catalog != nil {
			in.Model.Create, err = discovery.ResolveNew(ctx, db, in.Model.Catalog)
			switch {
			case errors.Is(err, discovery.ErrConflict):
				reject(409)
				return
			case errors.Is(err, discovery.ErrInvalid):
				reject(422)
				return
			case errors.Is(err, discovery.ErrUpstream):
				reject(502)
				return
			case err != nil:
				reject(500)
				return
			}
		}
		id, err := apply(ctx, db, sqlite, user, in)
		if err != nil {

			switch {
			case errors.Is(err, catalog.ErrConflict) || errors.Is(err, sql.ErrNoRows) || store.IsConflict(err):
				reject(409)
			case errors.Is(err, catalog.ErrInvalid), errors.Is(err, routing.ErrInvalidConfig):
				reject(422)
			case errors.Is(err, auth.ErrForbidden):
				reject(403)
			default:
				reject(500)
			}
			return
		}
		if reload != nil {
			publish, cancel := routing.CompletionContext(ctx, 30*time.Second)
			defer cancel()
			if reload(publish) != nil {
				consolehttp.Write(w, 503, map[string]string{"model_id": id, "error": "onboarding committed but reload failed"})
				return
			}
		}
		consolehttp.Write(w, 200, map[string]string{"model_id": id})
	}
	m.HandleFunc("GET /console/v1/models/{id}/workspace", handle)
	m.HandleFunc("POST /console/v1/models/onboarding", handle)
}

func workspace(ctx context.Context, db *sql.DB, sqlite bool, id string) (map[string]any, string, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if !sqlite {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	model, err := catalog.ModelTx(ctx, tx, id, false)
	if err != nil {
		return nil, "", err
	}
	updated, err := time.Parse(time.RFC3339Nano, model.Updated)
	if err != nil {
		return nil, "", err
	}
	tag := `"` + updated.UTC().Format(consolehttp.Micros) + `"`
	profile, rules, err := topology.ModelWorkspaceTx(ctx, tx, sqlite, id)
	if err != nil {
		return nil, "", err
	}
	return map[string]any{"model": model, "model_etag": tag, "profile": profile, "operation_rules": rules}, tag, nil
}
