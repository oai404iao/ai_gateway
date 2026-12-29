// Package clientinfo interprets untrusted inbound hints, not credentials.
package clientinfo

import (
	"net/http"
	"slices"
	"strings"
)

type Kind string

const (
	Codex      Kind = "codex"
	ClaudeCode Kind = "claude_code"
	OpenCode   Kind = "opencode"
	Pi         Kind = "pi"
	GrokBuild  Kind = "grok_build"
	ZCode      Kind = "zcode"
	OMP        Kind = "omp"
	DSH        Kind = "dsh"
	Other      Kind = "other"
)

func Kinds() []Kind {
	return []Kind{Codex, ClaudeCode, OpenCode, Pi, GrokBuild, ZCode, OMP, DSH, Other}
}

type Client struct {
	Kind     Kind
	Conflict bool
}

type matches []Kind

func (c *matches) add(k Kind) {
	if !slices.Contains(*c, k) {
		*c = append(*c, k)
	}
}

func (c matches) client() Client {
	if len(c) > 1 {
		return Client{Conflict: true}
	}
	return Client{Kind: c[0]}
}

type signals map[string][]string

func collect(h http.Header) signals {
	s := make(signals)
	for key, values := range h {
		name := strings.ToLower(key)
		switch name {
		case "connection", "user-agent", "originator", "x-gateway-client", "x-claude-code-session-id",
			"x-opencode-session-id", "x-grok-client-identifier", "x-grok-session-id", "x-zcode-app-version",
			"x-title", "x-deepseek-harness-session-id", "session-id", "x-session-id", "session_id",
			"x-session-affinity", turnSource, "x-codex-window-id", "x-codex-turn-state", "x-codex-parent-thread-id":
			s[name] = append(s[name], values...)
		}
	}
	for _, line := range s["connection"] {
		for name := range strings.SplitSeq(line, ",") {
			delete(s, strings.ToLower(strings.TrimSpace(name)))
		}
	}
	return s
}

func Identify(h http.Header) Client { return collect(h).identify().client() }

func (s signals) identify() matches {
	var c matches
	var pi bool
	for _, ua := range s["user-agent"] {
		ua = strings.ToLower(strings.TrimSpace(ua))
		if strings.HasPrefix(ua, "codex ") {
			c.add(Codex)
		}
		for product := range strings.FieldsSeq(withoutComments(ua)) {
			name, version, _ := strings.Cut(product, "/")
			if codexProduct(name) {
				c.add(Codex)
			}
			if version == "" {
				continue
			}
			switch name {
			case "claude-cli":
				c.add(ClaudeCode)
			case "opencode":
				c.add(OpenCode)
			case "pi":
				pi = true
			case "grok-shell":
				c.add(GrokBuild)
			case "zcode":
				c.add(ZCode)
			case "omp":
				c.add(OMP)
			case "deepseek-harness":
				c.add(DSH)
			}
		}
	}
	for _, v := range s["originator"] {
		v = strings.ToLower(strings.TrimSpace(v))
		if codexProduct(v) || strings.HasPrefix(v, "codex ") {
			c.add(Codex)
		}
	}
	if len(s["x-claude-code-session-id"]) > 0 {
		c.add(ClaudeCode)
	}
	if len(s["x-opencode-session-id"]) > 0 {
		c.add(OpenCode)
	}
	if len(s["x-deepseek-harness-session-id"]) > 0 {
		c.add(DSH)
	}
	for _, v := range s["x-grok-client-identifier"] {
		if strings.EqualFold(strings.TrimSpace(v), "grok-shell") {
			c.add(GrokBuild)
		}
	}
	if slices.ContainsFunc(s["x-zcode-app-version"], func(v string) bool { return strings.TrimSpace(v) != "" }) {
		for _, v := range s["x-title"] {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "z code@cli", "z code@electron":
				c.add(ZCode)
			}
		}
	}
	for _, line := range s["x-gateway-client"] {
		for v := range strings.SplitSeq(line, ",") {
			if k := Kind(strings.TrimSpace(v)); slices.Contains(Kinds(), k) {
				c.add(k)
			}
		}
	}
	// Codex wire headers (e.g. from pi-codex plugins) identify Codex traffic when no other client matched.
	if len(c) == 0 && s.hasCodexWireHeader() {
		c.add(Codex)
	}
	// pi-ai also emits pi/… when embedded in another application.
	if len(c) == 0 && pi {
		c.add(Pi)
	}
	if len(c) == 0 {
		c.add(Other)
	}
	return c
}

func codexProduct(name string) bool {
	return name == "codex_cli_rs" || name == "codex-tui" || name == "codex_vscode"
}

func (s signals) hasCodexWireHeader() bool {
	for _, raw := range s[turnSource] {
		var turn Info
		turn.metadata(turnSource, []byte(raw), nil)
		if turn.Source != "" && !turn.Invalid {
			return true
		}
	}
	piOriginator := slices.ContainsFunc(s["originator"], func(v string) bool {
		return strings.EqualFold(strings.TrimSpace(v), "pi")
	})
	if !piOriginator {
		return false
	}
	for _, name := range []string{turnSource, "x-codex-window-id", "x-codex-turn-state", "x-codex-parent-thread-id"} {
		if slices.ContainsFunc(s[name], func(v string) bool { return strings.TrimSpace(v) != "" }) {
			return true
		}
	}
	return false
}

// A User-Agent comment can contain nested comments and quoted parentheses.
func withoutComments(ua string) string {
	if !strings.Contains(ua, "(") {
		return ua
	}
	depth, escaped := 0, false
	return strings.Map(func(r rune) rune {
		if depth == 0 && r != '(' {
			return r
		}
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth == 0 {
				return ' '
			}
		}
		return -1
	}, ua)
}
