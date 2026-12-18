package topology

import (
	"context"
	"database/sql"
)

func ModelWorkspaceTx(ctx context.Context, tx *sql.Tx, sqlite bool, modelID string) (map[string]any, []map[string]any, error) {
	s := snapshot{ctx, tx, sqlite}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM model_routing_profiles WHERE model_id=$1`, modelID).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, []object{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	items, err := s.list(profiles, id)
	if err != nil {
		return nil, nil, err
	}
	if len(items) != 1 {
		return nil, nil, sql.ErrNoRows
	}
	all, err := s.rules("")
	if err != nil {
		return nil, nil, err
	}
	matches := []object{}
	for _, r := range all {
		if r["model_routing_profile_id"] == id {
			matches = append(matches, r)
		}
	}
	return items[0], matches, nil
}
