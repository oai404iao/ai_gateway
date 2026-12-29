package maintenance

import (
	"errors"
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func TestSenderRestrictsPurpose(t *testing.T) {
	const base = "https://subscription.test/token"
	n := Network{Send: func(transport.Options, *http.Request) (*http.Response, error) {
		t.Fatal("request left the bound target")
		return nil, nil
	}}
	s, err := n.OpenWithTimeouts(nil, base, "go", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequest("PUT", base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RoundTrip(r); !errors.Is(err, provider.ErrInvalid) {
		t.Fatal("accepted PUT")
	}
	for _, raw := range []string{"https://other.test/token", "https://subscription.test/tokenize", "https://subscription.test/token/%2e%2e/other", "https://subscription.test/token/%252e%252e/other", "https://subscription.test/usage"} {
		r, err := http.NewRequest("POST", raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.RoundTrip(r); !errors.Is(err, provider.ErrInvalid) {
			t.Errorf("accepted %s", raw)
		}
	}
}
