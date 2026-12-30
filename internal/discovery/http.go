package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

var errWriteUnavailable = errors.New("write unavailable")

type service struct {
	db        *sql.DB
	sqlite    bool
	reload    func(context.Context) error
	network   maintenance.Network
	transport http.RoundTripper
}

func Register(m *http.ServeMux, db *sql.DB, sqlite bool, svc *auth.Service, reload func(context.Context) error, socket string) {
	s := service{db, sqlite, reload, maintenance.Network{Socket: socket}, catalogTransport}
	s.register(m, svc.Authenticate)
}

func (s service) register(m *http.ServeMux, authenticate func(*http.Request) (auth.Principal, error)) {
	for _, path := range []string{"catalog/models/sync/preview", "catalog/models/import", "routing/channels/models/discover"} {
		m.HandleFunc("POST /console/v1/"+path, func(w http.ResponseWriter, r *http.Request) {
			fail := func(n int) { consolehttp.Error(w, n, http.StatusText(n)) }
			p, admitted := auth.RequireAdmin(w, r, authenticate)
			if !admitted {
				return
			}

			raw, e := consolehttp.Body(r, consolehttp.BodyLimit)
			if consolehttp.RequestError(w, e) {
				return
			}
			var result object
			ctx := r.Context()
			if path == "routing/channels/models/discover" {
				result, e = s.discover(ctx, raw)
			} else {
				result, e = s.sync(ctx, p, raw, path == "catalog/models/import")
			}
			switch e {
			case nil:
				consolehttp.Write(w, 200, result)
			case auth.ErrForbidden:
				fail(403)
			case ErrInvalid:
				fail(422)
			case ErrConflict:
				fail(409)
			case errWriteUnavailable:
				fail(503)
			case ErrUpstream:
				fail(502)
			default:
				fail(500)
			}
		})
	}
}

