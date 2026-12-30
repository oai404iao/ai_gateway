package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

type catalog struct {
	db     *sql.DB
	sqlite bool
	auth   *auth.Service
	reload func(context.Context) error
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	c := catalog{db, sqlite, svc, reload}
	m.HandleFunc("GET /console/v1/model-options", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.RequireSession(w, r, svc.Authenticate); ok {
			c.options(w, r)
		}
	})
	for _, route := range []string{"GET /console/v1/models", "GET /console/v1/models/{id}", "POST /console/v1/models", "PUT /console/v1/models/{id}", "DELETE /console/v1/models/{id}"} {
		m.HandleFunc(route, c.handle)
	}
}

func reject(w http.ResponseWriter, code int) {
	consolehttp.Error(w, code, http.StatusText(code))
}

func (c catalog) handle(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.RequireAdmin(w, r, c.auth.Authenticate)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if id != "" {
		u, e := uuid.Parse(id)
		if e != nil {
			reject(w, 422)
			return
		}
		id = u.String()
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		c.read(w, r, id)
		return
	}
	var version time.Time
	if id != "" {
		var matched bool
		version, matched = consolehttp.IfMatch(r)
		if !matched {
			reject(w, 422)
			return
		}
	}
	var input modelInput
	if r.Method != http.MethodDelete {
		raw, err := consolehttp.Body(r, consolehttp.ConsoleLimitOnly)
		if consolehttp.RequestError(w, err) {
			return
		}
		if input.decode(raw) != nil {
			reject(w, 422)
			return
		}
	}
	result, err := c.mutate(r.Context(), user, id, version, input, r.Method)
	if err != nil {

		switch {
		case errors.Is(err, auth.ErrForbidden):
			reject(w, 403)
		case store.IsConflict(err):
			reject(w, 409)
		case errors.Is(err, sql.ErrNoRows):
			reject(w, 404)
		case errors.Is(err, errConflict):
			reject(w, 409)
		case errors.Is(err, errInvalid), errors.Is(err, routing.ErrInvalidConfig):
			reject(w, 422)
		default:
			reject(w, 500)
		}
		return
	}
	if c.reload != nil {
		ctx, cancel := routing.CompletionContext(r.Context(), 30*time.Second)
		defer cancel()
		if c.reload(ctx) != nil {
			consolehttp.Write(w, 503, map[string]string{"error": "model saved but runtime reload failed", "id": result.ID, "correlation_id": result.Correlation})
			return
		}
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	consolehttp.Write(w, status, result)
}

func (c catalog) options(w http.ResponseWriter, r *http.Request) {
	rows, err := c.db.QueryContext(r.Context(), `SELECT source_model_id FROM models WHERE deleted_at IS NULL`)
	if err != nil {
		reject(w, 500)
		return
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var s string
		if rows.Scan(&s) != nil {
			reject(w, 500)
			return
		}
		names = append(names, s)
	}
	if rows.Err() != nil {
		reject(w, 500)
		return
	}
	slices.Sort(names)
	consolehttp.Write(w, 200, names)
}

type model struct {
	ID       string  `json:"id"`
	Source   string  `json:"source_model_id"`
	Name     string  `json:"display_name"`
	Provider *string `json:"provider_name"`
	Enabled  bool    `json:"enabled"`
	billing.Price
	Effective string          `json:"price_effective_at"`
	Advanced  json.RawMessage `json:"advanced_billing"`
	Synced    *string         `json:"last_synced_at"`
	Created   string          `json:"created_at"`
	Updated   string          `json:"updated_at"`
	Deleted   *string         `json:"deleted_at,omitempty"`
	DeletedBy *string         `json:"deleted_by,omitempty"`
}

const selectModel = `SELECT id,source_model_id,display_name,provider_name,enabled,price_unit_tokens,billing_mode,CAST(flat_unit_price AS TEXT),
 CAST(input_unit_price AS TEXT),CAST(cached_input_unit_price AS TEXT),CAST(cache_write_unit_price AS TEXT),CAST(output_unit_price AS TEXT),
 price_effective_at,advanced_billing,last_synced_at,created_at,updated_at,deleted_at,deleted_by FROM models`

func scan(row interface{ Scan(...any) error }) (model, error) {
	var m model
	var raw []byte
	err := row.Scan(&m.ID, &m.Source, &m.Name, &m.Provider, &m.Enabled, &m.Unit, &m.Mode, &m.FlatUnitPrice, &m.Input, &m.Cached, &m.CacheWrite, &m.Output, &m.Effective, &raw, &m.Synced, &m.Created, &m.Updated, &m.Deleted, &m.DeletedBy)
	if err != nil {
		return model{}, err
	}
	m.Advanced = raw
	m.Price, err = billing.EffectivePrice(m.Price)
	if err != nil {
		return model{}, err
	}
	for _, p := range []*string{&m.FlatUnitPrice, &m.Input, &m.Cached, &m.CacheWrite, &m.Output} {
		if *p == "0.000000000000" {
			*p = "0"
		}
	}
	return m, nil
}

func (c catalog) read(w http.ResponseWriter, r *http.Request, id string) {
	ctx := r.Context()
	if id != "" {
		m, err := scan(c.db.QueryRowContext(ctx, selectModel+` WHERE deleted_at IS NULL AND id=$1`, id))
		if errors.Is(err, sql.ErrNoRows) {
			reject(w, 404)
			return
		}
		if err != nil {
			reject(w, 500)
			return
		}
		updated, err := time.Parse(time.RFC3339Nano, m.Updated)
		if err != nil {
			reject(w, 500)
			return
		}
		w.Header().Set("ETag", `"`+updated.UTC().Format(consolehttp.Micros)+`"`)
		consolehttp.Write(w, 200, m)
		return
	}
	rows, err := c.db.QueryContext(ctx, selectModel+` WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		reject(w, 500)
		return
	}
	defer rows.Close()
	models := []model{}
	for rows.Next() {
		m, err := scan(rows)
		if err != nil {
			reject(w, 500)
			return
		}
		models = append(models, m)
	}
	if rows.Err() != nil {
		reject(w, 500)
		return
	}
	consolehttp.Write(w, 200, models)
}

type modelInput struct {
	Source     string          `json:"source_model_id"`
	Name       string          `json:"display_name"`
	Provider   *string         `json:"provider_name"`
	Enabled    *bool           `json:"enabled"`
	Mode       json.RawMessage `json:"billing_mode"`
	FlatUnit   json.RawMessage `json:"flat_unit_price"`
	Unit       int64           `json:"price_unit_tokens"`
	Input      json.Number     `json:"input_unit_price"`
	Cached     json.Number     `json:"cached_input_unit_price"`
	CacheWrite json.Number     `json:"cache_write_unit_price"`
	Output     json.Number     `json:"output_unit_price"`
	Effective  *time.Time      `json:"price_effective_at"`
	Advanced   json.RawMessage `json:"advanced_billing"`
	Payload    json.RawMessage `json:"source_payload"`
}

func (in *modelInput) decode(raw []byte) error {
	if bytes.Contains(raw, []byte(`\u0000`)) || !consolehttp.Decode(raw, in) || in.Enabled == nil || in.Effective == nil || in.Unit <= 0 || strings.TrimSpace(in.Source) == "" || strings.TrimSpace(in.Name) == "" || utf8.RuneCountInString(in.Source) > 300 || utf8.RuneCountInString(in.Name) > 300 || in.Provider != nil && utf8.RuneCountInString(*in.Provider) > 200 {
		return errInvalid
	}
	if bytes.Equal(in.Payload, []byte("null")) {
		in.Payload = nil
	}
	if bytes.Equal(in.Advanced, []byte("null")) {
		in.Advanced = nil
	} else if in.Advanced != nil {
		normalized, err := normalizeAdvanced(in.Advanced)
		if err != nil {
			return errInvalid
		}
		in.Advanced = normalized
	}
	if in.Payload != nil && in.Payload[0] != '{' {
		return errInvalid
	}
	return nil
}

func (in modelInput) price(old model) (billing.Price, error) {
	p := billing.Price{Input: in.Input.String(), Cached: in.Cached.String(), CacheWrite: in.CacheWrite.String(), Output: in.Output.String(), Unit: in.Unit}
	if in.Mode == nil {
		p.Mode = billing.NormalizeMode(old.Mode)
	} else if json.Unmarshal(in.Mode, &p.Mode) != nil || !billing.ValidMode(p.Mode) {
		return billing.Price{}, errInvalid
	}
	switch {
	case in.FlatUnit != nil:
		var flat json.Number
		if json.Unmarshal(in.FlatUnit, &flat) != nil || flat == "" {
			return billing.Price{}, errInvalid
		}
		p.FlatUnitPrice = flat.String()
	case p.Mode == old.Mode:
		p.FlatUnitPrice = old.FlatUnitPrice
	case p.Mode == billing.ModeToken:
		p.FlatUnitPrice = "0"
	default:
		return billing.Price{}, errInvalid
	}
	for _, field := range []*string{&p.FlatUnitPrice, &p.Input, &p.Cached, &p.CacheWrite, &p.Output} {
		s := *field
		if strings.Contains(s, ".") {
			s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
		}
		whole, frac, _ := strings.Cut(s, ".")
		if len(whole) > 12 || len(frac) > 12 {
			return billing.Price{}, errInvalid
		}
		*field = s
	}
	return p, nil
}
