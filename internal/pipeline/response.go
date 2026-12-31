package pipeline

import (
	"context"
	"io"

	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

func (p Plan) HasText() bool {
	return len(p.Scripts) > 0 && (quickjs.Has(p.Scripts, "replace") || quickjs.Has(p.Scripts, "text"))
}

func (p Plan) Presentation(ctx context.Context, dst io.Writer, sse bool, status int) *upstream.Presentation {
	w := upstream.NewPresentation(dst, sse)
	success := status >= 200 && status < 300
	o := p.Options
	w.Cross = o.Source != o.Target
	w.SkipStrip = !success || (o.Source != "responses" && o.Source != "web_search")
	if sse && p.DSL != nil && p.DSL.HasEvents() {
		w.Transform = p.DSL.SSEFrame
	}
	if !w.Cross && !(success && p.HasText()) {
		return w
	}
	d := &delivery{options: o, status: status, success: success, sse: sse, cross: w.Cross}
	if w.Cross && sse {
		d.stream = urp.NewStream(o)
	}
	if success && p.HasText() {
		d.text = &textWriter{ctx: ctx, op: o.Target, sse: sse, js: quickjs.NewResponse(p.Scripts, p.meta()), presentation: w, nodes: make(map[nodeKey]*textNode)}
	}
	w.Codec = d
	return w
}

type delivery struct {
	options             urp.Options
	status              int
	success, sse, cross bool
	stream              *urp.Stream
	text                *textWriter
}

func (d *delivery) Close() {
	if d.text != nil {
		d.text.js.Close()
	}
}
func (d *delivery) Replayable() bool {
	return (d.text == nil || !d.text.modified) && (d.stream == nil || d.stream.Replayable())
}
func (d *delivery) Push(e urp.Event) ([]urp.Event, error) {
	if !d.success && !d.sse {
		e.Data = urp.ConvertError(d.options, d.status, e.Data)
		return []urp.Event{e}, nil
	}
	var before []urp.Event
	if d.text != nil {
		before, e = d.text.rewrite(e)
	}
	if !d.cross {
		return append(before, e), nil
	}
	if !d.sse {
		body, err := urp.ConvertResponse(d.options, e.Data)
		return []urp.Event{{Data: body}}, err
	}
	return d.convert(append(before, e))
}
func (d *delivery) convert(events []urp.Event) ([]urp.Event, error) {
	var out []urp.Event
	for _, e := range events {
		converted, err := d.stream.Push(e)
		if err != nil {
			return nil, err
		}
		out = append(out, converted...)
	}
	return out, nil
}
func (d *delivery) Finish() ([]urp.Event, error) {
	var tail []urp.Event
	if d.text != nil && d.sse {
		tail = d.text.flushAll()
	}
	if d.stream == nil {
		return tail, nil
	}
	out, err := d.convert(tail)
	if err != nil {
		return nil, err
	}
	last, err := d.stream.Finish()
	return append(out, last...), err
}
