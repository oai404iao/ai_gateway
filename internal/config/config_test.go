package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootstrapBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.toml")
	for _, tc := range []struct {
		extra string
		valid bool
	}{
		{"", true},
		{"[plugins]\nexecutable='/opt/connector'\nsha256='" + strings.Repeat("a", 64) + "'", true},
		{"[plugins]\ndirectory='/legacy'", false},
		{"[plugins]\nexecutable='/opt/connector'", false},
		{"[plugins]\nexecutable='relative'\nsha256='" + strings.Repeat("a", 64) + "'", false},
		{"[plugins]\nsha256='" + strings.Repeat("a", 64) + "'", false},
		{"[request_logging]\nqueue_capacity=0", false},
		{"[observability]\nfilter='info'", true},
		{"[observability]\nfilter='ai_gateway=info,ai_gateway::application::proxy=warn,tower_http=warn'", true},
		{"[observability]\nfilter='ai_gateway=verbose'", false},
		{"[observability]\nfilter='ai_gateway::typo=debug'", false},
		{"[observability]\nfilter=''", false},
		{"max_connections=0", false},
	} {
		if err := os.WriteFile(path, []byte("[database]\nurl='postgres://test@127.0.0.1/test'\n"+tc.extra), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if (err == nil) != tc.valid {
			t.Errorf("%s: valid=%t, err=%v", tc.extra, tc.valid, err)
		}
	}
}
