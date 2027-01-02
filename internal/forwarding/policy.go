package forwarding

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/affinity"
)

type Settings struct {
	Hosts []string `json:"api_hosts"`
	Sync  struct {
		URL        string `json:"api_url"`
		VercelURL  string `json:"vercel_api_url"`
		LiteLLMURL string `json:"litellm_api_url"`
		Timeout    int    `json:"request_timeout_seconds"`
		Size       int    `json:"max_response_bytes"`
		Metadata   int    `json:"max_model_metadata_bytes"`
		Limit      int    `json:"max_selections"`
	} `json:"models_sync"`
	Test        ProbeSchedule   `json:"scheduled_testing"`
	Disable     DisablePolicy   `json:"automatic_disable"`
	Diagnostics Diagnostics     `json:"diagnostics"`
	Affinity    affinity.Policy `json:"-"`
	AffinityRaw json.RawMessage `json:"session_affinity"`
	WS          struct {
		Idle int `json:"max_idle_connections"`
		TTL  int `json:"idle_timeout_seconds"`
		Age  int `json:"max_connection_age_seconds"`
	} `json:"websocket"`
	Limits struct {
		Body int64 `json:"proxy_body_bytes"`
		WS   int64 `json:"websocket_message_bytes"`
		Edit int64 `json:"image_edit_body_bytes"`
		File int64 `json:"image_edit_file_bytes"`
	} `json:"request_limits"`
	Retry struct {
		Enabled bool  `json:"enabled"`
		Max     int   `json:"max_retries"`
		Status  []int `json:"retryable_status_codes"`
	} `json:"request_retry"`
	Upstream struct {
		DefaultTransport string `json:"default_transport"`
		Connect          int    `json:"connect_timeout_seconds"`
		Head             int    `json:"response_header_timeout_seconds"`
		Images           int    `json:"images_response_header_timeout_seconds"`
		Search           int    `json:"standalone_web_search_response_header_timeout_seconds"`
		Idle             int    `json:"stream_idle_timeout_seconds"`
	} `json:"upstream"`
	Health struct {
		Threshold int `json:"connection_failure_threshold"`
		Cooldown  int `json:"cooldown_seconds"`
	} `json:"passive_health"`
}

func (s *Settings) TransportKind(override string) string {
	if override != "" {
		return override
	}
	return s.Upstream.DefaultTransport
}

type Diagnostics struct {
	Capture    bool `json:"capture_anomalies"`
	Full       bool `json:"capture_upstream_response"`
	SkipImages bool `json:"skip_image_operations"`
	MaxBody    int  `json:"max_response_body_bytes"`
	Tail       int  `json:"stream_tail_bytes"`
	Days       int  `json:"retention_days"`
}

type DisablePolicy struct {
	Enabled  bool     `json:"enabled"`
	Status   []int    `json:"error_status_codes"`
	Keywords []string `json:"error_message_keywords"`
}

type ProbeSchedule struct {
	Mode    string `json:"mode"`
	Recover bool   `json:"auto_recover"`
	Minutes int    `json:"interval_minutes"`
	Prompt  string `json:"prompt"`
}

func (s ProbeSchedule) Valid() bool {
	return (s.Mode == "off" || s.Enabled()) && s.Minutes > 0 && s.Minutes <= int((1<<63-1)/time.Minute) && strings.TrimSpace(s.Prompt) != "" && utf8.RuneCountInString(s.Prompt) <= 4000
}

func (s ProbeSchedule) Enabled() bool { return s.Mode == "global" || s.Mode == "failure_only" }

func Defaults() string { return defaults }

func withSyncDefaults(v object) object {
	sync, ok := v["models_sync"].(object)
	dSync := shape["models_sync"].(object)
	if !ok || len(sync) >= len(dSync) {
		return v
	}
	v = maps.Clone(v)
	sync = maps.Clone(sync)
	v["models_sync"] = sync
	for _, k := range []string{"vercel_api_url", "litellm_api_url"} {
		if _, exists := sync[k]; !exists {
			sync[k] = dSync[k]
		}
	}
	return v
}

// Parse returns the effective runtime settings and the stored policy without defaults.
func Parse(raw []byte) (Settings, object, error) {
	return parse(raw, true)
}

func parse(raw []byte, allowLegacySync bool) (Settings, object, error) {
	var cfg Settings
	var stored object
	if !utf8.Valid(raw) || json.Unmarshal(raw, &stored) != nil {
		return Settings{}, nil, errors.New("invalid forwarding policy")
	}
	effective := stored
	if allowLegacySync {
		effective = withSyncDefaults(stored)
	}
	if !valid(effective) {
		return Settings{}, nil, errors.New("invalid forwarding policy")
	}
	marshaled, mErr := json.Marshal(effective)
	if mErr != nil || json.Unmarshal(marshaled, &cfg) != nil || !cfg.Test.Valid() {
		return Settings{}, nil, errors.New("invalid forwarding policy")
	}
	var err error
	cfg.Affinity, err = affinity.Parse(cfg.AffinityRaw)
	if err != nil {
		return Settings{}, nil, err
	}
	return cfg, stored, nil
}

func KnownSection(section string) bool { return sections[section] != nil }

func Replace(v object, section string, patch object) []byte {
	keys := sections[section]
	if keys == nil {
		return nil
	}
	if patch == nil {
		d := defaultValues()
		for _, k := range keys {
			v[k] = d[k]
		}
	} else if section == "general" || section == "reliability" {
		if len(patch) != len(keys) {
			return nil
		}
		for _, k := range keys {
			v[k] = patch[k]
		}
	} else {
		v[keys[0]] = patch
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	cfg, _, err := parse(raw, section != "models-sync")
	if err != nil {
		return nil
	}
	if section == "reliability" {
		for _, status := range cfg.Disable.Status {
			if !SupportsDisableStatus(status) {
				return nil
			}
		}
	}
	return raw
}
