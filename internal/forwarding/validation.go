package forwarding

import (
	_ "embed"
	"encoding/json"
	"math"
	"net/url"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/transport"
)

//go:embed defaults.json
var defaults string

type object = map[string]any

var sections = map[string][]string{
	"general":        {"api_hosts"},
	"upstream":       {"upstream"},
	"request-limits": {"request_limits"},
	"websocket":      {"websocket"},
	"reliability":    {"request_retry", "automatic_disable", "passive_health"},
	"testing":        {"scheduled_testing"},
	"diagnostics":    {"diagnostics"},
	"affinity":       {"session_affinity"},
	"models-sync":    {"models_sync"},
}

var shape = defaultValues()

func defaultValues() object {
	var v object
	if err := json.Unmarshal([]byte(defaults), &v); err != nil {
		panic(err)
	}
	return v
}

func validURL(s string, sync bool) bool {
	u, e := url.Parse(s)
	return e == nil && s == strings.TrimSpace(s) && utf8.RuneCountInString(s) <= 2048 && u.Hostname() != "" && u.User == nil && !strings.Contains(s, "#") && (u.Scheme == "https" || !sync && u.Scheme == "http") && (sync || !strings.Contains(s, "?"))
}

func sameShape(v, ref any) bool {
	if reflect.TypeOf(v) != reflect.TypeOf(ref) {
		return false
	}
	switch x := v.(type) {
	case object:
		want := ref.(object)
		if len(x) != len(want) {
			return false
		}
		for k, w := range want {
			if !sameShape(x[k], w) {
				return false
			}
		}
	case float64:
		return math.Trunc(x) == x && x >= 0 && x <= math.MaxInt32
	}
	return true
}

func valid(v object) bool {
	if !sameShape(v, shape) {
		return false
	}
	hosts := v["api_hosts"].([]any)
	if len(hosts) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, raw := range hosts {
		host, ok := raw.(string)
		if !ok || !validURL(host, false) {
			return false
		}
		u, _ := url.Parse(host)
		u.Host = strings.ToLower(u.Host)
		if u.Path == "" {
			u.Path = "/"
		}
		key := u.String()
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	for section, raw := range v {
		m, ok := raw.(object)
		if !ok {
			continue
		}
		for k, value := range m {
			if n, ok := value.(float64); ok && n < 1 && k != "max_idle_connections" {
				return false
			}
		}
		n := func(k string) int { return int(m[k].(float64)) }
		switch section {
		case "upstream":
			if !transport.ValidKind(m["default_transport"].(string)) {
				return false
			}
		case "websocket":
			if n("max_idle_connections") > 4096 || n("idle_timeout_seconds") > 3600 || n("max_connection_age_seconds") > 3600 {
				return false
			}
		case "request_limits":
			for _, size := range m {
				if size.(float64) > 1<<30 {
					return false
				}
			}
		case "models_sync":
			if !validURL(m["api_url"].(string), true) || !validURL(m["vercel_api_url"].(string), true) || !validURL(m["litellm_api_url"].(string), true) || n("request_timeout_seconds") > 300 || n("max_response_bytes") > 1<<27 || n("max_model_metadata_bytes") > 1<<24 || n("max_selections") > 10000 {
				return false
			}
		case "diagnostics":
			if n("retention_days") > 3650 || n("max_response_body_bytes") > 64<<20 || n("stream_tail_bytes") > 4<<20 {
				return false
			}
		case "request_retry":
			if n("max_retries") > 10 || !validCodes(m["retryable_status_codes"].([]any), true) {
				return false
			}
		case "automatic_disable":
			if !validCodes(m["error_status_codes"].([]any), false) {
				return false
			}
			for _, x := range m["error_message_keywords"].([]any) {
				s, ok := x.(string)
				if !ok || strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > 200 {
					return false
				}
			}
		case "session_affinity":
			for _, x := range m["rules"].([]any) {
				rule, ok := x.(object)
				if !ok || len(rule) != 7 {
					return false
				}
				for _, k := range []string{"name", "enabled", "api_formats", "model_regex", "key_sources", "value_regex", "ttl_seconds"} {
					if _, exists := rule[k]; !exists {
						return false
					}
				}
				sources, _ := rule["key_sources"].([]any)
				for _, src := range sources {
					obj, ok := src.(object)
					if !ok || len(obj) != 2 || obj["type"] == nil || (obj["name"] == nil && obj["pointer"] == nil) {
						return false
					}
				}
			}
		}
	}
	return true
}

func SupportsDisableStatus(status int) bool {
	return status >= 300 && status <= 599 && status != 401 && status != 429
}

func validCodes(codes []any, retry bool) bool {
	if retry && len(codes) > 100 {
		return false
	}
	seen := map[float64]bool{}
	for _, x := range codes {
		n, ok := x.(float64)
		if !ok || math.Trunc(n) != n || n < 100 || n > 599 || retry && (n < 400 || seen[n]) {
			return false
		}
		seen[n] = true
	}
	return true
}
