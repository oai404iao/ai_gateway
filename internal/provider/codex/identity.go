package codex

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/provider"
)

const turnHeader = "x-codex-turn-metadata"
const windowHeader = "x-codex-window-id"

func (Provider) ReservesSessionHeader(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "session-id", "version", "chatgpt-account-id", "x-openai-fedramp":
		return true
	}
	return strings.HasPrefix(name, "x-codex-")
}

func (Provider) UsesSessionSeed(client clientinfo.Client) bool {
	return client.Kind != clientinfo.Codex || client.Conflict
}

type identity struct {
	derived                                     bool
	mapped                                      bool
	mappedCacheKey                              bool
	installation, session, thread, turn, window string
	settings                                    Settings
}

func opaque(domain string, seed []byte) string {
	sum := sha256.Sum256(append([]byte(domain), seed...))
	id := uuid.UUID(sum[:16])
	id[6] = id[6]&15 | 64
	id[8] = id[8]&63 | 128
	return id.String()
}

func bounded(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 512 {
		return ""
	}
	return v
}

func newIdentity(in provider.Input, s Settings) (identity, error) {
	var i identity
	cred, err := uuid.Parse(in.Credential.ID)
	if err != nil {
		return i, provider.ErrInvalid
	}
	turn, err := uuid.Parse(in.ID)
	if err != nil {
		return i, provider.ErrInvalid
	}
	i.settings = s
	i.turn = turn.String()
	i.installation = opaque("ai-gateway-codex-installation", cred[:])
	i.derived = (Provider{}).UsesSessionSeed(in.Client)
	i.mapped = in.MappedSessionID != ""
	i.mappedCacheKey = in.MappedCacheKey
	if i.derived {
		if i.mapped {
			i.session = in.MappedSessionID
			i.thread = in.MappedSessionID
			i.window = i.thread + ":0"
			return i, nil
		}
		if in.SessionSeed == nil {
			return i, provider.ErrInvalid
		}
		i.session = opaque("codex-session", in.SessionSeed[:])
		i.thread = opaque("codex-thread", in.SessionSeed[:])
		i.window = i.thread + ":0"
		return i, nil
	}
	i.session = bounded(in.Headers.Get("Session-Id"))
	i.thread = bounded(in.Headers.Get("Thread-Id"))
	switch {
	case i.session == "" && i.thread == "":
		if i.mapped {
			i.session = in.MappedSessionID
			i.thread = in.MappedSessionID
		} else {
			seed := append(turn[:], turn[:]...)
			if in.Affinity != nil && !strings.HasPrefix(in.Operation, "images_") {
				seed = in.Affinity[:]
			}
			i.session = opaque("codex-session", seed)
			i.thread = opaque("codex-thread", seed)
		}
	case i.session == "":
		i.session = i.thread
	case i.thread == "":
		i.thread = i.session
	}
	i.window = bounded(in.Headers.Get(windowHeader))
	if i.window == "" {
		i.window = i.thread + ":0"
	}
	return i, nil
}

func text(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func (i identity) set(m map[string]any, key, value string) {
	if i.derived || text(m, key) == "" {
		m[key] = value
	}
}

func parseTurn(raw string) map[string]any {
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if !json.Valid([]byte(raw)) || d.Decode(&m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func (i identity) metadata(m map[string]any, turn bool) string {
	if i.derived {
		pruneTurn(m, true, false)
	}
	m["installation_id"] = i.installation
	i.set(m, "session_id", i.session)
	i.set(m, "thread_id", i.thread)
	i.set(m, "window_id", i.window)
	if turn {
		i.set(m, "turn_id", i.turn)
	}
	m["workspaces"] = map[string]any{i.settings.WorkspacePath: map[string]any{"associated_remote_urls": map[string]string{"origin": i.settings.GitRemoteURL}}}
	return turnJSON(m)
}

func turnJSON(m map[string]any) string {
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

func (i identity) normalize(m, header map[string]any, ws bool) error {
	if m["client_metadata"] == nil {
		m["client_metadata"] = map[string]any{}
	}
	client, ok := m["client_metadata"].(map[string]any)
	if !ok {
		return provider.ErrInvalid
	}
	nested := parseTurn(text(client, turnHeader))
	if !i.mappedCacheKey || text(m, "prompt_cache_key") == "" {
		i.set(m, "prompt_cache_key", i.session)
	}
	if i.derived {
		pruneClient(client, true, false, ws)
	} else {
		// A native root can differ from the cache key. A WS handshake spans many turns.
		i.session = cmp.Or(text(client, "session_id"), text(nested, "session_id"), text(header, "session_id"), i.session)
		i.turn = cmp.Or(text(client, "turn_id"), text(nested, "turn_id"), i.turn)
		if !ws {
			i.turn = cmp.Or(text(header, "turn_id"), i.turn)
			i.set(header, "session_id", i.session)
			header["turn_id"] = i.turn
			client["turn_id"] = i.turn
			nested["turn_id"] = i.turn
		}
	}
	client["x-codex-installation-id"] = i.installation
	i.set(client, "session_id", i.session)
	i.set(client, "thread_id", i.thread)
	i.set(client, "turn_id", i.turn)
	i.set(client, windowHeader, i.window)
	client[turnHeader] = i.metadata(nested, true)
	return nil
}
