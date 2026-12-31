package scripts

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type draft struct {
	Name   string  `json:"name"`
	SDK    int     `json:"sdk_version"`
	Source *string `json:"source"`
}

type mutation struct {
	path, id, expected string
	draft              draft
	target             *int
	program            *quickjs.Program
	list               []binding
	checked            map[string]int
}

func (s service) write(r *http.Request, path, id string, user auth.Principal, dryRun bool) (any, string, error) {
	ctx := r.Context()
	x := mutation{path: path, id: id}
	if path == collection {
		x.id = uuid.NewString()
	} else {
		tag, ok := consolehttp.IfMatch(r)
		if !ok {
			return nil, "", invalid
		}
		x.expected = tag.UTC().Format(consolehttp.Micros)
	}
	if err := x.prepare(r, s); err != nil {
		return nil, "", err
	}
	if dryRun {
		tx, err := s.beginRead(ctx)
		if err != nil {
			return nil, "", err
		}
		defer tx.Rollback()
		if _, _, err = x.review(ctx, tx); err != nil {
			return nil, "", err
		}
		return object{"valid": true}, x.expected, nil
	}
	live := path != collection && path != detail
	if live {
		routing.Writing(ctx)
	}
	write, err := routing.BeginConditionalWrite(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelSerializable}, live)
	if err != nil {
		return nil, "", err
	}
	defer write.Rollback()
	ctx = write.SQL
	if err = auth.CheckAdmin(ctx, write.Tx, s.sqlite, user, auth.ShareAdmin); err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(consolehttp.Micros)
	entry := audit.Entry{Actor: audit.User(user.UserID, user.Role), ObjectType: "transform_script", ObjectID: x.id, CorrelationID: uuid.NewString()}
	out := object{"id": x.id, "correlation_id": entry.CorrelationID}
	if path == bindings {
		now, err = x.replace(ctx, write.Tx, s.sqlite, now, &entry)
	} else {
		err = x.save(ctx, write.Tx, now, user.UserID, out, &entry)
	}
	if err != nil {
		return nil, "", err
	}
	if err = audit.Insert(ctx, write.Tx, entry); err != nil {
		return nil, "", err
	}
	if !live {
		return out, now, write.Tx.Commit()
	}
	if err = routing.Commit(ctx, write); err != nil {
		return nil, "", err
	}
	if s.reload != nil && s.reload(ctx) != nil {
		return nil, now, routing.ErrPending
	}
	return out, now, nil
}

// No script code executes under a database lock. The write transaction rechecks the
// draft ETag or the active versions, and reads the current impact set for audit.
func (x *mutation) prepare(r *http.Request, s service) error {
	ctx := r.Context()
	body, err := consolehttp.Body(r, consolehttp.BodyLimit)
	if err != nil {
		return err
	}
	switch x.path {
	case collection, detail:
		d := &x.draft
		if !consolehttp.Decode(body, d) || d.Source == nil || d.SDK != quickjs.SDKVersion || strings.TrimSpace(d.Name) == "" || strings.ContainsRune(d.Name, 0) || strings.ContainsRune(*d.Source, 0) {
			return invalid
		}
		d.Name = strings.TrimSpace(d.Name)
		return nil
	case bindings:
		var payload struct {
			Bindings []binding `json:"bindings"`
		}
		if !consolehttp.Decode(body, &payload) || payload.Bindings == nil {
			return invalid
		}
		x.list = payload.Bindings
		return x.checkBindings(ctx, s)
	case versions:
		if !consolehttp.Decode(body, &struct{}{}) {
			return invalid
		}
	case active:
		var in struct {
			Version json.RawMessage `json:"version"`
		}
		if !consolehttp.Decode(body, &in) || json.Unmarshal(in.Version, &x.target) != nil {
			return invalid
		}
		if x.target == nil {
			return nil
		}
		if *x.target <= 0 {
			return invalid
		}
	}
	var sdk int
	var source string
	var stamp timestamp
	if x.path == versions {
		err = s.db.QueryRowContext(ctx, `SELECT updated_at,sdk_version,source FROM transform_scripts WHERE id=$1`, x.id).Scan(&stamp, &sdk, &source)
	} else {
		err = s.db.QueryRowContext(ctx, `SELECT s.updated_at,v.sdk_version,v.source FROM transform_scripts s JOIN transform_script_versions v ON s.id=v.script_id WHERE s.id=$1 AND v.version=$2`, x.id, *x.target).Scan(&stamp, &sdk, &source)
	}
	if err != nil {
		return err
	}
	if string(stamp) != x.expected {
		return conflict
	}
	x.program, err = quickjs.Compile(ctx, sdk, source)
	if err != nil {
		return fmt.Errorf("%w: %w", invalid, err)
	}
	return nil
}

