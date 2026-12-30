package sessionmap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/oai404iao/ai_gateway/internal/transform"
)

const (
	turnMetadataHeader    = "x-codex-turn-metadata"
	windowIDHeader        = "x-codex-window-id"
	clientRequestIDHeader = "x-client-request-id"
	passthroughKey        = "internal_chat_message_metadata_passthrough"
	guardianPrefix        = "guardian:"
)

var headerIdentityTypes = map[string]Type{
	"session-id":                    TypeSession,
	"session_id":                    TypeSession,
	"x-session-id":                  TypeSession,
	"thread-id":                     TypeSession,
	"thread_id":                     TypeSession,
	"x-session-affinity":            TypeSession,
	"x-claude-code-session-id":      TypeSession,
	"x-opencode-session-id":         TypeSession,
	"x-opencode-parent-session-id":  TypeSession,
	"x-parent-session-id":           TypeSession,
	"x-opencode-session":            TypeSession,
	"x-grok-session-id":             TypeSession,
	"x-grok-conv-id":                TypeSession,
	"x-deepseek-harness-session-id": TypeSession,
	"x-codex-parent-thread-id":      TypeSession,
	"x-codex-image-turn-id":         TypeTurn,
}

var turnMetaFieldTypes = map[string]Type{
	"session_id":            TypeSession,
	"thread_id":             TypeSession,
	"parent_thread_id":      TypeSession,
	"forked_from_thread_id": TypeSession,
	"turn_id":               TypeTurn,
	"parent_turn_id":        TypeTurn,
	"root_turn_id":          TypeTurn,
	"context_window_id":     TypeContextWindow,
}

var clientMetaFieldTypes = map[string]Type{
	"session_id":               TypeSession,
	"thread_id":                TypeSession,
	"parent_thread_id":         TypeSession,
	"x-codex-parent-thread-id": TypeSession,
	"forked_from_thread_id":    TypeSession,
	"turn_id":                  TypeTurn,
	"parent_turn_id":           TypeTurn,
	"root_turn_id":             TypeTurn,
	"context_window_id":        TypeContextWindow,
}

// Handshake holds the mapping decisions that can depend on the first WS create.
// Only gateway IDs are retained; an empty request ID means to keep the original.
type Handshake struct {
	SessionID        string
	clientRequestIDs string
}

type RequestOptions struct {
	SessionID string
	Plan      *transform.Plan
	Resume    *Handshake
}

type Mapping struct {
	Handshake      Handshake
	credentialID   string
	store          *Store
	forward        map[Key]string
	mappedCacheKey bool

	mu           sync.RWMutex
	reverseTurn  map[string]string
	reverseMiss  map[string]bool
	hasTurnCount int
}

func (m *Mapping) MappedCacheKey() bool {
	return m != nil && m.mappedCacheKey
}

func (m *Mapping) Session(clientID string) string {
	if m == nil {
		return ""
	}
	norm, ok := NormalizeID(clientID)
	if !ok {
		return ""
	}
	return m.forward[Key{Type: TypeSession, ClientID: norm}]
}

func (m *Mapping) lookup(typ Type, raw string) (string, bool) {
	norm, ok := NormalizeID(raw)
	if !ok {
		return "", false
	}
	v, ok := m.forward[Key{Type: typ, ClientID: norm}]
	return v, ok && v != ""
}

func (m *Mapping) HasTurnMappings() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.hasTurnCount > 0
}

func splitWindowID(raw string) (threadID, suffix string, compound bool) {
	raw = strings.TrimSpace(raw)
	idx := strings.LastIndexByte(raw, ':')
	if idx <= 0 || idx == len(raw)-1 {
		return raw, "", false
	}
	num := raw[idx+1:]
	for i := 0; i < len(num); i++ {
		if num[i] < '0' || num[i] > '9' {
			return raw, "", false
		}
	}
	return raw[:idx], num, true
}

func parseJSONObject(raw string) (map[string]any, bool) {
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if !json.Valid([]byte(raw)) || d.Decode(&m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

func asciiJSON(m map[string]any) string {
	b, _ := json.Marshal(m)
	var out strings.Builder
	for _, r := range string(b) {
		if r < 128 {
			out.WriteByte(byte(r))
		} else {
			for _, c := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&out, `\u%04x`, c)
			}
		}
	}
	return out.String()
}

type collector struct {
	keys []Key
}

func (c *collector) add(typ Type, raw string) {
	if norm, ok := NormalizeID(raw); ok {
		c.keys = append(c.keys, Key{Type: typ, ClientID: norm})
	}
}

func (c *collector) addWindow(raw string) {
	thread, _, _ := splitWindowID(raw)
	c.add(TypeSession, thread)
}

