// Package quickjs runs synchronous SDK hooks in isolated QuickJS-NG instances.
package quickjs

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// No quickjs-libc or loadable modules. Source, pinned inputs and rebuild:
// https://github.com/thehumanworks/codemode-go/tree/v0.2.1/wasm (LICENSES/quickjs.txt).
//
//go:embed qjs.wasm
var wasm []byte

//go:embed sdk.js
var sdk string

const (
	maxIO    = 4 << 20
	maxValue = 512 << 10
	maxTime  = time.Second
)

var (
	ErrBusy      = errors.New("script_busy")
	liveSlots    = make(chan struct{}, 16)
	previewSlots = make(chan struct{}, 16)
	location     = regexp.MustCompile(`script\.js:(\d+)(?::(\d+))?`)
)

type Error struct {
	Stage, Path  string
	Line, Column int
	cause        error
}

func (e *Error) Error() string {
	return strings.TrimSpace(e.Stage+" "+e.Path) + ": " + e.cause.Error()
}

func (e *Error) Unwrap() error { return e.cause }

type engine struct {
	rt   wazero.Runtime
	code wazero.CompiledModule
}

var load = sync.OnceValues(func() (*engine, error) {
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(256).WithCloseOnContextDone(true))
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return nil, err
	}
	if _, err := rt.NewHostModuleBuilder("env").NewFunctionBuilder().WithFunc(hostCall).Export("jsFunctionProxy").Instantiate(ctx); err != nil {
		return nil, err
	}
	code, err := rt.CompileModule(ctx, wasm)
	return &engine{rt, code}, err
})

// Budget is shared by successive preview calls for one ordered stage.
type Budget struct {
	elapsed time.Duration
	io      int
}

type vm struct {
	mod        api.Module
	js, invoke uint64
	slots      chan struct{}
	meta       Meta
	binding    Binding
	stage      string
	budget     *Budget
	view       *view
}

func (v *vm) close() {
	if v.mod != nil {
		v.mod.Close(context.Background())
		v.mod = nil
		<-v.slots
	}
}

type call struct {
	*vm
	ctx     context.Context
	failure error
	path    string
}

type callKey struct{}

