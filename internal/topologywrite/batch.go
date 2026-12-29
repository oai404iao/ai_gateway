package topologywrite

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

func (x *mutation) batch(b []byte, user auth.Principal, correlation string) error {
	var input struct {
		Items []struct {
			ID      string    `json:"id"`
			Updated time.Time `json:"updated_at"`
		} `json:"items"`
		Changes struct {
			Append     *string `json:"append_model"`
			Enabled    *bool   `json:"enabled"`
			Auto       *bool   `json:"auto_disable_allowed"`
			Multiplier *string `json:"billing_multiplier"`
		} `json:"changes"`
	}
	if !consolehttp.Decode(b, &input) || len(input.Items) < 1 || len(input.Items) > 100 {
		return invalid
	}
	change := input.Changes
	if change.Append == nil && change.Auto == nil && change.Enabled == nil && change.Multiplier == nil {
		return invalid
	}
	if change.Append != nil && (strings.TrimSpace(*change.Append) == "" || utf8.RuneCountInString(*change.Append) > 300) {
		return invalid
	}
	if _, err := multiplier(change.Multiplier); err != nil {
		return err
	}
	q := `SELECT channel_id,operation,updated_at,enabled,auto_disable_allowed,CAST(billing_multiplier AS TEXT),to_json(available_models) FROM channel_capabilities WHERE id=$1 AND deleted_at IS NULL`
	if x.sqlite {
		q = strings.Replace(q, "to_json(available_models)", "available_models", 1)
	} else {
		q += " FOR UPDATE"
	}
	seen := map[string]bool{}
	x.updated = []string{}
	x.action = "update"
	for _, item := range input.Items {
		if !consolehttp.ValidID(item.ID) || seen[item.ID] || item.Updated.IsZero() {
			return invalid
		}
		seen[item.ID] = true
		var stamp any
		var enabled, auto bool
		var channel, operation, rate string
		var models []string
		var raw []byte
		if err := x.tx.QueryRowContext(x.ctx, q, item.ID).Scan(&channel, &operation, &stamp, &enabled, &auto, &rate, &raw); err != nil {
			return err
		}
		ts, _ := stamp.(time.Time)
		if text, ok := stamp.(string); ok {
			ts, _ = time.Parse(time.RFC3339Nano, text)
		}
		if !ts.Equal(item.Updated) {
			return conflict
		}
		if err := x.allow(channel, operation); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &models); err != nil {
			return err
		}
		if change.Append != nil && !slices.Contains(models, *change.Append) {
			models = append(models, *change.Append)
		} else if change.Enabled == nil && change.Auto == nil && change.Multiplier == nil {
			continue
		}
		if change.Enabled != nil {
			enabled = *change.Enabled
		}
		if change.Auto != nil {
			auto = *change.Auto
		}
		if change.Multiplier != nil {
			rate, _ = multiplier(change.Multiplier)
		}
		x.id = item.ID
		raw, _ = json.Marshal(models)
		if err := x.save("enabled,auto_disable_allowed,billing_multiplier,available_models,revision", enabled, auto, rate, string(raw), uuid.NewString()); err != nil {
			return err
		}
		if err := x.audit(user, correlation); err != nil {
			return err
		}
		x.updated = append(x.updated, x.id)
	}
	return nil
}
