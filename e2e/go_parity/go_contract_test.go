package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func TestFrozenGatewayContracts(t *testing.T) {
	var want struct {
		SHA256, Operations map[string]string
	}
	b, err := os.ReadFile("go_contract.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if len(want.Operations) != 143 || want.SHA256["docs/reference/request-allowlists.json"] == "" {
		t.Fatal("incomplete allowlist or route inventory")
	}
	for _, dir := range []string{"migrations", "migrations/sqlite"} {
		files, err := filepath.Glob("../../" + dir + "/*.sql")
		if err != nil || len(files) == 0 {
			t.Fatal("missing migrations", dir, err)
		}
		for _, file := range files {
			if want.SHA256[strings.TrimPrefix(filepath.ToSlash(file), "../../")] == "" {
				t.Errorf("missing migration fingerprint: %s", file)
			}
		}
	}
	for path, hash := range want.SHA256 {
		b, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Error(err)
			continue
		}
		if fmt.Sprintf("%x", sha256.Sum256(b)) != hash {
			t.Errorf("historical contract changed: %s", path)
		}
	}
	spec, err := os.ReadFile("../../docs/openapi/console-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var path, method string
	for _, line := range strings.Split(string(spec), "\n") {
		switch {
		case strings.HasPrefix(line, "  /"):
			path = strings.TrimSuffix(line[2:], ":")
		case strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     ") && strings.HasSuffix(line, ":"):
			method = strings.ToUpper(strings.TrimSuffix(line[4:], ":"))
		case strings.HasPrefix(line, "      operationId: "):
			name := strings.TrimSpace(strings.TrimPrefix(line, "      operationId: "))
			actual := method + " /console/v1" + path
			if expected := want.Operations[name]; expected != actual {
				t.Errorf("%s: got %q, expected %q", name, actual, expected)
			}
			delete(want.Operations, name)
		}
	}
	for name, path := range want.Operations {
		t.Errorf("missing %s (%s)", name, path)
	}
}

func TestUsageObserverContract(t *testing.T) {
	for _, tc := range []struct {
		op, body, terminal string
		stream, missing    bool
		usage              upstream.Usage
	}{
		{"chat_completion", `{"usage":{"prompt_tokens":7,"prompt_cache_hit_tokens":2,"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":4}}}`, "completed", false, false, upstream.Usage{InputTokens: 7, CachedInputTokens: 2, OutputTokens: 5, ReasoningTokens: 4}},
		{"responses", "event: response.completed\r\ndata: " + `{"response":{"usage":{"input_tokens":5,"output_tokens":1}}}`, "completed", true, false, upstream.Usage{InputTokens: 5, OutputTokens: 1}},
		{"responses", `data: {"type":"response.incomplete","response":{"usage":{"input_tokens":3,"output_tokens":4}}}`, "failed", true, false, upstream.Usage{InputTokens: 3, OutputTokens: 4}},
		{"responses", `data: {"usage":{"input_tokens":3,"output_tokens":4}}`, "", true, true, upstream.Usage{InputTokens: 3, OutputTokens: 4}},
		{"images_edit", `{"usage":{"input_tokens":1,"output_tokens":2}}`, "completed", false, false, upstream.Usage{InputTokens: 1, OutputTokens: 2}},
		{"anthropic_messages", "data: {\"message\":{\"usage\":{\"input_tokens\":1,\"cache_creation_input_tokens\":2}}}\n\ndata: {\"usage\":{\"output_tokens\":4}}\n\nevent: message_stop\n\n", "completed", true, false, upstream.Usage{InputTokens: 3, CacheWriteTokens: 2, OutputTokens: 4}},
	} {
		o := upstream.NewObserver(tc.op, tc.stream)
		for _, b := range []byte(tc.body) {
			o.Push([]byte{b})
		}
		f := o.Finish()
		if f.MissingTerminal != tc.missing || f.Terminal != tc.terminal || f.Usage == nil || *f.Usage != tc.usage {
			t.Errorf("%s: %+v usage=%+v", tc.body, f, f.Usage)
		}
	}
}

func parityBinary(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("GATEWAY_PARITY_BIN")
	if bin == "" {
		t.Skip("set GATEWAY_PARITY_BIN to an absolute path to enable isolated binary checks")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("GATEWAY_PARITY_BIN must be absolute")
	}
	return bin
}

func TestGatewayCLI(t *testing.T) {
	bin := parityBinary(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var version string
	for _, args := range [][]string{{"--version"}, {"-V"}, {"--version", "extra"}, {"bootstrap-admin"}, {"bootstrap-admin", "--password-stdin"}, {"reset-admin-password"}, {"backup-sqlite"}, {"restore-sqlite"}, {"restore-sqlite", "--destination", "snapshot"}} {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
		out, err := cmd.CombinedOutput()
		if len(args) == 1 && (args[0] == "--version" || args[0] == "-V") {
			if err != nil || !strings.HasPrefix(string(out), "ai-gateway ") || version != "" && string(out) != version {
				t.Errorf("%v: %s (%v)", args, out, err)
			}
			version = string(out)
			continue
		}
		if err == nil || ctx.Err() != nil || cmd.ProcessState.ExitCode() < 1 {
			t.Errorf("expected CLI rejection for %v, got %q (%v)", args, out, err)
		}
	}
}