// Translate guest traps at the VM boundary; never keep a trapped instance alive.
func (v *vm) run(ctx context.Context, chunk string, node Node) (out string, err error) {
	if err = ctx.Err(); err != nil {
		return "", err
	}
	e, err := load()
	if err != nil {
		return "", err
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, min(100*time.Millisecond, maxTime-v.budget.elapsed))
	defer cancel()
	c := &call{vm: v}
	c.ctx = context.WithValue(ctx, callKey{}, c)
	defer func() {
		if trap := recover(); trap != nil {
			var ok bool
			err, ok = trap.(error)
			if !ok {
				panic(trap)
			}
		}
		if c.failure != nil && err == nil {
			err = c.failure
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		elapsed := time.Since(start)
		v.budget.elapsed += elapsed
		if err != nil {
			v.close()
			x := &Error{Stage: v.stage, Path: c.path, cause: err}
			if m := location.FindStringSubmatch(err.Error()); m != nil {
				x.Line, _ = strconv.Atoi(m[1])
				x.Column, _ = strconv.Atoi(m[2])
			}
			err = x
		}
		if v.binding.Program != nil && !v.meta.Preview {
			v.binding.Program.record(v.stage, elapsed, err)
		}
	}()
	if v.mod == nil {
		v.slots = liveSlots
		if v.meta.Preview {
			v.slots = previewSlots
		}
		select {
		case v.slots <- struct{}{}:
		default:
			return "", ErrBusy
		}
		v.mod, err = e.rt.InstantiateModule(c.ctx, e.code, wazero.NewModuleConfig().WithName("").WithStartFunctions())
		if err != nil {
			<-v.slots
			return "", err
		}
		out = c.init()
		if v.stage == "compile" {
			return out, nil
		}
	}
	c.charge(len(chunk))
	arg, _ := json.Marshal(struct {
		Chunk string `json:"chunk"`
		Node  Node   `json:"node"`
	}{chunk, node})
	input := c.newString(string(arg))
	ptr := c.alloc(8)
	v.mod.Memory().WriteUint64Le(uint32(ptr), input)
	result := c.fn("QJS_Call", v.js, v.invoke, c.fn("JS_NewUndefined"), 1, ptr)
	c.check()
	data := c.str(result)
	c.fn("free", ptr)
	c.fn("QJS_FreeValue", v.js, input)
	c.fn("QJS_FreeValue", v.js, result)
	if err = json.Unmarshal([]byte(data), &out); err != nil {
		return "", err
	}
	c.charge(len(out))
	return out, nil
}

func (c *call) init() string {
	q := c.fn("New_QJS", 8<<20, 512<<10, 0, 0)
	if q == 0 {
		panic(errors.New("QuickJS initialization failed"))
	}
	c.js = c.fn("QJS_GetContext", q)
	g := c.fn("JS_GetGlobalObject", c.js)
	proxy := c.fn("QJS_CreateFunctionProxy", c.js, 0, 0, 0)
	c.fn("JS_SetPropertyStr", c.js, g, c.cstring("__host"), proxy)
	config := c.binding.Config
	if c.binding.Program != nil {
		var err error
		config, err = c.binding.Program.config(config)
		if err != nil {
			panic(err)
		}
	}
	if len(config) == 0 {
		config = json.RawMessage(`{}`)
	}
	options, err := json.Marshal(map[string]any{"client": c.meta.Client, "source": c.meta.Source, "target": c.meta.Target, "provider": c.meta.Provider, "model": c.meta.Model, "upstreamModel": c.meta.UpstreamModel, "stream": c.meta.Stream, "config": config})
	if err != nil {
		panic(err)
	}
	c.fn("JS_SetPropertyStr", c.js, g, c.cstring("__options"), c.newString(string(options)))
	c.fn("JS_SetPropertyStr", c.js, g, c.cstring("__stage"), c.newString(c.stage))
	c.invoke = c.eval("sdk.js", sdk)
	source := c.binding.Source
	if c.binding.Program != nil {
		source = c.binding.Program.source
	}
	return c.str(c.eval("script.js", source))
}

func (c *call) eval(name, source string) uint64 {
	opts := c.fn("QJS_CreateEvalOption", c.cstring(source), 0, 0, c.cstring(name), 8) // strict, global
	val := c.fn("QJS_Eval", c.js, opts)
	c.check()
	return val
}

func (c *call) check() {
	if uint32(c.fn("JS_HasException", c.js)) == 0 {
		return
	}
	ex := c.fn("JS_GetException", c.js)
	message := c.str(ex)
	if uint32(c.fn("QJS_IsError", c.js, ex)) != 0 {
		message += "\n" + c.str(c.fn("JS_GetPropertyStr", c.js, ex, c.cstring("stack")))
	}
	panic(errors.New(strings.TrimSpace(message)))
}

func (c *call) fn(name string, args ...uint64) uint64 {
	results, err := c.mod.ExportedFunction(name).Call(c.ctx, args...)
	if err != nil {
		panic(err)
	}
	if len(results) == 0 {
		return 0
	}
	return results[0]
}

func (c *call) alloc(size int) uint64 {
	p := c.fn("malloc", uint64(size))
	if p == 0 {
		panic(errors.New("WASM out of memory"))
	}
	return p
}

func (c *call) cstring(s string) uint64 {
	p := c.alloc(len(s) + 1)
	if !c.mod.Memory().WriteString(uint32(p), s) || !c.mod.Memory().WriteByte(uint32(p)+uint32(len(s)), 0) {
		panic(errors.New("invalid WASM buffer"))
	}
	return p
}

func (c *call) newString(s string) uint64 {
	p := c.cstring(s)
	v := c.fn("QJS_NewString", c.js, p)
	c.fn("free", p)
	return v
}

func (c *call) str(v uint64) string {
	packed := c.fn("QJS_ToCString", c.js, v)
	if packed == 0 {
		panic(errors.New("QuickJS string conversion failed"))
	}
	pair, ok := c.mod.Memory().ReadUint64Le(uint32(packed))
	if !ok || uint32(pair) > maxIO {
		panic(errors.New("invalid or oversized guest string"))
	}
	ptr := pair >> 32
	b, ok := c.mod.Memory().Read(uint32(ptr), uint32(pair))
	if !ok {
		panic(errors.New("invalid guest string"))
	}
	s := string(b)
	c.fn("JS_FreeCString", c.js, ptr)
	c.fn("free", packed)
	return s
}

func (c *call) charge(n int) {
	c.budget.io += n + 32
	if n > maxValue || c.budget.io > maxIO {
		panic(errors.New("script I/O budget exceeded"))
	}
}

type command struct{ Op, Path, Value string }

func hostCall(ctx context.Context, js uint32, _ uint64, argc, argv uint32) uint64 {
	c := ctx.Value(callKey{}).(*call)
	// Four proxy-internal arguments precede the SDK's single JSON envelope.
	arg, ok := c.mod.Memory().ReadUint64Le(argv + 32)
	if !ok || argc != 5 || uint64(js) != c.js || uint32(c.fn("QJS_IsString", arg)) == 0 {
		panic(errors.New("invalid SDK call"))
	}
	payload := c.str(arg)
	c.charge(len(payload))
	var cmd command
	if err := json.Unmarshal([]byte(payload), &cmd); err != nil {
		panic(err)
	}
	if c.failure != nil {
		panic(c.failure)
	}
	c.path = cmd.Path
	var result string
	switch {
	case cmd.Op == "log":
		if c.meta.Preview && c.meta.Log != nil {
			c.meta.Log(cmd.Value)
		}
	case c.view != nil:
		result, c.failure = c.view.apply(ctx, cmd)
	default:
		c.failure = errors.New("field view unavailable")
	}
	if c.failure != nil {
		// Ask QuickJS for a source location but never commit an invalid write, even if caught.
		return c.fn("QJS_ThrowTypeError", c.js, c.cstring(c.failure.Error()))
	}
	c.charge(len(result))
	c.path = ""
	return c.newString(result)
}