func (c *collector) addCacheKey(raw string) {
	raw = strings.TrimSpace(raw)
	if after, ok := strings.CutPrefix(raw, guardianPrefix); ok {
		c.add(TypeSession, after)
		return
	}
	c.add(TypeSession, raw)
}

func (c *collector) addTurnMeta(m map[string]any) {
	for field, typ := range turnMetaFieldTypes {
		if v, ok := m[field].(string); ok {
			c.add(typ, v)
		}
	}
	if v, ok := m["window_id"].(string); ok {
		c.addWindow(v)
	}
}

func (c *collector) addClientMeta(m map[string]any) {
	for field, typ := range clientMetaFieldTypes {
		if v, ok := m[field].(string); ok {
			c.add(typ, v)
		}
	}
	for _, wk := range []string{"window_id", windowIDHeader} {
		if v, ok := m[wk].(string); ok {
			c.addWindow(v)
		}
	}
	if raw, ok := m[turnMetadataHeader].(string); ok {
		if nested, valid := parseJSONObject(raw); valid {
			c.addTurnMeta(nested)
		}
	}
}

func (o RequestOptions) headerRole(name string) string {
	if o.Plan != nil && o.Plan.RenamesRequestHeader(name, turnMetadataHeader) {
		return turnMetadataHeader
	}
	return strings.ToLower(name)
}

func (m *Mapping) rewriteRequestIDs(values []string, resume *Handshake) []string {
	next := make([]string, len(values))
	if resume != nil {
		copy(next, strings.Split(resume.clientRequestIDs, "\x00"))
	} else {
		for i, v := range values {
			next[i] = m.Session(v)
		}
	}
	// Gateway IDs cannot contain NUL. Keep the pool key comparable even for repeated headers.
	m.Handshake.clientRequestIDs = strings.Join(next, "\x00")
	for i, v := range values {
		if next[i] == "" {
			next[i] = v
		}
	}
	return next
}

// RewriteRequest collects all client session/thread/turn/window/cache identities
// present in headers and body, resolves them in one batched DB call scoped to
// credentialID, and rewrites them in place without introducing omitted fields.
func RewriteRequest(
	ctx context.Context,
	store *Store,
	credentialID, operation string,
	headers http.Header,
	body []byte,
	opts RequestOptions,
) ([]byte, *Mapping, error) {
	var col collector
	if opts.SessionID != "" {
		col.add(TypeSession, opts.SessionID)
	}

	// Collect from headers.
	type parsedTurnHeader struct {
		key string
		idx int
		obj map[string]any
	}
	var turnHeaders []parsedTurnHeader
	for k, vals := range headers {
		if len(vals) == 0 {
			continue
		}
		lower := opts.headerRole(k)
		if typ, ok := headerIdentityTypes[lower]; ok {
			for _, v := range vals {
				col.add(typ, v)
			}
			continue
		}
		switch lower {
		case windowIDHeader:
			for _, v := range vals {
				col.addWindow(v)
			}
		case turnMetadataHeader:
			for i, v := range vals {
				if obj, valid := parseJSONObject(v); valid {
					col.addTurnMeta(obj)
					turnHeaders = append(turnHeaders, parsedTurnHeader{key: k, idx: i, obj: obj})
				}
			}
		}
	}

	// Collect from JSON body (skip multipart images_edit).
	var bodyObj map[string]any
	parseBody := operation != "images_edit" && len(body) > 0 && bytes.HasPrefix(bytes.TrimSpace(body), []byte("{"))
	if parseBody {
		d := json.NewDecoder(bytes.NewReader(body))
		d.UseNumber()
		if json.Valid(body) && d.Decode(&bodyObj) == nil && bodyObj != nil {
			if pck, ok := bodyObj["prompt_cache_key"].(string); ok {
				col.addCacheKey(pck)
			}
			if operation == "web_search" {
				if id, ok := bodyObj["id"].(string); ok {
					col.add(TypeSession, id)
				}
			}
			if cm, ok := bodyObj["client_metadata"].(map[string]any); ok {
				col.addClientMeta(cm)
			}
			if input, ok := bodyObj["input"].([]any); ok {
				for _, elem := range input {
					item, ok := elem.(map[string]any)
					if !ok {
						continue
					}
					pt, ok := item[passthroughKey].(map[string]any)
					if !ok {
						continue
					}
					if tid, ok := pt["turn_id"].(string); ok {
						col.add(TypeTurn, tid)
					}
				}
			}
		} else {
			bodyObj = nil
		}
	}

	resolved, err := store.Resolve(ctx, credentialID, col.keys)
	if err != nil {
		return nil, nil, err
	}

	m := &Mapping{
		credentialID: credentialID,
		store:        store,
		forward:      resolved,
		reverseTurn:  make(map[string]string),
		reverseMiss:  make(map[string]bool),
	}
	m.Handshake.SessionID = m.Session(opts.SessionID)
	if opts.Resume != nil && opts.SessionID == "" {
		m.Handshake.SessionID = opts.Resume.SessionID
	}
	for k, gid := range resolved {
		if k.Type == TypeTurn {
			m.reverseTurn[gid] = k.ClientID
			m.hasTurnCount++
		}
	}

	// Apply to headers.
	for k, vals := range headers {
		if len(vals) == 0 {
			continue
		}
		lower := opts.headerRole(k)
		if typ, ok := headerIdentityTypes[lower]; ok {
			next := make([]string, len(vals))
			for i, v := range vals {
				if mapped, ok := m.lookup(typ, v); ok {
					next[i] = mapped
				} else {
					next[i] = v
				}
			}
			headers[k] = next
			continue
		}
		if lower == clientRequestIDHeader {
			headers[k] = m.rewriteRequestIDs(vals, opts.Resume)
			continue
		}
		if lower == windowIDHeader {
			next := make([]string, len(vals))
			for i, v := range vals {
				next[i] = m.rewriteWindow(v)
			}
			headers[k] = next
		}
	}
	for _, th := range turnHeaders {
		if m.rewriteTurnMeta(th.obj) {
			headers[th.key][th.idx] = asciiJSON(th.obj)
		}
	}

	// Apply to body.
	if bodyObj != nil {
		changed := false
		if pck, ok := bodyObj["prompt_cache_key"].(string); ok {
			if next, mapped := m.rewriteCacheKey(pck); mapped {
				m.mappedCacheKey = true
				if next != pck {
					bodyObj["prompt_cache_key"] = next
					changed = true
				}
			}
		}
		if operation == "web_search" {
			if id, ok := bodyObj["id"].(string); ok {
				if mapped, ok := m.lookup(TypeSession, id); ok && mapped != id {
					bodyObj["id"] = mapped
					changed = true
				}
			}
		}
		if cm, ok := bodyObj["client_metadata"].(map[string]any); ok {
			if m.rewriteClientMeta(cm) {
				changed = true
			}
		}
		if input, ok := bodyObj["input"].([]any); ok {
			for _, elem := range input {
				item, ok := elem.(map[string]any)
				if !ok {
					continue
				}
				pt, ok := item[passthroughKey].(map[string]any)
				if !ok {
					continue
				}
				if tid, ok := pt["turn_id"].(string); ok {
					if mapped, ok := m.lookup(TypeTurn, tid); ok && mapped != tid {
						pt["turn_id"] = mapped
						changed = true
					}
				}
			}
		}
		if changed {
			rewritten, err := json.Marshal(bodyObj)
			if err != nil {
				return nil, nil, err
			}
			body = rewritten
		}
	}

	return body, m, nil
}

