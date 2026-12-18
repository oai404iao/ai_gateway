package connector

import (
	"bytes"
	"testing"
)

func FuzzFrame(f *testing.F) {
	f.Add([]byte{0, 0, 0, 2, data, 'x'})
	f.Add([]byte{255, 255, 255, 255, observation})
	f.Add([]byte{0, 0, 0, 1, end})
	f.Fuzz(func(t *testing.T, raw []byte) {
		src := bytes.NewReader(raw)
		kind, payload, err := read(src)
		if err != nil {
			return
		}
		if kind == observation {
			_, _ = parseSocket(payload)
		}
		var out bytes.Buffer
		if err := write(&out, kind, payload); err != nil || !bytes.Equal(raw[:len(raw)-src.Len()], out.Bytes()) {
			t.Fatal("inconsistent frame")
		}
	})
}
