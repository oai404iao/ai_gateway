package upstream

import (
	"reflect"
	"testing"
)

func FuzzObservationChunks(f *testing.F) {
	f.Add(true, []byte("event: response.completed\r\ndata: {\"response\":{\"usage\":{\"input_tokens\":7}}}\r\n\r\n"), uint16(7))
	f.Add(false, []byte(`{"usage":{"input_tokens":1,"output_tokens":3}}`), uint16(3))
	f.Fuzz(func(t *testing.T, sse bool, b []byte, at uint16) {
		cut := int(at) % (len(b) + 1)
		whole, split := NewObserver("responses", sse), NewObserver("responses", sse)
		whole.Push(b)
		split.Push(b[:cut])
		split.Push(b[cut:])
		if !reflect.DeepEqual(whole.Finish(), split.Finish()) {
			t.Fatal("observer depends on chunk boundary")
		}
	})
}
