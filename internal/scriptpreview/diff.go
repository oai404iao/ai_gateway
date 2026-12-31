package scriptpreview

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strconv"
)

type change struct {
	Stage    string           `json:"stage"`
	Position *int             `json:"position,omitempty"`
	Path     jsontext.Pointer `json:"path"`
	Before   *any             `json:"before,omitempty"`
	After    *any             `json:"after,omitempty"`
}

type changes []change

func decode(data []byte) any {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	_ = d.Decode(&v) // pipeline steps and delivery events are already validated JSON
	return v
}

func (c *changes) add(stage string, position int, before, after []byte) {
	if bytes.Equal(before, after) {
		return
	}
	step := change{Stage: stage}
	if position >= 0 {
		step.Position = &position
	}
	c.walk(step, decode(before), decode(after))
}

// Missing differs from an explicit JSON null on either side of a change.
type missing struct{}

func field(obj map[string]any, key string) any {
	if v, ok := obj[key]; ok {
		return v
	}
	return missing{}
}

func (c *changes) walk(step change, before, after any) {
	child := func(key string, a, b any) {
		next := step
		next.Path = step.Path.AppendToken(key)
		c.walk(next, a, b)
	}
	a, aObj := before.(map[string]any)
	b, bObj := after.(map[string]any)
	if aObj && bObj || before == (missing{}) && len(b) > 0 || after == (missing{}) && len(a) > 0 {
		keys := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			child(key, field(a, key), field(b, key))
		}
		return
	}
	x, xArray := before.([]any)
	y, yArray := after.([]any)
	if xArray && yArray {
		for i := range max(len(x), len(y)) {
			var v, w any = missing{}, missing{}
			if i < len(x) {
				v = x[i]
			}
			if i < len(y) {
				w = y[i]
			}
			child(strconv.Itoa(i), v, w)
		}
		return
	}
	if before == after {
		return
	}
	if before != (missing{}) {
		step.Before = &before
	}
	if after != (missing{}) {
		step.After = &after
	}
	*c = append(*c, step)
}
