package codex

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

func readUsage(t *testing.T, body string) provider.QuotaSnapshot {
	t.Helper()
	send := maintenanceSender(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.Path != "/backend-api/wham/usage" {
			t.Fatalf("unexpected usage endpoint %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	q, err := (Provider{}).Usage(t.Context(), send, provider.Account{Credential: provider.Credential{Kind: "oauth", Token: "fixture", Data: CredentialData{}}})
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestUsageScopedWindows(t *testing.T) {
	t.Parallel()
	q := readUsage(t, `{
 "rate_limit":{"allowed":true,"limit_reached":false,
 "primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":1800000000},
 "secondary_window":{"used_percent":84,"limit_window_seconds":604800,"reset_at":1800604800}},
 "additional_rate_limits":[
 {"limit_name":"GPT-5.3-Codex-Spark","metered_feature":"codex_spark","rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100,"limit_window_seconds":900,"reset_at":1800000900}}},
 {"metered_limit_name":"other","rate_limit":{"allowed":false,"limit_reached":true}}]}`)
	if len(q.Limits) != 4 || len(q.Funding) != 1 || len(q.Funding[0].LimitIDs) != 4 || q.Funding[0].Availability != "available" {
		t.Fatalf("wrong constraints: %+v", q)
	}
	p, s, spark, other := q.Limits[0], q.Limits[1], q.Limits[2], q.Limits[3]
	if p.ID != "primary" || *p.UsedRatio != "0.00" || p.Used != nil || p.Capacity != nil || p.Period.Start.Unix() != 1799982000 || s.ID != "secondary" || *s.UsedRatio != "0.84" || *s.Period.DurationSeconds != 604800 || s.Period.ResetAt.Unix() != 1800604800 {
		t.Fatalf("wrong windows: %+v", q.Limits)
	}
	if spark.State != "exhausted" || !spark.Scope.Matches("gpt-5.3-codex-spark", "responses") || spark.Scope.Matches("other", "responses") || other.Scope.MeteredLimitName != "other" || other.Scope.Matches("other", "responses") {
		t.Fatalf("wrong meter scope: %+v", q.Limits)
	}
}

func TestUsageIndependentResources(t *testing.T) {
	t.Parallel()
	q := readUsage(t, `{"rate_limit":{"allowed":false,"limit_reached":true},"credits":{"has_credits":true,"unlimited":false,"balance":"9007199254740993.000000000000001"},"rate_limit_reset_credits":{"available_count":2}}`)
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var saved provider.QuotaSnapshot
	if err = json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	f, b := saved.Funding[0], saved.Balances[0]
	if len(saved.Funding) != 2 || saved.Funding[1].Kind != "extra_credits" || saved.Funding[1].Availability != "available" || saved.Funding[1].BalanceIDs[0] != b.ID || saved.Benefits[0].Status != "available" || f.Availability != "exhausted" || len(f.BalanceIDs) != 0 || *saved.Benefits[0].AvailableCount != 2 {
		t.Fatalf("implied extra spending or reset: %s", raw)
	}
	if *b.Remaining != "9007199254740993.000000000000001" || !*b.HasCredits || *b.Unlimited || b.Kind != "unknown" || b.Unit.CreditID != "codex" {
		t.Fatalf("wrong credits: %s", raw)
	}
	zero := readUsage(t, `{"credits":{"balance":"0","has_credits":false},"rate_limit_reset_credits":{"available_count":0}}`)
	if len(zero.Limits) != 0 || len(zero.Funding) != 1 || zero.Funding[0].Availability != "exhausted" || zero.Benefits[0].Status != "unknown" || *zero.Balances[0].Remaining != "0" || zero.Balances[0].Unlimited != nil || *zero.Benefits[0].AvailableCount != 0 {
		t.Fatalf("lost zero: %+v", zero)
	}
	unlimited := readUsage(t, `{"credits":{"unlimited":true,"balance":null}}`)
	if unlimited.Balances[0].Remaining != nil || !*unlimited.Balances[0].Unlimited || unlimited.Balances[0].HasCredits != nil || len(unlimited.Benefits) != 0 {
		t.Fatalf("invented data: %+v", unlimited)
	}
}

func TestCreditEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ credits, want string }{
		{`{"balance":"0.000000000000000001"}`, "available"},
		{`{"balance":"-0.01","has_credits":true}`, "exhausted"},
		{`{"unlimited":true}`, "available"},
		{`{"has_credits":true}`, "available"},
		{`{"unlimited":false}`, "unknown"},
		{`{"has_credits":false,"balance":"2"}`, "exhausted"},
		{`{"has_credits":true,"unlimited":true,"balance":"0.00"}`, "exhausted"},
		{`{"has_credits":false,"unlimited":false,"balance":"0E-10"}`, "exhausted"},
		{`{"has_credits":true,"balance":"1.25e2"}`, "available"},
		{`{"has_credits":true,"balance":"5e-3"}`, "available"},
	} {
		q := readUsage(t, `{"credits":`+tc.credits+`}`)
		if len(q.Funding) != 1 || q.Funding[0].Availability != tc.want {
			t.Errorf("%s: %+v", tc.credits, q.Funding)
		}
	}
}

func TestSpendControlLimitsOnlyCredits(t *testing.T) {
	t.Parallel()
	q := readUsage(t, `{"rate_limit":{"allowed":true,"limit_reached":false},"credits":{"balance":"42"},"spend_control":{"reached":false,"individual_limit":{"unit":"usd","limit":"9007199254740993.0001","used":"9007199254740993.0000","remaining_percent":1,"reset_at":1800000000}}}`)
	if len(q.Limits) != 1 || len(q.Funding) != 2 || len(q.Funding[0].LimitIDs) != 0 || q.Funding[1].LimitIDs[0] != "spend_control" {
		t.Fatalf("incorrect cap binding: %+v", q)
	}
	l := q.Limits[0]
	if l.State != "available" || l.Unit.Currency != "USD" || *l.Used != "9007199254740993.0000" || *l.Capacity != "9007199254740993.0001" || *l.RemainingPercent != "1" || l.Period.ResetAt.Unix() != 1800000000 {
		t.Fatalf("lost cap: %+v", l)
	}
	for _, cap := range []string{`{"reached":true}`, `{"reached":false,"individual_limit":{"used":"2.000","limit":"2.0"}}`, `{"individual_limit":{"remaining_percent":0,"resets_at":1800000000}}`} {
		q = readUsage(t, `{"rate_limit":{"allowed":true,"limit_reached":false},"credits":{"unlimited":true},"spend_control":`+cap+`}`)
		if q.Funding[0].Availability != "available" || q.Limits[0].State != "exhausted" {
			t.Fatalf("%s: %+v", cap, q)
		}
	}
}

func TestSpendControlUnitsAndWorkspaceDenial(t *testing.T) {
	t.Parallel()
	q := readUsage(t, `{"credits":{"balance":"9.99"},"spend_control":{"reached":false,"individual_limit":{"unit":"future","used":"8","limit":"25","remaining":"17","resets_at":1800000000}},"rate_limit_reached_type":{"type":"workspace_member_credits_depleted"}}`)
	l := q.Limits[0]
	if l.Unit.Kind != "unknown" || *l.Remaining != "17" || l.Period.ResetAt.Unix() != 1800000000 || q.Funding[0].Availability != "exhausted" {
		t.Fatalf("misread workspace: %+v", q)
	}
	q = readUsage(t, `{"spend_control":{"reached":false,"individual_limit":{"limit":"unlimited","used":"7","remaining_percent":100}}}`)
	l = q.Limits[0]
	if l.Unit.Kind != "credit" || !l.Unlimited || l.Capacity != nil || q.Funding[0].Availability != "unknown" {
		t.Fatalf("cap implies balance: %+v", q)
	}
}
