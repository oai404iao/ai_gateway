package continuation

import (
	"fmt"
	"strings"
	"testing"
)

const (
	user   = `{"role":"user","content":"hi"}`
	call   = `{"type":"function_call","call_id":"c","arguments":"{ \"x\": 1 }","name":"f"}`
	result = `{"type":"function_call_output","call_id":"c","output":"ok"}`
)

func check[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func request(t *testing.T, profile Profile, items ...string) Effective {
	t.Helper()
	full, reason := Parse([]byte(`{"model":"m","stream":true,"input":[`+strings.Join(items, ",")+`]}`), profile)
	check(t, reason, Reason(""))
	return full
}

func TestShapeAndSuffix(t *testing.T) {
	parse := func(turn, window, n string) Effective {
		b := `{"client_metadata":{"turn_id":"` + turn + `","x-codex-turn-metadata":"{\"turn_id\":\"` + turn + `\",\"window_id\":\"` + window + `\"}"},"input":[` + user + `,  ` + result + ` ],"tools":[{"n":` + n + `}]}`
		full, r := Parse([]byte(b), Strict)
		check(t, r, Reason(""))
		return full
	}
	a := parse("1", "a", "1")
	check(t, string(a.Suffix(1)), `[`+result+` ]`)
	check(t, a.Shape, parse("2", "a", "1").Shape)
	check(t, a.Shape == parse("1", "b", "1").Shape, false)
	check(t, a.Shape == parse("1", "a", "1.0").Shape, false)
	check(t, Scope("ab", "c") == Scope("a", "bc"), false)
	check(t, request(t, Strict, user).Base, request(t, Strict, `{"content":"h\u0069","role":"user"}`).Base)
}

func TestInvalidHistory(t *testing.T) {
	check(t, ValidJSON([]byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"id\":1,\"id\":2}"}}`)), false)
	check(t, ValidJSON([]byte(`{"input":[{"key":1,"\u006bey":2}]}`)), false)
	for _, s := range []string{`{"a":1,"\u0061":2}`, `{"value":"\ud800"}`, "{\"value\":\"\xff\"}"} {
		check(t, ValidJSON([]byte(s)), false)
		_, r := Parse([]byte(`{"input":[`+s+`]}`), Strict)
		check(t, r, Reason("unsupported"))
	}
}

func TestPiArgumentsKeepLexemes(t *testing.T) {
	for _, pair := range [][2]string{
		{`{"x": 9007199254740992}`, `{"x":9007199254740993}`},
		{`{"x": 1.0}`, `{"x":1}`},
		{`{"x": "a b"}`, `{"x":"ab"}`},
		{`{"x":[1,2]}`, `{"x":[2,1]}`},
		{`{"a":{"x":1, "x":2}}`, `{"a":{"x":1,"x":2}}`},
		{`{"a":{"x":1, "\u0078":2}}`, `{"a":{"x":2}}`},
		{`{"a":"\ud800"}`, `{"a":"\ufffd"}`},
		{`[1, 2]`, `[1,2]`},
	} {
		fn := func(s string) string {
			return fmt.Sprintf(`{"type":"function_call","call_id":"c","name":"f","arguments":%q}`, s)
		}
		o := fn(pair[0])
		r := NewRecorder(request(t, Pi, user), "", false)
		feed(t, r, created("R"), done(0, o), completed("R", o))
		p := success(t, r, "R")
		check(t, Compare(request(t, Pi, user, fn(pair[1]), result), []Proof{p}).Index, -1)
		check(t, Compare(request(t, Pi, user, o, result), []Proof{p}).Kind, "exact")
	}
}
