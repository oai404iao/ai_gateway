package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"strconv"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

type object = map[string]any

func obj(v any) object { m, _ := v.(object); return m }
func arr(v any) []any  { a, _ := v.([]any); return a }
func index(v any, fallback int) int {
	n, ok := v.(json.Number)
	if !ok {
		return fallback
	}
	i, err := strconv.Atoi(n.String())
	if err != nil {
		return fallback
	}
	return i
}

type nodeKey struct{ output, part int }
type textNode struct {
	done          bool
	itemID, model string
	input         hash.Hash
	seen, plain   int
	delivered     strings.Builder
}
type textWriter struct {
	ctx          context.Context
	op           string
	sse          bool
	js           *quickjs.Response
	presentation *upstream.Presentation
	nodes        map[nodeKey]*textNode
	order        []nodeKey
	size         int
	changed      bool
	modified     bool
	before       []urp.Event
}

func (t *textWriter) push(k nodeKey, chunk string, final bool) string {
	text, err := t.js.Push(t.ctx, quickjs.Node{Type: "text", Role: "assistant", Index: k.output, ContentIndex: k.part}, chunk, final)
	if err != nil && t.presentation.ScriptError == nil {
		t.presentation.ScriptError = err
	}
	return text
}
func (t *textWriter) set(m object, key, text string) {
	if m[key] != text {
		m[key] = text
		t.changed = true
	}
}

// Only Responses repeats delivered deltas in later snapshots. Bound this per-turn copy separately from the JS heap.
func (t *textWriter) remember(n *textNode, input, text string) {
	if t.op != "responses" {
		return
	}
	if n.input == nil {
		n.input = sha256.New()
	}
	io.WriteString(n.input, input)
	n.seen += len(input)
	// Once JS falls back, keep only the pending prefix. The snapshot supplies the unchanged suffix.
	if t.presentation.ScriptError != nil && strings.HasSuffix(text, input) {
		n.plain += len(input)
		text = strings.TrimSuffix(text, input)
	}
	t.size += len(text)
	if t.size > upstream.MaxResponseJSONBytes {
		t.presentation.ScriptError = errors.New("response text exceeds reconstruction limit")
		return
	}
	n.delivered.WriteString(text)
}

func (n *textNode) matches(text string) bool {
	if n.input == nil || len(text) < n.seen {
		return false
	}
	sum := sha256.Sum256([]byte(text[:n.seen]))
	return bytes.Equal(n.input.Sum(nil), sum[:])
}

