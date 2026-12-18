package journal

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTerminalAppendStats(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	j := openTest(t, dir)
	defer j.Close()
	must(t, j.Admit("known", []byte("intent")))
	must(t, j.Finish("known", []byte("done")))
	must(t, j.Finish("known", []byte("done")))
	must(t, j.Admit("unknown", []byte("intent")))
	path := filepath.Join(dir, "unknown.slot")
	must(t, os.Rename(path, path+".lost"))
	if j.Finish("unknown", []byte("done")) == nil {
		t.Fatal("expected append failure")
	}
	if v := j.Stats(); v.Recorded != 2 || v.Spooled != 1 || v.AppendFailures != 1 || v.PendingBytes == 0 {
		t.Fatal(v)
	}
}
