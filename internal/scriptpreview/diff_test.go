package scriptpreview

import (
	"encoding/json"
	"testing"
)

func TestChangePaths(t *testing.T) {
	var c changes
	c.add("request", 0, []byte(`{"a/b":[null,9007199254740993]}`), []byte(`{"a/b":[true,9007199254740993],"reasoning":{"effort":"high"}}`))
	got, err := json.Marshal(c)
	const want = `[{"stage":"request","position":0,"path":"/a~1b/0","before":null,"after":true},{"stage":"request","position":0,"path":"/reasoning/effort","after":"high"}]`
	if err != nil || string(got) != want {
		t.Fatalf("%s: %v", got, err)
	}
}
