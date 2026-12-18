package transform

import "bytes"

// SSEFrame accepts one complete frame, keeping comments, IDs and delimiters intact.
func (p *Plan) SSEFrame(frame []byte) ([]byte, error) {
	if !p.HasEvents() {
		return frame, nil
	}
	if len(frame) > 8<<20 {
		return nil, errPatch
	}
	var event *string
	var data bytes.Buffer
	var wrote bool
	walk := func(fn func(start, end, next int, key, val []byte)) {
		for start := 0; start < len(frame); {
			offset := bytes.IndexAny(frame[start:], "\r\n")
			if offset <= 0 {
				return
			}
			end := start + offset
			next := end + 1
			if frame[end] == '\r' && next < len(frame) && frame[next] == '\n' {
				next++
			}
			key, val, _ := bytes.Cut(frame[start:end], []byte(":"))
			fn(start, end, next, key, bytes.TrimPrefix(val, []byte(" ")))
			start = next
		}
	}
	walk(func(_, _, _ int, key, val []byte) {
		switch string(key) {
		case "event":
			name := string(val)
			event = &name
		case "data":
			if wrote {
				data.WriteByte('\n')
			}
			data.Write(val)
			wrote = true
		}
	})
	if !wrote {
		return frame, nil
	}
	b, err := p.eventJSON(data.Bytes(), event)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(b, data.Bytes()) {
		return frame, nil
	}
	var out bytes.Buffer
	cursor := 0
	walk(func(start, end, next int, key, val []byte) {
		if string(key) != "data" {
			return
		}
		out.Write(frame[cursor:start])
		if cursor == 0 {
			out.WriteString("data: ")
			out.Write(b)
			out.Write(frame[end:next])
		}
		cursor = next
	})
	out.Write(frame[cursor:])
	return out.Bytes(), nil
}
