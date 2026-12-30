package sessionmap

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
)

// RestoreResponseJSON restores known gateway turn_id values inside
// internal_chat_message_metadata_passthrough back to client turn IDs.
// Unknown IDs and all other fields are left untouched.
func (m *Mapping) RestoreResponseJSON(ctx context.Context, payload []byte) []byte {
	if m == nil || len(payload) == 0 || !bytes.Contains(payload, []byte(passthroughKey)) {
		return payload
	}
	var root map[string]any
	d := json.NewDecoder(bytes.NewReader(payload))
	d.UseNumber()
	if d.Decode(&root) != nil || root == nil {
		return payload
	}

	var passthroughs []map[string]any
	collectPassthrough := func(obj map[string]any) {
		if obj == nil {
			return
		}
		if pt, ok := obj[passthroughKey].(map[string]any); ok {
			passthroughs = append(passthroughs, pt)
		}
	}
	collectOutput := func(raw any) {
		items, ok := raw.([]any)
		if !ok {
			return
		}
		for _, elem := range items {
			if item, ok := elem.(map[string]any); ok {
				collectPassthrough(item)
			}
		}
	}

	collectPassthrough(root)
	if item, ok := root["item"].(map[string]any); ok {
		collectPassthrough(item)
	}
	collectOutput(root["output"])
	if resp, ok := root["response"].(map[string]any); ok {
		collectPassthrough(resp)
		collectOutput(resp["output"])
	}
	if len(passthroughs) == 0 {
		return payload
	}

	// Check in-memory reverse cache first; batch any misses to DB once.
	var missing []string
	seenMiss := make(map[string]bool)
	m.mu.RLock()
	for _, pt := range passthroughs {
		tid, ok := pt["turn_id"].(string)
		tid = strings.TrimSpace(tid)
		if !ok || tid == "" {
			continue
		}
		if _, found := m.reverseTurn[tid]; found || m.reverseMiss[tid] || seenMiss[tid] {
			continue
		}
		seenMiss[tid] = true
		missing = append(missing, tid)
	}
	m.mu.RUnlock()

	if len(missing) > 0 && m.store != nil {
		if found, err := m.store.Reverse(ctx, m.credentialID, TypeTurn, missing); err == nil {
			m.mu.Lock()
			for _, gid := range missing {
				if cid, ok := found[gid]; ok && cid != "" {
					m.reverseTurn[gid] = cid
					m.hasTurnCount++
				} else {
					m.reverseMiss[gid] = true
				}
			}
			m.mu.Unlock()
		}
	}

	changed := false
	m.mu.RLock()
	for _, pt := range passthroughs {
		tid, ok := pt["turn_id"].(string)
		if !ok {
			continue
		}
		if orig, found := m.reverseTurn[strings.TrimSpace(tid)]; found && orig != "" && orig != tid {
			pt["turn_id"] = orig
			changed = true
		}
	}
	m.mu.RUnlock()

	if !changed {
		return payload
	}
	out, err := json.Marshal(root)
	if err != nil {
		return payload
	}
	return out
}
