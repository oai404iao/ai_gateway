package billing

import (
	"math"
	"testing"
	"time"
)

func TestCostVectors(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Price
		u    Usage
		mult []string
		want string
	}{
		{"canonical cache", Price{"1", "0", "0.25", "2", 1}, Usage{5, 3, 1, 2, 1}, nil, "6.25000000"},
		{"sum before rounding", Price{"0.000000005", "0", "0", "0.000000005", 1}, Usage{Input: 1, Output: 1, Reasoning: 1}, nil, "0.00000001"},
		{"unit price before cost", Price{"0.000000000007", "0", "0", "0", 1}, Usage{Input: 15000}, []string{"0.5"}, "0.00000006"},
		{"four factors", Price{"1", "0", "0", "0", 1}, Usage{Input: 1}, []string{"2", "3", "4", "0.25"}, "6.00000000"},
		{"large count", Price{"1", "0", "0", "0", math.MaxInt64}, Usage{Input: math.MaxInt64}, nil, "1.00000000"},
		{"max amount", Price{"999999999999.999999999999", "0", "0", "0", 1}, Usage{Input: 10000}, nil, "9999999999999999.99999999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Calculate(tc.p, tc.u, tc.mult...)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestMidpoints(t *testing.T) {
	for _, tc := range []struct{ base, want string }{{"0.000000000005", "0.000000000002"}, {"0.000000000015", "0.000000000008"}, {"0.000000000025", "0.000000000012"}, {"0.000000000035", "0.000000000018"}} {
		got, err := EffectivePrice(Price{tc.base, "0", "0", "0", 1}, "0.5")
		if err != nil || got.Input != tc.want {
			t.Errorf("%s: %+v %v", tc.base, got, err)
		}
	}
	for _, tc := range []struct{ base, want string }{{"0.005", "0.00000000"}, {"0.015", "0.00000002"}, {"0.025", "0.00000002"}, {"0.035", "0.00000004"}} {
		got, err := Calculate(Price{tc.base, "0", "0", "0", 1000000}, Usage{Input: 1, Output: 1, Reasoning: 1})
		if err != nil || got != tc.want {
			t.Errorf("%s: %s %v", tc.base, got, err)
		}
	}
}

func TestInvalidBilling(t *testing.T) {
	p := Price{"1", "0", "0", "0", 1}
	for _, s := range []string{"", ".5", "5.", "1e2", "1/2", "NaN", "-1", " 1", "+1", "79228162514264337593543950336"} {
		if _, err := EffectivePrice(p, s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for _, u := range []Usage{{Input: -1}, {Cached: 1}, {CacheWrite: 1}, {Reasoning: 1}, {Output: -1}, {Input: math.MaxInt64}} {
		if _, err := Calculate(p, u); err == nil {
			t.Errorf("accepted %+v", u)
		}
	}
	if _, err := EffectivePrice(p, "1000000000000"); err == nil {
		t.Fatal("price overflow")
	}
	if got, err := EffectivePrice(p, "79228162514264337593543950335", "2", "0"); err != nil || got.Input != "0.000000000000" {
		t.Fatal(got, err)
	}
	p.Unit = 0
	if _, err := Calculate(p, Usage{}); err == nil {
		t.Fatal("accepted unit zero")
	}
}

func TestOutputRate(t *testing.T) {
	for _, tc := range []struct {
		total, first int64
		want         string
	}{{3001, 1, "0.3333"}, {1, 2, "1000.0000"}, {32000, 0, "0.0312"}} {
		got, err := OutputRate(1, tc.total, tc.first)
		if err != nil || got != tc.want {
			t.Fatal(got, err)
		}
	}
}

func TestAdvancedEffective(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{
 "long_context_tiers":[{"input_tokens_threshold":10,"input_unit_price":"2","cached_input_unit_price":3,"cache_write_unit_price":4,"output_unit_price":"8"},{"input_tokens_threshold":100,"input_unit_price":5,"cached_input_unit_price":6,"cache_write_unit_price":7}],
 "service_tiers":[{"id":"priority","multiplier":"2"}],
 "request_multipliers":[{"json_pointer":"/reasoning/effort","value":"high","multiplier":2},{"json_pointer":"/background","value":true,"multiplier":"1.5"}],
 "time_multipliers":[{"label":"Sunday night","weekdays":["sunday"],"start_time":"23:00","end_time":"02:00","multiplier":"3"}]
 }`))
	if err != nil {
		t.Fatal(err)
	}
	p := Price{"1", "1", "1", "9", 1000}
	body := []byte(`{"reasoning":{"effort":"high"},"background":true}`)
	for _, tc := range []struct {
		at      string
		input   int64
		peak    bool
		in, out string
	}{{"2026-08-23T22:59:59Z", 9, false, "3.000000000000", "27.000000000000"}, {"2026-08-23T23:00:00Z", 10, true, "18.000000000000", "72.000000000000"}, {"2026-08-24T09:59:59+08:00", 100, true, "45.000000000000", "81.000000000000"}, {"2026-08-24T02:00:00Z", 100, false, "15.000000000000", "27.000000000000"}} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		got, peak, err := a.Effective(p, tc.input, at, body, "fast", "0.5")
		if err != nil || peak != tc.peak || got.Input != tc.in || got.Output != tc.out || got.Unit != 1000 {
			t.Errorf("%s: %+v %t %v", tc.at, got, peak, err)
		}
	}
}

func TestTierValidation(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"service_tiers":[{"id":"priority","multiplier":2},{"id":"flex","multiplier":"0.5","enabled":false}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]string{"": "default", "AUTO": "default", " Fast ": "priority", "priority": "priority"} {
		if got, err := a.ValidateTier(raw); err != nil || got != want {
			t.Errorf("%q: %s %v", raw, got, err)
		}
	}
	for _, s := range []string{" ", "flex", "unknown", "FAST!"} {
		if _, err := a.ValidateTier(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	b, err := ParseAdvanced([]byte(`{"service_tiers":[{"id":"priority","multiplier":2},{"id":"fast","enabled":false,"multiplier":3},{"id":"default","enabled":false,"multiplier":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"fast", "", "auto"} {
		if _, err := b.ValidateTier(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	if EffectiveTier("auto", "priority") != "priority" || EffectiveTier("flex", "priority") != "flex" {
		t.Fatal("wrong executed tier")
	}
}

func TestStoredAutoTier(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"service_tiers":[{"id":"auto","multiplier":7}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := Price{"0", "0", "0", "200000000000", 1}
	if err := a.ValidatePrice(p, "1"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"", "auto", "default"} {
		id, err := a.ValidateTier(raw)
		if err != nil || id != "default" {
			t.Fatalf("%q: %s %v", raw, id, err)
		}
	}
	got, _, err := a.Effective(p, 0, time.Time{}, nil, "auto", "1")
	if err != nil || got.Output != "200000000000.000000000000" {
		t.Fatalf("output %s: %v", got.Output, err)
	}
}

func TestJSONPointer(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"request_multipliers":[{"json_pointer":"/a~1b/~0/0","value":null,"multiplier":2},{"json_pointer":"/x","value":9007199254740993,"multiplier":3}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{`{"a/b":{"~":[null]}}`: "2.000000000000", `{"x":9007199254740992}`: "1.000000000000", `{"x":9007199254740993}`: "3.000000000000"} {
		got, _, err := a.Effective(Price{"1", "0", "0", "0", 1}, 0, time.Time{}, []byte(body), "", "1")
		if err != nil || got.Input != want {
			t.Errorf("%s: %+v %v", body, got, err)
		}
	}
}

func TestRequestMultiplierNumbers(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"request_multipliers":[
		{"json_pointer":"/temperature","value":0.0000001,"multiplier":"0.5"},
		{"json_pointer":"/options","value":{"x":[1,-0,9007199254740993],"y":null},"multiplier":3},
		{"json_pointer":"/other","value":1e-7,"multiplier":5},
		{"json_pointer":"/large","value":1e99999999999999999999,"multiplier":4}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ body, want string }{
		{`{"temperature":1e-7}`, "0.500000000000"},
		{`{"temperature":-1E-7}`, "1.000000000000"},
		{`{"temperature":"0.0000001"}`, "1.000000000000"},
		{`{"options":{"y":null,"x":[1.0,0e9,9007199254740993]}}`, "3.000000000000"},
		{`{"options":{"x":[1,-0,9007199254740992],"y":null}}`, "1.000000000000"},
		{`{"options":{"x":[1,-0,9007199254740993],"z":null}}`, "1.000000000000"},
		{`{"temperature":1e-7,"other":0.00000010}`, "2.500000000000"},
		{`{"large":10e99999999999999999998}`, "4.000000000000"},
	} {
		got, _, err := a.Effective(Price{"1", "0", "0", "0", 1}, 0, time.Time{}, []byte(tc.body), "", "1")
		if err != nil || got.Input != tc.want {
			t.Errorf("%s: input price %s, %v; want %s", tc.body, got.Input, err, tc.want)
		}
	}
}

func TestRejectEquivalentRequestMultipliers(t *testing.T) {
	_, err := ParseAdvancedInput([]byte(`{"request_multipliers":[
		{"json_pointer":"/options","value":[{"x":1}],"multiplier":2},
		{"json_pointer":"/options","value":[{"x":1e0}],"multiplier":3}
	]}`))
	if err == nil {
		t.Fatal("accepted two factors for the same pointer and numeric value")
	}
}

func TestEquivalentNumbersOnDifferentPointers(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"request_multipliers":[
		{"json_pointer":"/x","value":1.0,"multiplier":2},
		{"json_pointer":"/y","value":1E+0,"multiplier":5}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ValidatePrice(Price{"100000000000", "0", "0", "0", 1}, "1"); err != ErrOverflow {
		t.Fatalf("expected both pointers to count toward the price limit, got %v", err)
	}
}

func TestInvalidPolicy(t *testing.T) {
	for _, s := range []string{`null`, `{} {}`, `{"unknown":[]}`, `{"service_tiers":[{"id":"X","multiplier":1}]}`, `{"service_tiers":[{"id":"x","multiplier":0}]}`, `{"service_tiers":[{"id":"x","multiplier":1},{"id":"x","multiplier":2}]}`, `{"request_multipliers":[{"json_pointer":"/service_tier","value":null,"multiplier":1}]}`, `{"request_multipliers":[{"json_pointer":"/~2","value":1,"multiplier":1}]}`, `{"time_multipliers":[{"label":"a","start_time":"23:00","end_time":"01:00","multiplier":1},{"label":"b","start_time":"00:59","end_time":"02:00","multiplier":1}]}`, `{"long_context_tiers":[{"input_tokens_threshold":10,"input_unit_price":1,"cached_input_unit_price":2,"cache_write_unit_price":3},{"input_tokens_threshold":5,"input_unit_price":1,"cached_input_unit_price":2,"cache_write_unit_price":3}]}`} {
		if _, err := ParseAdvanced([]byte(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestPolicyPriceBounds(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"request_multipliers":[{"json_pointer":"/x","value":1,"multiplier":2}],"service_tiers":[{"id":"priority","multiplier":2}],"time_multipliers":[{"label":"peak","start_time":"09:00","end_time":"10:00","multiplier":2}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := Price{"62500000000", "0", "0", "0", 1}
	if err := a.ValidatePrice(p, "1"); err != nil {
		t.Fatal(err)
	}
	if err := a.ValidatePrice(p, "2"); err == nil {
		t.Fatal("did not reject combined multiplier overflow")
	}
	for _, raw := range []string{`{"service_tiers":[{"id":"priority","enabled":null,"multiplier":2}]}`, `{"time_multipliers":[{"label":"peak","weekdays":null,"start_time":"09:00","end_time":"10:00","multiplier":2}]}`} {
		if _, err := ParseAdvanced([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestRequestPriceBounds(t *testing.T) {
	a, err := ParseAdvanced([]byte(`{"request_multipliers":[
		{"json_pointer":"/model","value":"a","multiplier":10},
		{"json_pointer":"/model","value":"b","multiplier":20},
		{"json_pointer":"/model","value":"c","multiplier":5},
		{"json_pointer":"/stream","value":true,"multiplier":2},
		{"json_pointer":"/extra","value":null,"multiplier":0.5}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := Price{"0", "0", "0", "24999999999", 1}
	if err := a.ValidatePrice(p, "1"); err != nil {
		t.Fatal(err)
	}
	got, _, err := a.Effective(p, 0, time.Time{}, []byte(`{"model":"b","stream":true}`), "", "1")
	if err != nil || got.Output != "999999999960.000000000000" {
		t.Fatalf("output %s: %v", got.Output, err)
	}
	p.Output = "25000000000"
	if err := a.ValidatePrice(p, "1"); err != ErrOverflow {
		t.Fatalf("combined price at 10^12: %v", err)
	}
}

func TestExactBoundaries(t *testing.T) {
	const unit = 1_000_000_000_000_000_000
	p := Price{"0.000000005", "0", "0", "0.000000000001", unit}
	got, err := Calculate(p, Usage{Input: unit, Output: 1})
	if err != nil || got != "0.00000001" {
		t.Errorf("above half: %q %v", got, err)
	}
	p = Price{"999999999999.999999999999", "0", "0", "0", unit}
	got, err = Calculate(p, Usage{Input: unit})
	if err != nil || got != "1000000000000.00000000" {
		t.Errorf("large intermediate: %q %v", got, err)
	}
	scaled, err := EffectivePrice(Price{"1", "0", "0", "0", 1}, "0.00000000000050000000000000001", "1")
	if err != nil || scaled.Input != "0.000000000001" {
		t.Errorf("unit price above half: %+v %v", scaled, err)
	}
}
