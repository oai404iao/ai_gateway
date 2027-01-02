package continuation

import (
	"strings"
	"testing"
)

func recordOutputs(t *testing.T, full Effective, items ...string) Proof {
	t.Helper()
	r := NewRecorder(full, "", false)
	feed(t, r, created("R"))
	for j, item := range items {
		feed(t, r, done(j, item))
	}
	feed(t, r, completed("R", items...))
	return success(t, r, "R")
}

func TestClientReplay(t *testing.T) {
	const original = `{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"hello","logprobs":[],"annotations":null}]}`
	const replay = `{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"hello"}]}`
	const reason = `{"type":"reasoning","id":"rs_2","status":"completed","content":[],"summary":[{"type":"summary_text","text":"thinking"}],"encrypted_content":"cipher"}`
	const summary = `{"type":"reasoning","id":"rs_2","summary":[{"type":"summary_text","text":"thinking"}],"encrypted_content":"cipher"}`
	for _, client := range []string{"codex", "opencode", "pi", "other"} {
		t.Run(client, func(t *testing.T) {
			profile, ok := SourceProfile("responses", client)
			check(t, ok, true)
			proof := recordOutputs(t, request(t, profile, user), reason, original)
			compare := func(a, b string) Decision {
				return Compare(request(t, profile, user, a, b, user), []Proof{proof})
			}
			check(t, compare(reason, original).Kind, "exact")
			if client == "other" {
				check(t, compare(summary, replay).Reason, Reason("echo_changed"))
				return
			}
			check(t, compare(summary, replay), Decision{Index: 0, From: 3, Kind: client + "_replay"})
			for _, word := range []string{"msg_1", "hello", "commentary", "assistant", "completed"} {
				check(t, compare(summary, strings.Replace(replay, word, "changed", 1)).Reason, Reason("echo_changed"))
			}
			for _, word := range []string{"rs_2", "thinking", "cipher"} {
				check(t, compare(strings.Replace(summary, word, "changed", 1), replay).Reason, Reason("echo_changed"))
			}
			for _, field := range []string{`"annotations":[{}]`, `"logprobs":[{}]`, `"extra":null`} {
				check(t, compare(summary, strings.Replace(replay, `"text":`, field+`,"text":`, 1)).Reason, Reason("echo_changed"))
			}
		})
	}
}

func TestReencodedArguments(t *testing.T) {
	const original = `{"type":"function_call","id":"fc_1","call_id":"c","name":"func","namespace":"ns","arguments":"{ \"z\": [1,2], \"obj\":{\"x\":\"\\u0061\",\"y\":0}}"}`
	const replay = `{"type":"function_call","id":"fc_1","call_id":"c","name":"func","namespace":"ns","arguments":"{\"obj\":{\"y\":0,\"x\":\"a\"},\"z\":[1,2]}"}`
	for _, profile := range []Profile{Strict, Codex, Pi, OpenCode} {
		p := recordOutputs(t, request(t, profile, user), original)
		compare := func(echo string) Decision {
			return Compare(request(t, profile, user, echo, result), []Proof{p})
		}
		check(t, compare(original).Kind, "exact")
		if profile == Strict || profile == Codex {
			check(t, compare(replay).Reason, Reason("echo_changed"))
			continue
		}
		check(t, compare(replay).From, 2)
		for _, value := range []string{`"fc_1"`, `"c"`, `"func"`, `"ns"`} {
			check(t, compare(strings.Replace(replay, value, `"other"`, 1)).Reason, Reason("echo_changed"))
		}
		wrongType := strings.Split(replay, `"arguments"`)[0] + `"arguments":{"obj":{"y":0,"x":"a"},"z":[1,2]}}`
		check(t, compare(wrongType).Reason, Reason("echo_changed"))
	}
}

func TestCodexHistoryStamp(t *testing.T) {
	turn := func(id string, items ...string) Effective {
		full, why := Parse([]byte(`{"client_metadata":{"turn_id":"`+id+`"},"input":[`+strings.Join(items, ",")+`]}`), Codex)
		check(t, why, Reason(""))
		return full
	}
	stamp := func(meta string) string {
		return `{"internal_chat_message_metadata_passthrough":{` + meta + `},` + msg[1:]
	}
	first := recordOutputs(t, turn("T1", user), stamp(`"content_token_count":16`))
	other := recordOutputs(t, turn("other", user), msg)
	replay := stamp(`"turn_id":"T1","create_time":1730000000.25`)
	second := turn("T2", user, replay, user)
	check(t, Compare(second, []Proof{other, first}), Decision{Index: 1, From: 2, Kind: "codex_replay"})
	check(t, Compare(second, []Proof{first, other}).Index, 0)
	for _, meta := range []string{`"turn_id":"foreign"`, `"turn_id":"T1","tool_calls_complete":true`} {
		check(t, Compare(turn("T2", user, stamp(meta), user), []Proof{first}).Reason, Reason("echo_changed"))
	}
	proof := recordOutputs(t, second, msg)
	check(t, Compare(turn("T3", user, msg, user, msg, user), []Proof{proof}).Reason, Reason("base_changed"))
}

