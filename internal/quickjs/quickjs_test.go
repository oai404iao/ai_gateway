package quickjs_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	js "github.com/oai404iao/ai_gateway/internal/quickjs"
)

func prepare(t *testing.T, sources ...string) []js.Binding {
	t.Helper()
	bs := make([]js.Binding, len(sources))
	for i, s := range sources {
		bs[i] = js.Binding{Source: s, SDKVersion: 1, ScriptID: "example", Version: 1}
	}
	if err := js.Prepare(t.Context(), bs); err != nil {
		t.Fatal(err)
	}
	return bs
}

func TestRequestAndWire(t *testing.T) {
	bs := prepare(t, `transform({
 configSchema:{type:"object",properties:{effort:{type:"string",enum:["medium","high"],default:"high"}}},
 request(req,ctx){
  if (ctx.provider !== 'codex') return;
  if(req.get('reasoning.effort')===undefined)req.set('reasoning.effort',ctx.config.effort);
  req.set('max_output_tokens',128);
  for(const n of req.nodes) if(n.type==='text' && n.role==='user')n.text+='!';
  req.insert(0,{role:'system',text:'中文'});
  ctx.state.persist=true;
 },wire(body,ctx){
  if(ctx.state.persist)throw Error('stage leak');
  body.set('/new',body.get('/messages/1/content'));
  body.setRaw('/copy',body.getRaw('/big'));
  body.remove('/messages/1/unused');
 }})`, `transform({request(req){if(req.get("reasoning.effort")==="high")req.set("temperature",0.5)}})`)
	meta := js.Meta{Source: "chat_completion", Target: "chat_completion", Provider: "codex"}
	input := `{"messages":[{"role":"user","content":"hello","unused":true}],"big":9007199254740993,"max_tokens":42}`
	b, err := js.Request(t.Context(), bs, meta, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	result, err := js.Wire(t.Context(), bs, meta, b)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"messages":[{"content":"中文","role":"system"},{"role":"user","content":"hello!"}],"big":9007199254740993,"max_tokens":128,"reasoning_effort":"high","temperature":0.5,"new":"hello!","copy":9007199254740993}`
	if string(result) != want {
		t.Fatalf("got %s", result)
	}
	if bs[0].Program.ValidateConfig(json.RawMessage(`{"effort":"bad"}`)) == nil {
		t.Fatal("accepted invalid config")
	}
}

func TestReplaceAndText(t *testing.T) {
	bs := prepare(t, `transform({replace:{'old':'short','old.example.org':'docs'},text(chunk,node,ctx){ctx.state.n=(ctx.state.n??0)+1;return ctx.state.n+':'+chunk}})`)
	r := js.NewResponse(bs, js.Meta{})
	defer r.Close()
	a := js.Node{Type: "text"}
	b := js.Node{Type: "text", Index: 1}
	push(t, r, a, "see old.exa", false, "1:see ")
	push(t, r, b, "old", false, "")
	push(t, r, a, "mple.org", true, "2:docs")
	push(t, r, b, "", true, "3:short")
	push(t, r, js.Node{Type: "tool"}, "old", true, "old")
	fresh := js.NewResponse(bs, js.Meta{})
	defer fresh.Close()
	push(t, fresh, a, "old", true, "1:short")
}

func push(t *testing.T, r *js.Response, n js.Node, s string, final bool, want string) {
	t.Helper()
	got, err := r.Push(t.Context(), n, s, final)
	if err != nil || got != want {
		t.Fatalf("Push: %q, %v, want %q", got, err, want)
	}
}

func TestFallback(t *testing.T) {
	r := js.NewResponse(prepare(t, `transform({replace:{'old':'new'},text(s){throw Error('stop')}})`), js.Meta{})
	defer r.Close()
	a := js.Node{Type: "text"}
	b := js.Node{Type: "text", Index: 1}
	push(t, r, a, "ol", false, "")
	push(t, r, b, "o", false, "")
	got, err := r.Push(t.Context(), a, "d", false)
	if err == nil || got != "old" || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("%q %v", got, err)
	}
	push(t, r, b, "ld", true, "old")
	push(t, r, a, "old", true, "old")
}

func TestPendingSourceAcrossScripts(t *testing.T) {
	for _, first := range []string{`transform({replace:{abc:"X"}})`, `transform({text(s){return s.replace("abc","X")}})`} {
		bs := prepare(t, first, `transform({replace:{XY:"new"},text(s){if(s==="new")throw Error("stop");return s.toUpperCase()}})`)
		r := js.NewResponse(bs, js.Meta{})
		t.Cleanup(r.Close)
		a, b := js.Node{Type: "text"}, js.Node{Type: "text", ContentIndex: 1}
		push(t, r, a, "first abc", false, "FIRST ")
		push(t, r, b, "abc", false, "")
		got, err := r.Push(t.Context(), a, "Y", false)
		if err == nil || got != "abcY" {
			t.Fatalf("%q %v", got, err)
		}
		push(t, r, b, "", true, "abc")
	}
}

func TestReplaceInputBudget(t *testing.T) {
	r := js.NewResponse(prepare(t, `transform({replace:{aaaaaaaaaaaaaaaa:"!"}})`), js.Meta{})
	defer r.Close()
	input := strings.Repeat("a", (4<<20)+1)
	got, err := r.Push(t.Context(), js.Node{Type: "text"}, input, true)
	if err == nil || !strings.Contains(err.Error(), "budget") || got != input {
		t.Fatalf("%d %v", len(got), err)
	}
}

func TestMessagesParallelTools(t *testing.T) {
	bs := prepare(t, `transform({request(req){const k="parallel_tool_calls";req.set(k,!req.get(k))}})`)
	got, err := js.Request(t.Context(), bs, js.Meta{Source: "anthropic_messages"}, []byte(`{"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`))
	if err != nil || string(got) != `{"tool_choice":{"type":"auto","disable_parallel_tool_use":false}}` {
		t.Fatalf("%s %v", got, err)
	}
}

func TestCancellation(t *testing.T) {
	bs := prepare(t, `transform({request(){while(true){}}})`)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := js.Request(ctx, bs, js.Meta{}, []byte(`{}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	r := js.NewResponse(prepare(t, `transform({text(s){return s+"!"}})`), js.Meta{})
	defer r.Close()
	push(t, r, js.Node{Type: "text"}, "ok", true, "ok!")
}

func TestProtectedDataAndAtomicFailure(t *testing.T) {
	input := []byte(`{"model":"m","input":[{"content":"a"},{"call_id":"keep","type":"function_call"}],"raw":9007199254740993}`)
	for _, op := range []string{
		`b.set('/model','x')`, `try{b.remove("/model")}catch(e){}`, `b.setRaw("/temperature", '"hot"')`, `b.set('/input',[])`, `b.remove('/input/0')`, `b.setRaw('/x','{"serviceTier":"x"}')`,
		`b.setRaw('/generationConfig','{"thinkingConfig":{"thinkingLevel":{}}}')`, `b.setRaw('/n','1e-1000');b.get('/n')`,
		`b.setRaw('/x','{"n":1,"n":2}')`, `b.set('/x',Infinity)`, `b.get('/raw')`, `b.set('/missing/n',1)`, `b.set('/input/01',1)`, `b.set('/input/1/call_id','x')`,
	} {
		bindings := prepare(t, `transform({wire(b){b.set('/temperature',1)}})`, `transform({wire(b){`+op+`}})`)
		out, err := js.Wire(t.Context(), bindings, js.Meta{}, input)
		if err == nil || out != nil {
			t.Fatalf("accepted %s => %s", op, out)
		}
	}
}

func TestStaticDeclaration(t *testing.T) {
	for _, code := range []string{`transform({async request(){}})`, `transform({request(){}});transform({text(){}})`, `transform({wire: Math.random()})`, `transform({replace:{a:1}})`, `transform({text(){},extra(){}})`, `transform({request(){},configSchema:{type:'object',properties:{k:{type:'string',default:1}}}})`} {
		if _, err := js.Compile(t.Context(), 1, code); err == nil {
			t.Fatal(code)
		}
	}
	_, err := js.Compile(t.Context(), 1, "transform({\nrequest( {;")
	var detail *js.Error
	if !errors.As(err, &detail) || detail.Line != 2 || detail.Column < 1 {
		t.Fatalf("position: %#v", err)
	}
}

func TestIsolationAndLimits(t *testing.T) {
	input := []byte(`{"input":"hello"}`)
	for _, op := range []string{`return Promise.resolve(42)`, `new ArrayBuffer(64*1024*1024)`, `while(true){}`} {
		bs := prepare(t, `transform({request(){`+op+`}})`)
		if _, err := js.Request(t.Context(), bs, js.Meta{}, input); err == nil {
			t.Fatalf("accepted %s", op)
		}
	}
	bs := prepare(t, `transform({request(req,ctx){
   if (["std","os","bjson","setTimeout","fetch","process","require","__host"].some(k=>k in globalThis))throw Error('exposed global');
   if (globalThis.called) throw Error('reused runtime'); globalThis.called=true;
   if (req.get("reasoning.effort")===undefined) req.set("reasoning.effort","high");
   console.log(ctx.source);
 }})`)
	var logs []string
	meta := js.Meta{Source: "responses", Preview: true, Log: func(s string) { logs = append(logs, s) }}
	out, err := js.Request(t.Context(), bs, meta, input)
	if err != nil || string(out) != `{"input":"hello","reasoning":{"effort":"high"}}` || len(logs) != 1 || logs[0] != "responses" {
		t.Fatalf("%s %v %v", out, err, logs)
	}
	meta.Preview = false
	out, err = js.Request(t.Context(), bs, meta, []byte(`{"reasoning":{"effort":null}}`))
	if err != nil || string(out) != `{"reasoning":{"effort":null}}` || len(logs) != 1 {
		t.Fatalf("%s %v %v", out, err, logs)
	}
}

func TestRawAndLazyFields(t *testing.T) {
	bs := prepare(t, `transform({wire(b){b.get('/business');b.set('/a~1b/~0key',1);b.setRaw('/copy',b.getRaw('/business'))}})`)
	input := `{"business":{ "num":0.1000, "zero":0e0 },"a/b":{"~key":0},"media":"` + strings.Repeat("x", 2<<20) + `"}`
	got, err := js.Wire(t.Context(), bs, js.Meta{}, []byte(input))
	if err != nil || !strings.HasPrefix(string(got), `{"business":{ "num":0.1000, "zero":0e0 },"a/b":{"~key":1}`) || !strings.HasSuffix(string(got), `"copy":{ "num":0.1000, "zero":0e0 }}`) {
		t.Fatalf("%.80s %v", got, err)
	}
}

func TestHookErrorPosition(t *testing.T) {
	bs := prepare(t, "transform({\nwire(b){\n b.set('/stream', false)\n}})")
	_, err := js.Wire(t.Context(), bs, js.Meta{}, []byte(`{}`))
	var detail *js.Error
	if !errors.As(err, &detail) || detail.Path != "/stream" || detail.Stage != "wire" || detail.Line != 3 {
		t.Fatalf("%#v %v", detail, err)
	}
}

func TestSourceFieldsAndInstructions(t *testing.T) {
	bs := prepare(t, `transform({request(req){
  req.set("reasoning.effort","high");req.set("max_output_tokens",128);
  req.insert(0,{role:"system",text:"Be concise"});
  for (const node of req.nodes) if(node.role==="user"&&node.type==="text")node.text+='!';
 }})`)
	for _, tc := range []struct{ op, input, want string }{
		{"responses", `{"input":"hello"}`, `{"input":[{"content":"Be concise","role":"system"},{"role":"user","content":"hello!"}],"reasoning":{"effort":"high"},"max_output_tokens":128}`},
		{"anthropic_messages", `{"system":"first","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, `{"system":[{"text":"Be concise","type":"text"},{"type":"text","text":"first"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi!"}]}],"output_config":{"effort":"high"},"max_tokens":128}`},
		{"gemini_generate_content", `{"contents":[{"parts":[{"text":"hi"},{"text":"signed","thoughtSignature":"sig"}]}]}`, `{"contents":[{"parts":[{"text":"hi!"},{"text":"signed","thoughtSignature":"sig"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"},"maxOutputTokens":128},"systemInstruction":{"parts":[{"text":"Be concise"}]}}`},
	} {
		out, err := js.Request(t.Context(), bs, js.Meta{Source: tc.op}, []byte(tc.input))
		if err != nil || string(out) != tc.want {
			t.Fatalf("%s %s %v", tc.op, out, err)
		}
	}
}

func TestReplaceOnlyNeedsNoVMAndPreviewIsSeparate(t *testing.T) {
	scripts := prepare(t, `transform({request(){},text(s){return s}})`)
	static := prepare(t, `transform({replace:{"old":"new"}})`)
	n := js.Node{Type: "text"}
	for range 16 {
		r := js.NewResponse(scripts, js.Meta{})
		t.Cleanup(r.Close)
		push(t, r, n, "x", false, "x")
	}
	_, err := js.Request(t.Context(), scripts, js.Meta{}, []byte(`{}`))
	if !errors.Is(err, js.ErrBusy) {
		t.Fatal(err)
	}
	r := js.NewResponse(static, js.Meta{})
	defer r.Close()
	push(t, r, n, "old", true, "new")
	if _, err = js.Request(t.Context(), scripts, js.Meta{Preview: true}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentAttempts(t *testing.T) {
	bs := prepare(t, `transform({request(req,ctx){req.set("reasoning.effort",ctx.client)}})`)
	var wg sync.WaitGroup
	for _, client := range []string{"low", "medium", "high"} {
		wg.Go(func() {
			got, err := js.Request(t.Context(), bs, js.Meta{Source: "chat_completion", Client: client}, []byte(`{}`))
			if err != nil || string(got) != `{"reasoning_effort":"`+client+`"}` {
				t.Errorf("%s %v", got, err)
			}
		})
	}
	wg.Wait()
}

func TestChatLimitScript(t *testing.T) {
	bs := prepare(t, `transform({request(req){req.set("max_output_tokens",(req.get("max_output_tokens")??40)+1)}})`)
	for _, tc := range []struct{ input, want string }{
		{`{}`, `{"max_tokens":41}`},
		{`{"max_completion_tokens":7}`, `{"max_completion_tokens":8}`},
		{`{"max_tokens":null,"max_completion_tokens":7}`, `{"max_tokens":null,"max_completion_tokens":8}`},
	} {
		t.Run(tc.input, func(t *testing.T) {
			out, err := js.Request(t.Context(), bs, js.Meta{Source: "chat_completion"}, []byte(tc.input))
			if err != nil || string(out) != tc.want {
				t.Fatalf("got %s, %v, want %s", out, err, tc.want)
			}
		})
	}
}
