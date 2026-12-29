package provider_test

import (
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func TestValidatePreparedTarget(t *testing.T) {
	const base = "https://example.test/api"
	for _, suffix := range []string{"/%2e%2e", "/%5cother", "%2Fresponses"} {
		req, err := http.NewRequest("POST", base+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		if provider.Validate(req, base) == nil {
			t.Errorf("accepted %s", suffix)
		}
	}
}