func (x *mutation) review(ctx context.Context, tx *sql.Tx) (*int, []reference, error) {
	if x.path == collection {
		return nil, nil, nil
	}
	var previous *int
	var stamp timestamp
	if err := tx.QueryRowContext(ctx, `SELECT updated_at,active_version FROM transform_scripts WHERE id=$1`, x.id).Scan(&stamp, &previous); err != nil {
		return nil, nil, err
	}
	if string(stamp) != x.expected {
		return nil, nil, conflict
	}
	if x.path == detail {
		return previous, nil, nil
	}
	refs, err := references(ctx, tx, x.id)
	if err != nil {
		return nil, nil, err
	}
	for _, b := range refs {
		if x.program == nil || (x.path == active && !b.Enabled) {
			continue
		}
		if err := x.program.ValidateConfig(b.Config); err != nil {
			return nil, nil, fmt.Errorf("%w: capability %s position %d: %w", invalid, b.Capability, b.Position, err)
		}
	}
	return previous, refs, nil
}

func (x *mutation) save(ctx context.Context, tx *sql.Tx, now, user string, out object, a *audit.Entry) error {
	previous, refs, err := x.review(ctx, tx)
	if err != nil {
		return err
	}
	if x.path == collection || x.path == detail {
		d := x.draft
		a.Action = "create"
		query := `INSERT INTO transform_scripts(name,sdk_version,source,updated_at,id) VALUES($1,$2,$3,$4,$5)`
		if x.path == detail {
			a.Action = "update"
			query = `UPDATE transform_scripts SET name=$1,sdk_version=$2,source=$3,updated_at=$4 WHERE id=$5`
		}
		a.After = encode(object{"name": d.Name, "sdk_version": d.SDK})
		_, err := tx.ExecContext(ctx, query, d.Name, d.SDK, *d.Source, now, x.id)
		return err
	}
	for i := range refs {
		refs[i].Config = nil
	}
	switch {
	case x.path == versions:
		a.Action = "publish"
		var n int
		err = tx.QueryRowContext(ctx, `INSERT INTO transform_script_versions(script_id,version,sdk_version,source,hooks,config_schema,digest,published_by,published_at)
 SELECT id,(SELECT coalesce(max(version),0)+1 FROM transform_script_versions WHERE script_id=s.id),sdk_version,source,$1,$2,$3,$4,$5
 FROM transform_scripts s WHERE id=$6 RETURNING version`, encode(x.program.Hooks), string(x.program.ConfigSchema), x.program.Digest, user, now, x.id).Scan(&n)
		if err != nil {
			return err
		}
		x.target = &n
		out["version"] = n
	case x.target == nil:
		a.Action = "disable"
	default:
		a.Action = "activate"
	}
	if x.path == active {
		out["active_version"] = x.target
	}
	a.Before = encode(object{"version": previous})
	a.After = encode(object{"version": x.target, "bindings": refs})
	_, err = tx.ExecContext(ctx, `UPDATE transform_scripts SET active_version=$1,updated_at=$2 WHERE id=$3`, x.target, now, x.id)
	return err
}

func encode(v any) string { b, _ := json.Marshal(v); return string(b) }
