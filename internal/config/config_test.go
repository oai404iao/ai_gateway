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
		{"[request_limits]\nmax_in_flight_requests=3\nmax_image_requests=1\nmax_downstream_websockets=2", true},
		{"[request_limits]\nmax_in_flight_requests=0", false},
		{"[request_limits]\nmax_image_requests=-1", false},
		{"[request_limits]\nmax_downstream_websockets=0", false},
		{"[request_limits]\ndownstream_websocket_idle_timeout_seconds=60", true},
		{"[request_limits]\ndownstream_websocket_idle_timeout_seconds=0", false},
		{"[request_limits]\ndownstream_websocket_idle_timeout_seconds=-1", false},
		{"[request_limits]\ndownstream_websocket_idle_timeout_seconds=9223372036854775807", false},
		{"[request_limits]\nmax_decoded_input_bytes=268435456", true},
		{"[request_limits]\nmax_decoded_input_bytes=0", false},
		{"[request_limits]\nupload_idle_timeout_seconds=15", true},
		{"[request_limits]\nupload_idle_timeout_seconds=0", false},
		{"[request_limits]\nupload_idle_timeout_seconds=9223372036854775807", false},
		{"[request_limits]\nmax_in_flight_requests=1\nmax_image_requests=2", true},
		{"[request_limits]\nimage_edit_spool_max_bytes=2_147_483_648\nimage_edit_spool_min_free_bytes=6_442_450_944", true},
		{"[request_limits]\nimage_edit_spool_directory=''", false},
		{"[request_limits]\nimage_edit_spool_max_bytes=0", false},
		{"[request_limits]\nimage_edit_spool_min_free_bytes=268_435_456", true},
		{"[request_limits]\nimage_edit_spool_min_free_bytes=0", false},
		{"[request_limits]\nimage_edit_spool_min_free_bytes=-1", false},
		{"[transport]\nsocket='/run/custom.sock'", true},
		{"[transport]\nsocket='relative'", false},
		{"[plugins]\nexecutable='/opt/connector'\nsha256='" + strings.Repeat("a", 64) + "'", false},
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

func TestCancelDrainTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, tc := range []struct {
		entry   string
		want    int
		invalid bool
	}{{"", 2000, false}, {"cancel_drain_timeout_ms=0", 0, false}, {"cancel_drain_timeout_ms=15", 15, false}, {"cancel_drain_timeout_ms=-1", 0, true}, {"cancel_drain_timeout_ms=9223372036854775807", 0, true}} {
		if err := os.WriteFile(path, []byte("[database]\nurl='sqlite://local'\n[forwarding]\n"+tc.entry), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if (err != nil) != tc.invalid || c.Forwarding.CancelDrainMS != tc.want {
			t.Errorf("%s: %d %v", tc.entry, c.Forwarding.CancelDrainMS, err)
		}
	}
}

func TestRequestLimitDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.toml")
	if err := os.WriteFile(path, []byte("[database]\nurl='sqlite://local'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.Limits.ImageSpoolMax != 1<<30 || c.Limits.ImageSpoolMinFree != 5<<30 {
		t.Fatal(c.Limits, err)
	}
	if c.Limits.MaxInFlight != 128 || c.Limits.MaxImages != 2 || c.Limits.MaxDownstreamWS != 128 || c.Limits.MaxInputBytes != 256<<20 || c.Limits.UploadIdleSeconds != 30 {
		t.Fatal(c.Limits)
	}
	if c.Limits.DownstreamWSIdle != 600 {
		t.Fatal(c.Limits.DownstreamWSIdle)
	}
}
