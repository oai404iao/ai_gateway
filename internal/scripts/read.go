package scripts

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

type timestamp string

func (t *timestamp) Scan(v any) error {
	switch v := v.(type) {
	case time.Time:
		*t = timestamp(v.UTC().Format(consolehttp.Micros))
	case string:
		*t = timestamp(v)
	default:
		return invalid
	}
	return nil
}

type summary struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	SDK     int       `json:"sdk_version"`
	Active  *int      `json:"active_version"`
	Changed bool      `json:"has_draft_changes"`
	Count   int       `json:"reference_count"`
	Updated timestamp `json:"updated_at"`
}
type script struct {
	summary
	Source   string      `json:"source"`
	Bindings []reference `json:"bindings"`
}
type reference struct {
	Capability string          `json:"capability_id"`
	Position   int             `json:"position"`
	Enabled    bool            `json:"enabled"`
	Config     json.RawMessage `json:"config"`
}
type binding struct {
	ID      string          `json:"script_id"`
	Enabled *bool           `json:"enabled"`
	Config  json.RawMessage `json:"config"`
}
type version struct {
	ID        string          `json:"script_id"`
	Version   int             `json:"version"`
	SDK       int             `json:"sdk_version"`
	Source    string          `json:"source"`
	Hooks     json.RawMessage `json:"hooks"`
	Schema    json.RawMessage `json:"config_schema"`
	Digest    string          `json:"digest"`
	Author    string          `json:"published_by"`
	Published timestamp       `json:"published_at"`
}

const summarySQL = `SELECT s.id,s.name,s.sdk_version,s.active_version,
 v.version IS NULL OR s.source<>v.source OR s.sdk_version<>v.sdk_version,
 (SELECT count(*) FROM capability_scripts b JOIN channel_capabilities c ON c.id=b.capability_id WHERE b.script_id=s.id AND c.deleted_at IS NULL),s.updated_at`
const scriptsSQL = ` FROM transform_scripts s LEFT JOIN transform_script_versions v ON v.script_id=s.id AND v.version=coalesce(s.active_version,(SELECT max(version) FROM transform_script_versions WHERE script_id=s.id))`
const versionSQL = `SELECT script_id,version,sdk_version,source,hooks,config_schema,digest,published_by,published_at FROM transform_script_versions WHERE script_id=$1`

func (v *summary) fields() []any {
	return []any{&v.ID, &v.Name, &v.SDK, &v.Active, &v.Changed, &v.Count, &v.Updated}
}
func (v *version) fields() []any {
	return []any{&v.ID, &v.Version, &v.SDK, &v.Source, (*[]byte)(&v.Hooks), (*[]byte)(&v.Schema), &v.Digest, &v.Author, &v.Published}
}

func references(ctx context.Context, tx *sql.Tx, id string) ([]reference, error) {
	rows, err := tx.QueryContext(ctx, `SELECT b.capability_id,b.position,b.enabled,b.config FROM capability_scripts b JOIN channel_capabilities c ON c.id=b.capability_id WHERE b.script_id=$1 AND c.deleted_at IS NULL ORDER BY b.capability_id,b.position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []reference{}
	for rows.Next() {
		var item reference
		if err = rows.Scan(&item.Capability, &item.Position, &item.Enabled, (*[]byte)(&item.Config)); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

func capability(ctx context.Context, tx *sql.Tx, id string) (string, string, error) {
	var op string
	var stamp timestamp
	err := tx.QueryRowContext(ctx, `SELECT operation,updated_at FROM channel_capabilities WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&op, &stamp)
	return op, string(stamp), err
}

func readBindings(ctx context.Context, tx *sql.Tx, id string) ([]binding, error) {
	rows, err := tx.QueryContext(ctx, `SELECT script_id,enabled,config FROM capability_scripts WHERE capability_id=$1 ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []binding{}
	for rows.Next() {
		var item binding
		if err = rows.Scan(&item.ID, &item.Enabled, (*[]byte)(&item.Config)); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

func (s service) beginRead(ctx context.Context) (*sql.Tx, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if !s.sqlite {
		opts.Isolation = sql.LevelRepeatableRead
	}
	return s.db.BeginTx(ctx, opts)
}

func (s service) read(r *http.Request, path, id string) (any, string, error) {
	ctx := r.Context()
	tx, err := s.beginRead(ctx)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	switch path {
	case detail:
		var item script
		if err = tx.QueryRowContext(ctx, summarySQL+`,s.source`+scriptsSQL+` WHERE s.id=$1`, id).Scan(append(item.fields(), &item.Source)...); err != nil {
			return nil, "", err
		}
		item.Bindings, err = references(ctx, tx, id)
		return item, string(item.Updated), err
	case bindings:
		_, stamp, err := capability(ctx, tx, id)
		if err != nil {
			return nil, "", err
		}
		list, err := readBindings(ctx, tx, id)
		return object{"bindings": list}, stamp, err
	case versionDetail:
		n, err := strconv.Atoi(r.PathValue("version"))
		if err != nil || n <= 0 {
			return nil, "", invalid
		}
		var v version
		err = tx.QueryRowContext(ctx, versionSQL+` AND version=$2`, id, n).Scan(v.fields()...)
		return v, "", err
	}
	page, err := listPage(ctx, tx, r, id)
	return page, "", err
}

func listPage(ctx context.Context, tx *sql.Tx, r *http.Request, id string) (object, error) {
	q := r.URL.Query()
	limit := 50
	if q.Has("limit") {
		limit, _ = strconv.Atoi(q.Get("limit"))
	}
	if limit < 1 || limit > 100 {
		return nil, invalid
	}
	cursor := q.Get("cursor")
	var rows *sql.Rows
	var err error
	if id == "" {
		if cursor != "" && !consolehttp.ValidID(cursor) {
			return nil, invalid
		}
		rows, err = tx.QueryContext(ctx, summarySQL+scriptsSQL+` WHERE cast(s.id as text)>$1 ORDER BY cast(s.id as text) LIMIT $2`, cursor, limit+1)
	} else {
		var exists int
		if err = tx.QueryRowContext(ctx, `SELECT 1 FROM transform_scripts WHERE id=$1`, id).Scan(&exists); err != nil {
			return nil, err
		}
		n, _ := strconv.Atoi(cursor)
		if cursor != "" && n <= 0 {
			return nil, invalid
		}
		rows, err = tx.QueryContext(ctx, versionSQL+` AND ($2=0 OR version<$2) ORDER BY version DESC LIMIT $3`, id, n, limit+1)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []any{}
	var next *string
	for rows.Next() {
		if len(items) == limit {
			next = &cursor
			break
		}
		if id == "" {
			var v summary
			if err = rows.Scan(v.fields()...); err != nil {
				return nil, err
			}
			items = append(items, v)
			cursor = v.ID
		} else {
			var v version
			if err = rows.Scan(v.fields()...); err != nil {
				return nil, err
			}
			items = append(items, v)
			cursor = strconv.Itoa(v.Version)
		}
	}
	return object{"items": items, "next_cursor": next}, rows.Err()
}