func (t *textWriter) write(k nodeKey, m object, key string, snapshot bool, root object) {
	text, ok := m[key].(string)
	if !ok {
		return
	}
	if !t.sse {
		out := t.push(k, text, true)
		t.modified = t.modified || out != text
		t.set(m, key, out)
		return
	}
	n := t.nodes[k]
	if n == nil {
		if len(t.nodes) >= 4096 {
			t.presentation.ScriptError = errors.New("too many response text nodes")
			return
		}
		n = &textNode{}
		n.itemID, _ = root["item_id"].(string)
		if t.op != "responses" {
			n.itemID, _ = root["id"].(string)
			n.model, _ = root["model"].(string)
		}
		t.nodes[k] = n
		t.order = append(t.order, k)
		if snapshot {
			n.done = true
			t.remember(n, text, t.push(k, text, true))
		}
	}
	if snapshot {
		// A completion can carry a final suffix not previously sent as a delta.
		suffix := ""
		if !n.done && len(text) > n.seen && n.matches(text) {
			suffix = text[n.seen:]
		}
		t.finishNode(k, suffix)
		if t.size <= upstream.MaxResponseJSONBytes {
			result := n.delivered.String()
			if n.plain > 0 && n.plain <= len(text) {
				result += text[len(text)-n.plain:]
			}
			t.modified = t.modified || result != text
			t.set(m, key, result)
		}
	} else if !n.done || t.op == "chat_completion" || t.op == "gemini_generate_content" {
		// Chat and Gemini can resume ordinary text at the same key after a tool.
		n.done = false
		out := t.push(k, text, false)
		t.remember(n, text, out)
		t.set(m, key, out)
	}
}
func (t *textWriter) finishDelta(k nodeKey, m object, key string) {
	text, ok := m[key].(string)
	if !ok {
		t.flush(k)
		return
	}
	if n := t.nodes[k]; n != nil && !n.done {
		n.done = true
		t.set(m, key, text+t.push(k, "", true))
	}
}
func (t *textWriter) flush(k nodeKey) { t.finishNode(k, "") }
func (t *textWriter) finishNode(k nodeKey, suffix string) {
	n := t.nodes[k]
	if n == nil || n.done {
		return
	}
	n.done = true
	tail := t.push(k, suffix, true)
	t.remember(n, suffix, tail)
	if t.op == "responses" && (n.seen != n.delivered.Len() || !n.matches(n.delivered.String())) {
		t.modified = true
	}
	n.input = nil
	if tail == "" {
		return
	}
	var e urp.Event
	var m object
	switch t.op {
	case "responses":
		e.Name = "response.output_text.delta"
		m = object{"type": e.Name, "output_index": k.output, "content_index": k.part, "delta": tail}
		if n.itemID != "" {
			m["item_id"] = n.itemID
		}
	case "chat_completion":
		m = object{"object": "chat.completion.chunk", "id": n.itemID, "model": n.model, "choices": []any{object{"index": k.output, "delta": object{"content": tail}, "finish_reason": nil}}}
	case "anthropic_messages":
		e.Name = "content_block_delta"
		m = object{"type": e.Name, "index": k.output, "delta": object{"type": "text_delta", "text": tail}}
	case "gemini_generate_content":
		m = object{"candidates": []any{object{"index": k.output, "content": object{"role": "model", "parts": []any{object{"text": tail}}}}}}
	}
	e.Data, _ = json.Marshal(m)
	t.before = append(t.before, e)
}
func (t *textWriter) flushAll() []urp.Event {
	for _, k := range t.order {
		t.flush(k)
	}
	events := t.before
	t.before = nil
	return events
}
func (t *textWriter) rewrite(e urp.Event) ([]urp.Event, urp.Event) {
	if bytes.Equal(bytes.TrimSpace(e.Data), []byte("[DONE]")) {
		return t.flushAll(), e
	}
	var m object
	d := json.NewDecoder(bytes.NewReader(e.Data))
	d.UseNumber()
	if d.Decode(&m) != nil || m == nil || !json.Valid(e.Data) {
		return nil, e
	}
	t.changed = false
	kind, _ := m["type"].(string)
	if kind == "" {
		kind = e.Name
	}
	if kind == "error" || m["error"] != nil {
		return t.flushAll(), e
	}
	switch t.op {
	case "responses":
		t.responses(m, kind)
	case "chat_completion":
		for i, v := range arr(m["choices"]) {
			c := obj(v)
			k := nodeKey{index(c["index"], i), 0}
			if t.sse {
				delta := obj(c["delta"])
				t.write(k, delta, "content", false, m)
				if c["finish_reason"] != nil || len(arr(delta["tool_calls"])) > 0 {
					t.finishDelta(k, delta, "content")
				}
			} else {
				t.write(k, obj(c["message"]), "content", false, m)
			}
		}
	case "anthropic_messages":
		k := nodeKey{index(m["index"], 0), 0}
		switch kind {
		case "content_block_start":
			if b := obj(m["content_block"]); b["type"] == "text" && b["text"] != "" {
				t.write(k, b, "text", false, m)
			}
		case "content_block_delta":
			if b := obj(m["delta"]); b["type"] == "text_delta" {
				t.write(k, b, "text", false, m)
			}
		case "content_block_stop":
			t.flush(k)
		case "message_stop":
			t.before = t.flushAll()
		default:
			if !t.sse {
				for i, v := range arr(m["content"]) {
					if b := obj(v); b["type"] == "text" {
						t.write(nodeKey{i, 0}, b, "text", false, m)
					}
				}
			}
		}
	case "gemini_generate_content":
		for i, v := range arr(m["candidates"]) {
			c := obj(v)
			k := nodeKey{index(c["index"], i), 0}
			parts := arr(obj(c["content"])["parts"])
			final := c["finishReason"] != nil || c["finish_reason"] != nil
			if t.sse && final && len(parts) == 0 {
				t.flush(k)
			}
			for j, part := range parts {
				b := obj(part)
				if _, ok := b["text"].(string); !ok || b["thought"] == true || b["thoughtSignature"] != nil || b["thought_signature"] != nil {
					if t.sse && j == 0 {
						t.flush(k)
					}
					continue
				}
				if !t.sse {
					k.part = j
				}
				t.write(k, b, "text", false, m)
				// Only the last part can continue in the next frame.
				if t.sse && (j+1 < len(parts) || final) {
					t.finishDelta(k, b, "text")
				}
			}
		}
	}
	if t.changed {
		e.Data, _ = json.Marshal(m)
	}
	before := t.before
	t.before = nil
	return before, e
}
func (t *textWriter) responses(m object, kind string) {
	k := nodeKey{index(m["output_index"], 0), index(m["content_index"], 0)}
	item := func(i int, v object) {
		if v["type"] != "message" || (v["role"] != nil && v["role"] != "assistant") {
			return
		}
		for j, part := range arr(v["content"]) {
			if b := obj(part); b["type"] == "output_text" {
				t.write(nodeKey{i, j}, b, "text", true, m)
			}
		}
	}
	switch kind {
	case "response.output_text.delta":
		t.write(k, m, "delta", false, m)
	case "response.output_text.done":
		t.write(k, m, "text", true, m)
	case "response.content_part.done":
		if b := obj(m["part"]); b["type"] == "output_text" {
			t.write(k, b, "text", true, m)
		}
	case "response.output_item.done":
		item(k.output, obj(m["item"]))
	case "response.completed", "response.incomplete", "response.failed", "response.cancelled", "response.canceled":
		for i, v := range arr(obj(m["response"])["output"]) {
			item(i, obj(v))
		}
		t.before = t.flushAll()
	default:
		if !t.sse {
			for i, v := range arr(m["output"]) {
				item(i, obj(v))
			}
		}
	}
}
