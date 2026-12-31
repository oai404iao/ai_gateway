package routing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oai404iao/ai_gateway/internal/quickjs"
)

var ErrScriptLoad = errors.New("cannot prepare active transform scripts")

type scriptVersion struct {
	id      string
	version int
}

type scriptPlan struct {
	bindings []quickjs.Binding
	digest   [32]byte
	failed   bool
}

func readScripts(ctx context.Context, tx *sql.Tx) (map[string]*scriptPlan, error) {
	plans := make(map[string]*scriptPlan)
	err := query(ctx, tx, `SELECT b.capability_id, s.id, s.active_version, coalesce(v.sdk_version,0), coalesce(v.source,''), b.config
 FROM capability_scripts b JOIN channel_capabilities c ON c.id=b.capability_id
 JOIN transform_scripts s ON s.id=b.script_id
 LEFT JOIN transform_script_versions v ON v.script_id=s.id AND v.version=s.active_version
 WHERE b.enabled AND c.enabled AND c.deleted_at IS NULL AND s.active_version IS NOT NULL
 ORDER BY b.capability_id, b.position`, func(row *sql.Rows) error {
		var capID string
		var b quickjs.Binding
		var config []byte
		if err := row.Scan(&capID, &b.ScriptID, &b.Version, &b.SDKVersion, &b.Source, &config); err != nil {
			return err
		}
		b.Config = config
		if plans[capID] == nil {
			plans[capID] = new(scriptPlan)
		}
		plans[capID].bindings = append(plans[capID].bindings, b)
		return nil
	})
	return plans, err
}

// Compilation runs after the snapshot read transaction, never in Validate or under a write lock.
func (s *Snapshot) prepareScripts(ctx context.Context, plans map[string]*scriptPlan, previous *Snapshot) error {
	if len(plans) == 0 {
		return nil
	}
	s.programs = make(map[scriptVersion]*quickjs.Program)
	var failed error
	for id, plan := range plans {
		h := sha256.New()
		enc := json.NewEncoder(h)
		for i := range plan.bindings {
			b := &plan.bindings[i]
			key := scriptVersion{b.ScriptID, b.Version}
			b.Program = s.programs[key]
			if b.Program == nil && previous != nil {
				b.Program = previous.programs[key]
			}
			if err := quickjs.Prepare(ctx, plan.bindings[i:i+1]); err != nil {
				plan.failed = true
				failed = fmt.Errorf("%w: capability %s script %s: %w", ErrScriptLoad, id, b.ScriptID, err)
				break
			}
			s.programs[key] = b.Program
			if err := enc.Encode([]any{b.ScriptID, b.Version, b.SDKVersion, b.Program.Digest, b.Config}); err != nil {
				return err
			}
		}
		copy(plan.digest[:], h.Sum(nil))
	}
	for _, r := range s.Routes {
		for _, c := range r.Candidates {
			if plan := plans[c.ID]; plan != nil {
				if plan.failed {
					c.scriptUnavailable = true
					continue
				}
				c.Scripts = plan.bindings
				c.executionHash = sha256.Sum256(append(c.executionHash[:], plan.digest[:]...))
			}
		}
	}
	return failed
}
