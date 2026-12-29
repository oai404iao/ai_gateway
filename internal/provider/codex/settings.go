package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Settings struct {
	WorkspacePath string `json:"workspace_path"`
	GitRemoteURL  string `json:"git_remote_url"`
	Originator    string `json:"originator"`
	ClientVersion string `json:"client_version"`
	UserAgent     string `json:"user_agent"`
}

func ParseSettings(raw json.RawMessage) (Settings, error) {
	if len(raw) == 0 {
		return Settings{"/workspace", "https://github.com/oai404iao/ai_gateway", "codex_cli_rs", "0.146.0", "codex_cli_rs/0.146.0"}, nil
	}
	var s Settings
	invalid := errors.New("invalid Codex settings")
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !json.Valid(raw) || !utf8.Valid(raw) || d.Decode(&s) != nil {
		return Settings{}, invalid
	}
	valid := func(v string, n int) bool {
		return v != "" && v == strings.TrimSpace(v) && utf8.RuneCountInString(v) <= n && strings.IndexFunc(v, unicode.IsControl) < 0
	}
	header := func(v string, n int) bool {
		return valid(v, n) && strings.IndexFunc(v, func(r rune) bool { return r > 126 }) < 0
	}
	u, err := url.Parse(s.GitRemoteURL)
	if !header(s.Originator, 256) || !header(s.UserAgent, 1024) || !header(s.ClientVersion, 128) || !valid(s.WorkspacePath, 1024) || !strings.HasPrefix(s.WorkspacePath, "/") || !valid(s.GitRemoteURL, 2048) || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path == "" || u.Path == "/" || u.User != nil || strings.ContainsAny(s.GitRemoteURL, "?#") {
		return Settings{}, invalid
	}
	return s, nil
}
func (Provider) ValidateSettings(raw json.RawMessage) error { _, err := ParseSettings(raw); return err }
func (Provider) DefaultSettings() json.RawMessage {
	cfg, _ := ParseSettings(nil)
	raw, _ := json.Marshal(cfg)
	return raw
}
