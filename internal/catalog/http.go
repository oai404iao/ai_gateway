package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/billing"
)

const timestamp = "2006-01-02T15:04:05.000000Z"

type catalog struct {
	db     *sql.DB
	sqlite bool
	auth   *auth.Service
	reload func(context.Context) error
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error) {
	c := catalog{db, sqlite, svc, reload}
	for _, route := range []string{"GET /console/v1/model-options", "GET /console/v1/models", "GET /console/v1/models/{id}", "POST /console/v1/models", "PUT /console/v1/models/{id}", "DELETE /console/v1/models/{id}"} {
		m.HandleFunc(route, c.handle)
	}
}

func write(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func reject(w http.ResponseWriter, code int) {
	write(w, code, map[string]string{"error": http.StatusText(code)})
}

func (c catalog) handle(w http.ResponseWriter, r *http.Request) {
	user, err := c.auth.Authenticate(r)
	if err != nil {
		if errors.Is(err, auth.ErrPasswordChangeRequired) {
			reject(w, 403)
		} else {
			reject(w, 401)
		}
		return
	}
	if r.URL.Path == "/console/v1/model-options" {
		c.options(w, r)
		return
	}
	if user.Role != "admin" {
		reject(w, 403)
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
		tag := r.Header.Get("If-Match")
		if len(r.Header.Values("If-Match")) != 1 || !strings.HasPrefix(tag, `"`) || !strings.HasSuffix(tag, `Z"`) {
			reject(w, 422)
			return
		}
		version, err = time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
		if err != nil {
			reject(w, 422)
			return
		}
	}
	var input modelInput
	if r.Method != http.MethodDelete {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			reject(w, 415)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			reject(w, 413)
			return
		}
		if input.decode(raw) != nil {
			reject(w, 422)
			return
		}
	}
	result, err := c.mutate(r.Context(), user, id, version, input, r.Method)
	if err != nil {
		var pg interface{ SQLState() string }
		switch {
		case errors.As(err, &pg) && (pg.SQLState() == "40001" || pg.SQLState() == "23505"):
			reject(w, 409)
		case errors.Is(err, sql.ErrNoRows):
			reject(w, 404)
		case errors.Is(err, errConflict):
			reject(w, 409)
		case errors.Is(err, errInvalid):
			reject(w, 422)
		default:
			reject(w, 500)
		}
		return
	}
	if c.reload != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		defer cancel()
		if c.reload(ctx) != nil {
			write(w, 503, map[string]string{"error": "model saved but runtime reload failed", "id": result.ID, "correlation_id": result.Correlation})
			return
		}
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	write(w, status, result)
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
	write(w, 200, names)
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

const selectModel = `SELECT id,source_model_id,display_name,provider_name,enabled,price_unit_tokens,
 CAST(input_unit_price AS TEXT),CAST(cached_input_unit_price AS TEXT),CAST(cache_write_unit_price AS TEXT),CAST(output_unit_price AS TEXT),
 price_effective_at,advanced_billing,last_synced_at,created_at,updated_at,deleted_at,deleted_by FROM models`

func scan(row interface{ Scan(...any) error }) (model, error) {
	var m model
	var raw []byte
	err := row.Scan(&m.ID, &m.Source, &m.Name, &m.Provider, &m.Enabled, &m.Unit, &m.Input, &m.Cached, &m.CacheWrite, &m.Output, &m.Effective, &raw, &m.Synced, &m.Created, &m.Updated, &m.Deleted, &m.DeletedBy)
	if err != nil {
		return model{}, err
	}
	m.Advanced = raw
	m.Price, err = billing.EffectivePrice(m.Price)
	if err != nil {
		return model{}, err
	}
	for _, p := range []*string{&m.Input, &m.Cached, &m.CacheWrite, &m.Output} {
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
		w.Header().Set("ETag", `"`+updated.UTC().Format(timestamp)+`"`)
		write(w, 200, m)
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
	write(w, 200, models)
}

type modelInput struct {
	Source     string          `json:"source_model_id"`
	Name       string          `json:"display_name"`
	Provider   *string         `json:"provider_name"`
	Enabled    *bool           `json:"enabled"`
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
	if !utf8.Valid(raw) || !json.Valid(raw) || bytes.Contains(raw, []byte(`\u0000`)) {
		return errInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(in) != nil || in.Enabled == nil || in.Effective == nil || in.Unit <= 0 || strings.TrimSpace(in.Source) == "" || strings.TrimSpace(in.Name) == "" || utf8.RuneCountInString(in.Source) > 300 || utf8.RuneCountInString(in.Name) > 300 || in.Provider != nil && utf8.RuneCountInString(*in.Provider) > 200 {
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
	for _, field := range []*json.Number{&in.Input, &in.Cached, &in.CacheWrite, &in.Output} {
		s := field.String()
		if strings.Contains(s, ".") {
			s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
		}
		whole, frac, _ := strings.Cut(s, ".")
		if len(whole) > 12 || len(frac) > 12 {
			return errInvalid
		}
		*field = json.Number(s)
	}
	return nil
}
