package clientinfo

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestClientSet(t *testing.T) {
	parse := func(raw string) Set {
		t.Helper()
		s, err := ParseSet([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	all := parse(`[]`)
	if all != (Set{}) || !all.Allows("future", true) || all.List() == nil {
		t.Fatal("empty array must be unrestricted")
	}
	explicit := parse(`["other","dsh","omp","zcode","grok_build","pi","opencode","claude_code","codex"]`)
	if !slices.Equal(explicit.List(), Kinds()) || explicit.Allows("future", false) || explicit.Allows(Other, true) {
		t.Fatal("explicit selection is not unrestricted")
	}
	other := parse(`["other"]`)
	if !other.Allows(Other, false) || other.Allows(Pi, false) || other.Allows(Other, true) {
		t.Fatal("other must not match recognized or conflicting clients")
	}
	data, err := json.Marshal([]Set{all, parse(`["pi","codex"]`)})
	if err != nil || string(data) != `[[],["codex","pi"]]` {
		t.Fatalf("unexpected encoding: %s, %v", data, err)
	}
	for _, raw := range []string{"", "null", `{}`, `"pi"`, `[] []`, `[null]`, `["pi",null]`, `["Pi"]`, `["unknown"]`, `["pi","pi"]`} {
		if _, err := ParseSet([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
