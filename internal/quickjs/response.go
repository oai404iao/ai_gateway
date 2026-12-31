package quickjs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type Node struct {
	Type         string `json:"type"`
	Role         string `json:"role"`
	Index        int    `json:"index"`
	ContentIndex int    `json:"contentIndex"`
}

type dictionary struct {
	children    map[byte]*dictionary
	replacement *string
}

func newDictionary(entries map[string]string) (*dictionary, error) {
	if len(entries) == 0 {
		return nil, errors.New("expected nonempty replace dictionary")
	}
	root := &dictionary{}
	for key, value := range entries {
		if len(key) == 0 || len(key) > 1024 {
			return nil, errors.New("replace key must be 1..1024 bytes")
		}
		n := root
		for i := 0; i < len(key); i++ {
			if n.children == nil {
				n.children = map[byte]*dictionary{}
			}
			if n.children[key[i]] == nil {
				n.children[key[i]] = &dictionary{}
			}
			n = n.children[key[i]]
		}
		n.replacement = &value
	}
	return root, nil
}

func (d *dictionary) apply(ctx context.Context, input fragment, final, track bool) (out, tail fragment, err error) {
	var b strings.Builder
	s := input.text
	if track {
		out.ends = make([]int, 0, min(maxValue, len(s)))
	}
	for len(s) > 0 {
		if ctx.Err() != nil {
			return out, tail, ctx.Err()
		}
		n := d
		size := 0
		var match *string
		for j := 0; j < len(s); j++ {
			n = n.children[s[j]]
			if n == nil {
				break
			}
			if n.replacement != nil {
				size = j + 1
				match = n.replacement
			}
		}
		if !final && n != nil && len(n.children) > 0 {
			tail = input.suffix(len(input.text) - len(s))
			break
		}
		start := b.Len()
		if match != nil {
			b.WriteString(*match)
		} else {
			_, size = utf8.DecodeRuneInString(s)
			b.WriteString(s[:size])
		}
		if b.Len() > maxValue {
			return out, tail, errors.New("replace output budget exceeded")
		}
		s = s[size:]
		if track {
			end := input.consumed(len(input.text) - len(s))
			for j := start; j < b.Len(); j++ {
				out.ends = append(out.ends, end)
			}
			if start == b.Len() && start > 0 {
				out.ends[start-1] = end
			}
		}
	}
	out.text = b.String()
	if track {
		out.source = input.source[:input.consumed(len(input.text)-len(s))]
	}
	return out, tail, nil
}

type Response struct {
	stages      []vm
	tails       map[Node][]fragment
	lastReplace int
	budget      Budget
	disabled    bool
}

func NewResponse(bindings []Binding, meta Meta) *Response {
	r := &Response{tails: map[Node][]fragment{}, lastReplace: -1}
	for _, b := range bindings {
		if b.Program != nil && (b.Program.replace != nil || slices.Contains(b.Program.Hooks, "text")) {
			if b.Program.replace != nil {
				r.lastReplace = len(r.stages)
			}
			r.stages = append(r.stages, vm{binding: b, stage: "text", meta: meta, budget: &r.budget})
		}
	}
	return r
}

func (r *Response) Close() {
	for i := range r.stages {
		r.stages[i].close()
	}
	r.disabled = true
}

func (r *Response) Push(ctx context.Context, node Node, chunk string, final bool) (string, error) {
	if node.Type != "text" || len(r.stages) == 0 {
		return chunk, nil
	}
	tails := r.tails[node]
	delete(r.tails, node)
	// Later stages buffer earlier output. Restore that prefix before this chunk on failure.
	fallback := func(err error) (string, error) {
		r.Close()
		var b strings.Builder
		for i := len(tails) - 1; i >= 0; i-- {
			b.WriteString(tails[i].source)
		}
		b.WriteString(chunk)
		return b.String(), err
	}
	if r.disabled {
		return fallback(nil)
	}
	next := make([]fragment, len(r.stages))
	pending := false
	out := plain(chunk)
	for i := range r.stages {
		v := &r.stages[i]
		p := v.binding.Program
		track := !final && i < r.lastReplace
		if p.replace != nil {
			start := time.Now()
			run, cancel := context.WithTimeout(ctx, min(100*time.Millisecond, maxTime-r.budget.elapsed))
			var err error
			r.budget.io += len(out.text)
			if r.budget.io <= maxIO {
				if tails != nil {
					out = out.prepend(tails[i])
				}
				out, next[i], err = p.replace.apply(run, out, final, track)
				r.budget.io += len(out.text)
			}
			cancel()
			elapsed := time.Since(start)
			r.budget.elapsed += elapsed
			if err == nil && r.budget.io > maxIO {
				err = errors.New("replace I/O budget exceeded")
			}
			if !v.meta.Preview {
				p.record("replace", elapsed, err)
			}
			if err != nil {
				return fallback(&Error{Stage: "replace", cause: err})
			}
			pending = pending || next[i].text != ""
		}
		if out.text != "" && slices.Contains(p.Hooks, "text") {
			s, err := v.run(ctx, out.text, node)
			if err != nil {
				return fallback(err)
			}
			if track {
				out = out.rewrite(s)
			} else {
				out = plain(s)
			}
		}
	}
	if pending {
		r.tails[node] = next
	}
	return out.text, nil
}
