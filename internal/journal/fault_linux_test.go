package journal

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Confine the irreversible fsync fault to a locked thread of the test child.
func failSync(t *testing.T) {
	t.Helper()
	runtime.LockOSThread()
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_FSYNC, Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EIO)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	must(t, unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0))
	must(t, unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&program)), 0, 0))
	runtime.KeepAlive(program)
}

func TestInterruptedJournalWrite(t *testing.T) {
	if mode := os.Getenv("GATEWAY_TEST_WRITE_FAULT"); mode != "" {
		j := openTest(t, "spool")
		must(t, j.Admit("prior", []byte("intent")))
		must(t, j.Finish("prior", []byte("committed")))
		var err error
		want := error(unix.EIO)
		if mode == "intent-sync" {
			failSync(t)
			err = j.Admit("failed", []byte("intent"))
		} else {
			must(t, j.Admit("failed", []byte("intent")))
			if mode == "short-write" {
				signal.Ignore(syscall.SIGXFSZ)
				const limit = terminal + header + 3
				must(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: limit, Max: limit}))
				want = unix.EFBIG
			} else {
				failSync(t)
			}
			err = j.Finish("failed", []byte("terminal"))
			if !slices.Equal(j.Unresolved(), []string{"failed"}) {
				t.Fatalf("missing reconciliation: %v", j.Unresolved())
			}
		}
		if !errors.Is(err, want) {
			t.Fatalf("fault not hit: %v, want %v", err, want)
		}
		if err := j.Admit("later", []byte("intent")); !errors.Is(err, want) {
			t.Fatalf("writer did not fail closed: %v", err)
		}
		must(t, syscall.Kill(os.Getpid(), syscall.SIGKILL))
		t.Fatal("survived SIGKILL")
	}
	for _, mode := range []string{"intent-sync", "terminal-sync", "short-write"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInterruptedJournalWrite$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GATEWAY_TEST_WRITE_FAULT="+mode)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("helper: %v %s", err, out)
			}
			spool := filepath.Join(dir, "spool")
			if mode == "short-write" {
				b, err := os.ReadFile(filepath.Join(spool, "failed.slot"))
				must(t, err)
				if len(b) < terminal+header+4 || string(b[terminal+header:terminal+header+4]) != "ter\x00" {
					t.Fatal("expected exactly three bytes of terminal payload")
				}
			}
			j := openTest(t, spool)
			var got []string
			must(t, j.Replay(func(id string, p []byte) error { got = append(got, id+":"+string(p)); return nil }))
			want := []string{"prior:committed"}
			pending := []string{"failed"}
			if mode == "terminal-sync" {
				// SIGKILL leaves the kernel page cache intact, unlike a power loss.
				want = []string{"failed:terminal", "prior:committed"}
				pending = nil
			}
			if !slices.Equal(got, want) || !slices.Equal(j.Unresolved(), pending) {
				t.Fatalf("replayed %v, unresolved %v", got, j.Unresolved())
			}
			must(t, j.Admit("later", []byte("intent")))
		})
	}
}

func TestReplayDirectorySyncFailure(t *testing.T) {
	if os.Getenv("GATEWAY_TEST_REPLAY_SYNC") == "1" {
		j := openTest(t, "spool")
		must(t, j.Admit("a", []byte("intent")))
		must(t, j.Finish("a", []byte("done")))
		failSync(t)
		if err := j.Replay(func(string, []byte) error { return nil }); !errors.Is(err, unix.EIO) {
			t.Fatal(err)
		}
		if stats := j.Stats(); stats.ReplayFailures != 1 || stats.AppendFailures != 0 {
			t.Fatal(stats)
		}
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReplayDirectorySyncFailure$")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "GATEWAY_TEST_REPLAY_SYNC=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v %s", err, out)
	}
}