func (m *Mapping) rewriteWindow(raw string) string {
	thread, suffix, compound := splitWindowID(raw)
	mapped, ok := m.lookup(TypeSession, thread)
	if !ok {
		return raw
	}
	if compound {
		return mapped + ":" + suffix
	}
	return mapped
}

func (m *Mapping) rewriteCacheKey(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if after, ok := strings.CutPrefix(trimmed, guardianPrefix); ok {
		if mapped, ok := m.lookup(TypeSession, after); ok {
			return guardianPrefix + mapped, true
		}
		return raw, false
	}
	if mapped, ok := m.lookup(TypeSession, trimmed); ok {
		return mapped, true
	}
	return raw, false
}

func (m *Mapping) rewriteTurnMeta(obj map[string]any) bool {
	changed := false
	for field, typ := range turnMetaFieldTypes {
		if v, ok := obj[field].(string); ok {
			if mapped, ok := m.lookup(typ, v); ok && mapped != v {
				obj[field] = mapped
				changed = true
			}
		}
	}
	if v, ok := obj["window_id"].(string); ok {
		if next := m.rewriteWindow(v); next != v {
			obj["window_id"] = next
			changed = true
		}
	}
	return changed
}

func (m *Mapping) rewriteClientMeta(cm map[string]any) bool {
	changed := false
	for field, typ := range clientMetaFieldTypes {
		if v, ok := cm[field].(string); ok {
			if mapped, ok := m.lookup(typ, v); ok && mapped != v {
				cm[field] = mapped
				changed = true
			}
		}
	}
	for _, wk := range []string{"window_id", windowIDHeader} {
		if v, ok := cm[wk].(string); ok {
			if next := m.rewriteWindow(v); next != v {
				cm[wk] = next
				changed = true
			}
		}
	}
	if raw, ok := cm[turnMetadataHeader].(string); ok {
		if nested, valid := parseJSONObject(raw); valid {
			if m.rewriteTurnMeta(nested) {
				cm[turnMetadataHeader] = asciiJSON(nested)
				changed = true
			}
		}
	}
	return changed
}