func (s service) sync(ctx context.Context, p auth.Principal, raw []byte, apply bool) (object, error) {
	cfg, err := load(ctx, s.db)
	if err != nil {
		return nil, err
	}
	var in struct {
		Source     string      `json:"source"`
		Selections []selection `json:"selections"`
	}
	var preview struct {
		Source string   `json:"source"`
		IDs    []string `json:"provider_ids"`
	}
	if apply {
		if !consolehttp.Decode(raw, &in) || len(in.Selections) == 0 || len(in.Selections) > cfg.Sync.Limit {
			return nil, ErrInvalid
		}
		seen := map[string]bool{}
		for _, v := range in.Selections {
			if v.Provider == "" || v.Model == "" || seen[v.Model] || !hash.MatchString(v.Token) {
				return nil, ErrInvalid
			}
			seen[v.Model] = true
			preview.IDs = append(preview.IDs, v.Provider)
		}
	} else if !consolehttp.Decode(raw, &preview) {
		return nil, ErrInvalid
	}
	source := preview.Source
	if apply {
		source = in.Source
	}
	if source == "" {
		source = SourceModelsDev
	}
	c, err := fetch(ctx, cfg, source, preview.IDs, s.transport)
	if err != nil {
		return nil, err
	}
	if apply {
		return s.apply(ctx, p, c, in.Selections)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT source_model_id,CAST(id AS TEXT),updated_at FROM models WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := map[string]string{}
	for rows.Next() {
		var source, id string
		var t any
		if err = rows.Scan(&source, &id, &t); err != nil {
			return nil, err
		}
		versions[source] = version(id, t)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	models := []object{}
	for _, k := range slices.SortedFunc(maps.Keys(c.offers), func(a, b key) int {
		if a.provider == b.provider {
			return strings.Compare(a.model, b.model)
		}
		return strings.Compare(a.provider, b.provider)
	}) {
		o := c.offers[k]
		v := versions[k.model]
		item := maps.Clone(o.fields)
		item["action"] = "import"
		if v != "" {
			item["action"] = "price_update"
		}
		item["preview_token"] = o.token(v)
		models = append(models, item)
	}
	return object{"source": source, "models": models, "fetched_at": time.Now().UTC(), "excluded_missing_prices": c.missing, "excluded_invalid_models": c.invalid, "excluded_oversized_metadata": c.large}, nil
}

func version(id string, t any) string {
	if t, ok := t.(time.Time); ok {
		return id + t.UTC().Format(time.RFC3339Nano)
	}
	return id + t.(string)
}

func merge(old object, new object) object {
	old["long_context_tiers"] = new["long_context_tiers"]
	existing, _ := old["service_tiers"].([]any)
	for _, tier := range new["service_tiers"].([]object) {
		found := false
		for _, raw := range existing {
			v, _ := raw.(object)
			if v["id"] == tier["id"] {
				v["multiplier"] = tier["multiplier"]
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, tier)
		}
	}
	if existing != nil {
		old["service_tiers"] = existing
	}
	return old
}

func (s service) apply(ctx context.Context, p auth.Principal, c catalog, selections []selection) (object, error) {
	if s.reload == nil {
		return nil, errWriteUnavailable
	}
	routing.Writing(ctx)
	write, err := routing.BeginWrite(ctx, s.db, nil)
	if err != nil {
		return nil, err
	}
	defer write.Rollback()
	ctx, tx := write.SQL, write.Tx
	lock := " FOR UPDATE"
	now := "now()"
	if s.sqlite {
		lock = ""
		now = "ag_now()"
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, time.Now().UnixMicro()); err != nil {
			return nil, err
		}
	}
	if err := auth.CheckAdmin(ctx, tx, s.sqlite, p, auth.UpdateAdmin); err != nil {
		return nil, err
	}
	corr := uuid.NewString()
	added := 0
	slices.SortFunc(selections, func(a, b selection) int { return strings.Compare(a.Model, b.Model) })
	for _, v := range selections {
		o, exists := c.offers[key{v.Provider, v.Model}]
		if !exists {
			return nil, ErrConflict
		}
		var id, local string
		var t any
		var old []byte
		err = tx.QueryRowContext(ctx, `SELECT CAST(id AS TEXT),updated_at,advanced_billing FROM models WHERE source_model_id=$1 AND deleted_at IS NULL`+lock, v.Model).Scan(&id, &t, &old)
		if err == nil {
			local = version(id, t)
		} else if err != sql.ErrNoRows {
			return nil, err
		}
		if o.token(local) != v.Token {
			return nil, ErrConflict
		}
		f := o.fields
		a := f["advanced_billing"].(object)
		action := "import"
		before := object{}
		if id != "" {
			action = "price_sync"
			var previous object
			if !decode(old, &previous) || previous == nil {
				return nil, ErrInvalid
			}
			before = object{"source_model_id": v.Model, "advanced_billing": json.RawMessage(old)}
			a = merge(previous, a)
		} else {
			id = uuid.NewString()
			added++
		}
		adv := encode(a)
		policy, err := billing.ParseAdvanced(adv)
		mode := billing.NormalizeMode(text(f, "billing_mode", billing.ModeToken))
		flat := text(f, "flat_unit_price", "0")
		price := billing.Price{Mode: mode, FlatUnitPrice: flat, Input: f[columns[0]].(string), Cached: f[columns[1]].(string), CacheWrite: f[columns[2]].(string), Output: f[columns[3]].(string), Unit: 1000000}
		if err != nil || policy.ValidatePrice(price, "1") != nil {
			return nil, ErrInvalid
		}
		if action == "price_sync" {
			rows, err := tx.QueryContext(ctx, `SELECT DISTINCT CAST(c.billing_multiplier AS TEXT) FROM channel_capabilities c WHERE c.deleted_at IS NULL AND (c.test_pricing_model_id=$1 OR c.id IN (
 SELECT x.capability_id FROM model_capability_candidates x JOIN model_capability_tiers t ON t.id=x.tier_id JOIN model_operation_rules r ON r.id=t.rule_id JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id WHERE p.model_id=$1))`, id)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var factor string
				if err := rows.Scan(&factor); err != nil {
					rows.Close()
					return nil, err
				}
				if policy.ValidatePrice(price, factor) != nil {
					rows.Close()
					return nil, ErrInvalid
				}
			}
			if err = rows.Err(); err != nil {
				return nil, err
			}
			rows.Close()
		}
		args := []any{id, v.Model, mode, flat, f[columns[0]], f[columns[1]], f[columns[2]], f[columns[3]], string(adv), string(encode(o.payload))}
		q := `UPDATE models SET currency='USD',price_unit_tokens=1000000,billing_mode=$3,flat_unit_price=$4,input_unit_price=$5,cached_input_unit_price=$6,cache_write_unit_price=$7,output_unit_price=$8,advanced_billing=$9,source_payload=$10,price_effective_at=` + now + `,last_synced_at=` + now + `,updated_at=` + now + ` WHERE id=$1 AND source_model_id=$2 AND deleted_at IS NULL`
		if action == "import" {
			q = `INSERT INTO models(id,source_model_id,billing_mode,flat_unit_price,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,advanced_billing,source_payload,display_name,provider_name,price_unit_tokens,price_effective_at,last_synced_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,1000000,` + now + `,` + now + `) ON CONFLICT DO NOTHING`
			args = append(args, f["display_name"], f["provider_name"])
		} else if s.sqlite {
			q = strings.ReplaceAll(q, "$", "?")
		}
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, ErrConflict
		}
		if err = audit.Insert(ctx, tx, audit.Entry{
			Actor:  audit.User(p.UserID, p.Role),
			Action: action, ObjectType: "model", ObjectID: id,
			CorrelationID: corr,
			Before:        string(encode(before)), After: string(encode(f)),
		}); err != nil {
			return nil, err
		}
	}
	if err = routing.Validate(ctx, tx, s.sqlite); err != nil {
		if !errors.Is(err, routing.ErrInvalidConfig) {
			return nil, err
		}
		return nil, ErrInvalid
	}
	if err = routing.Commit(ctx, write); err != nil {
		return nil, err
	}
	publish, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if err = s.reload(publish); err != nil {
		return nil, err
	}
	return object{"model_count": len(selections), "imported_count": added, "updated_count": len(selections) - added, "correlation_id": corr}, nil
}