func TestCompareReasons(t *testing.T) {
	p := recordOutputs(t, request(t, Pi, user), call)
	input := request(t, Pi, user, compact, result)
	stale := p
	stale.Version++
	check(t, Compare(input, []Proof{stale}).Reason, Reason("version_changed"))
	check(t, Compare(request(t, Strict, user, call, result), []Proof{p}).Reason, Reason("profile_changed"))
	check(t, Compare(request(t, Pi, user), []Proof{p}).Reason, Reason("echo_missing"))
	exact := recordOutputs(t, request(t, Pi, user), compact)
	check(t, Compare(input, []Proof{p, exact}).Reason, Reason("ambiguous"))
	for _, suffix := range []string{user, result + `,` + result,
		`{"type":"function_call_output","call_id":"other","output":"ok"}`,
		`{"type":"function_call_output","call_id":"c","name":"other","output":"ok"}`,
		`{"type":"function_call_output","call_id":"c","status":"in_progress","output":"ok"}`,
		`{"type":"custom_tool_call_output","call_id":"c","output":"ok"}`,
	} {
		bad := request(t, Pi, user, compact, suffix)
		check(t, Compare(bad, []Proof{p, stale}).Reason, Reason("invalid_tool_output"))
		check(t, Compare(bad, []Proof{stale, p}).Reason, Reason("invalid_tool_output"))
	}
	collision := recordOutputs(t, request(t, Pi, user, call, result), call, msg)
	bad := request(t, Pi, user, call, result, call, msg, result)
	check(t, Compare(bad, []Proof{collision}).Reason, Reason("invalid_tool_output"))
}

func TestAppendedInstructions(t *testing.T) {
	p := recordOutputs(t, request(t, Strict, user), msg)
	const developer = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"new context"}]}`
	const system = `{"role":"system","content":"update"}`
	full := request(t, Strict, user, msg, developer, system, user)
	decision := Compare(full, []Proof{p})
	check(t, decision, Decision{Index: 0, From: 2, Kind: "exact"})
	check(t, string(full.Suffix(decision.From)), `[`+developer+`,`+system+`,`+user+`]`)
	for _, suffix := range []string{
		`{"type":"message","role":"developer","content":[{"type":"item_reference","id":"old"}]}`,
		`{"role":"developer","call_id":"old","content":"update"}`,
		`{"role":"system","content":"update","status":"in_progress"}`,
		`{"role":"assistant","content":"update"}`,
	} {
		check(t, Compare(request(t, Strict, user, msg, suffix), []Proof{p}).Reason, Reason("invalid_suffix"))
	}
}

func TestCustomToolResult(t *testing.T) {
	const tool = `{"type":"custom_tool_call","id":"ctc_1","name":"patch","call_id":"c","input":"{ \"x\": 1 }"}`
	const output = `{"type":"custom_tool_call_output","name":"patch","call_id":"c","output":[{"type":"input_text","text":"ok"}]}`
	p := recordOutputs(t, request(t, OpenCode, user), tool)
	compare := func(echo string, suffix ...string) Decision {
		return Compare(request(t, OpenCode, append([]string{user, echo}, suffix...)...), []Proof{p})
	}
	check(t, compare(tool, output).From, 2)
	check(t, compare(strings.ReplaceAll(tool, " ", ""), output).Reason, Reason("echo_changed"))
	check(t, compare(tool, result).Reason, Reason("invalid_tool_output"))
	check(t, compare(tool, output, output).Reason, Reason("invalid_tool_output"))
	check(t, compare(tool, strings.Replace(output, `"c"`, `"old"`, 1)).Reason, Reason("invalid_tool_output"))
	check(t, compare(tool, strings.Replace(output, `"patch"`, `"other"`, 1)).Reason, Reason("invalid_tool_output"))
}
