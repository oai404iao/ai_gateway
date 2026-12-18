// Package journal durably reserves one Linux spool file per logical request.
package journal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
)

const (
	header      = 12
	maxIntent   = 16 << 10
	maxEvent    = 1 << 20
	terminal    = header + maxIntent
	reservation = terminal + header + maxEvent
)

var (
	ErrCapacity       = errors.New("request journal capacity exhausted")
	ErrConflict       = errors.New("request journal duplicate or conflicting record")
	ErrReconciliation = errors.New("request_log_reconciliation_required")
)

type state byte

const (
	writing state = iota
	active
	ready
	unresolved
)

type slot struct {
	state state
	size  uint64
}

type Journal struct {
	life                              sync.RWMutex
	identity                          string
	bound                             bool
	dir                               *os.File
	replay                            sync.Mutex
	allocation                        sync.Mutex
	mu                                sync.Mutex
	slots                             map[string]slot
	used, limit, free                 uint64
	fault                             error
	recorded, spooled, appendFailures uint64
	replayFailures                    uint64
}

type Stats struct {
	PendingBytes, Recorded, Spooled, AppendFailures, ReplayFailures uint64
}

func (j *Journal) Stats() Stats {
	j.mu.Lock()
	defer j.mu.Unlock()
	return Stats{PendingBytes: j.used, Recorded: j.recorded, Spooled: j.spooled, AppendFailures: j.appendFailures, ReplayFailures: j.replayFailures}
}

func (j *Journal) replayFailure() {
	j.mu.Lock()
	j.replayFailures++
	j.mu.Unlock()
}

func Open(dir string) (*Journal, error) { return OpenWithLimits(dir, 1<<30, 64<<20) }

func OpenWithLimits(dir string, maxBytes, minFree uint64) (*Journal, error) {
	if dir == "" || maxBytes < reservation {
		return nil, os.ErrInvalid
	}
	path, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = makeDir(path); err != nil {
		return nil, err
	}
	d, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	j := &Journal{dir: d, slots: make(map[string]slot), limit: maxBytes, free: minFree}
	if err = j.recover(); err != nil {
		d.Close()
		return nil, err
	}
	return j, nil
}

func makeDir(path string) error {
	_, err := os.Lstat(path)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if err = makeDir(parent); err != nil {
		return err
	}
	if err = os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	d, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (j *Journal) recover() error {
	info, err := j.dir.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return os.ErrPermission
	}
	if err = syscall.Flock(int(j.dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	names, err := j.dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == ".identity" {
			j.identity, err = j.readIdentity()
			if err != nil {
				return err
			}
			continue
		}
		id, ok := strings.CutSuffix(name, ".slot")
		if !ok || !valid(id) {
			return fmt.Errorf("unexpected journal entry %q", name)
		}
		f, err := j.file(id, os.O_RDONLY)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		_, err = readEvent(f, id)
		f.Close()
		s := slot{ready, uint64(info.Size())}
		if errors.Is(err, ErrReconciliation) {
			s.state = unresolved
		} else if err != nil {
			return err
		}
		j.slots[id] = s
		j.used += s.size
	}
	return nil
}

func valid(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func (j *Journal) file(id string, flags int) (*os.File, error) {
	fd, err := syscall.Openat(int(j.dir.Fd()), id+".slot", flags|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), id+".slot")
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || info.Size() > reservation {
		f.Close()
		return nil, os.ErrPermission
	}
	return f, nil
}

func (j *Journal) Admit(id string, intent []byte) error {
	if !valid(id) || len(intent) == 0 || len(intent) > maxIntent {
		return os.ErrInvalid
	}
	j.life.RLock()
	defer j.life.RUnlock()
	if j.dir == nil {
		return os.ErrClosed
	}
	if j.identity != "" && !j.bound {
		return ErrDatabase
	}
	j.mu.Lock()
	if j.fault != nil {
		err := j.fault
		j.mu.Unlock()
		return err
	}
	if _, ok := j.slots[id]; ok {
		j.mu.Unlock()
		return ErrConflict
	}
	if j.used > j.limit-reservation {
		j.mu.Unlock()
		return ErrCapacity
	}
	j.slots[id] = slot{writing, reservation}
	j.used += reservation
	j.mu.Unlock()
	err := j.reserve(id, intent)
	j.mu.Lock()
	defer j.mu.Unlock()
	if err != nil {
		delete(j.slots, id)
		j.used -= reservation
		if !errors.Is(err, ErrCapacity) {
			j.fault = err
		}
		return err
	}
	j.slots[id] = slot{active, reservation}
	return nil
}

func (j *Journal) reserve(id string, intent []byte) error {
	f, err := j.allocate(id)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = writeFrame(f, 0, "AGI1", id, intent); err != nil {
		return err
	}
	return j.dir.Sync()
}

func (j *Journal) allocate(id string) (*os.File, error) {
	j.allocation.Lock()
	defer j.allocation.Unlock()
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(int(j.dir.Fd()), &fs); err != nil {
		return nil, err
	}
	available := fs.Bavail * uint64(fs.Bsize)
	if available < reservation || available-reservation < j.free {
		return nil, ErrCapacity
	}
	f, err := j.file(id, os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err = syscall.Fallocate(int(f.Fd()), 0, 0, reservation); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (j *Journal) Finish(id string, event []byte) error {
	if !valid(id) || len(event) == 0 || len(event) > maxEvent {
		return os.ErrInvalid
	}
	j.life.RLock()
	defer j.life.RUnlock()
	if j.dir == nil {
		return os.ErrClosed
	}
	if j.identity != "" && !j.bound {
		return ErrDatabase
	}
	j.mu.Lock()
	s, ok := j.slots[id]
	if !ok {
		j.mu.Unlock()
		return os.ErrNotExist
	}
	if s.state != active {
		j.mu.Unlock()
		if s.state == ready {
			prev, err := j.load(id)
			if err != nil {
				return err
			}
			if bytes.Equal(event, prev) {
				return nil
			}
		}
		return ErrConflict
	}
	j.recorded++
	j.slots[id] = slot{writing, s.size}
	j.mu.Unlock()
	err := j.persist(id, event)
	j.mu.Lock()
	defer j.mu.Unlock()
	if err != nil {
		j.appendFailures++
		j.fault = err
		j.slots[id] = slot{unresolved, s.size}
		return err
	}
	size := uint64(terminal + header + len(event))
	j.used -= s.size - size
	j.spooled++
	j.slots[id] = slot{ready, size}
	return nil
}

func (j *Journal) persist(id string, event []byte) error {
	f, err := j.file(id, os.O_RDWR)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = writeFrame(f, terminal, "AGE1", id, event); err != nil {
		return err
	}
	if err = f.Truncate(int64(terminal + header + len(event))); err != nil {
		return err
	}
	return f.Sync()
}

func checksum(id string, h, p []byte) uint32 {
	c := crc32.NewIEEE()
	c.Write(h[:8])
	io.WriteString(c, id)
	c.Write(p)
	return c.Sum32()
}

func writeFrame(f *os.File, offset int64, magic, id string, p []byte) error {
	var h [header]byte
	copy(h[:], magic)
	binary.BigEndian.PutUint32(h[4:], uint32(len(p)))
	binary.BigEndian.PutUint32(h[8:], checksum(id, h[:], p))
	if _, err := f.WriteAt(p, offset+header); err != nil {
		return err
	}
	if _, err := f.WriteAt(h[:], offset); err != nil {
		return err
	}
	return f.Sync()
}

func readFrame(f *os.File, offset int64, magic, id string, maxLen uint32) ([]byte, error) {
	var h [header]byte
	if _, err := f.ReadAt(h[:], offset); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[4:])
	if string(h[:4]) != magic || n == 0 || n > maxLen {
		return nil, ErrReconciliation
	}
	p := make([]byte, n)
	if _, err := f.ReadAt(p, offset+header); err != nil {
		return nil, err
	}
	if checksum(id, h[:], p) != binary.BigEndian.Uint32(h[8:]) {
		return nil, ErrReconciliation
	}
	return p, nil
}

func readEvent(f *os.File, id string) ([]byte, error) {
	_, err := readFrame(f, 0, "AGI1", id, maxIntent)
	var event []byte
	if err == nil {
		event, err = readFrame(f, terminal, "AGE1", id, maxEvent)
	}
	if errors.Is(err, io.EOF) {
		err = ErrReconciliation
	}
	return event, err
}

func (j *Journal) load(id string) ([]byte, error) {
	f, err := j.file(id, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readEvent(f, id)
}

func (j *Journal) ids(want state) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var ids []string
	for id, s := range j.slots {
		if s.state == want {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// Unresolved identifies interrupted or damaged requests, never synthetic cancellations.
func (j *Journal) Unresolved() []string { return j.ids(unresolved) }

// Replay retires each terminal only after commit returns nil. The callback must
// deduplicate by ID because a crash after commit can deliver the same event again.
func (j *Journal) Replay(commit func(string, []byte) error) error {
	return j.ReplayWithWorkers(1, commit)
}
func (j *Journal) ReplayWithWorkers(workers int, commit func(string, []byte) error) error {
	if workers < 1 || workers > 32 || commit == nil {
		return os.ErrInvalid
	}
	j.replay.Lock()
	defer j.replay.Unlock()
	j.life.RLock()
	defer j.life.RUnlock()
	if j.dir == nil {
		return os.ErrClosed
	}
	if j.identity != "" && !j.bound {
		return ErrDatabase
	}
	ids := j.ids(ready)
	for len(ids) > 0 {
		n := min(len(ids), 128)
		if workers == 1 {
			n = 1
		}
		batch := ids[:n]
		ids = ids[n:]
		results := make([]error, n)
		var wg sync.WaitGroup
		for worker := 0; worker < min(workers, n); worker++ {
			wg.Go(func() {
				for i := worker; i < n; i += workers {
					id := batch[i]
					event, err := j.load(id)
					if err != nil {
						j.replayFailure()
					} else {
						err = commit(id, event)
					}
					results[i] = err
				}
			})
		}
		wg.Wait()
		var first, fsErr error
		removed := 0
		for i, id := range batch {
			if results[i] != nil {
				if first == nil {
					first = results[i]
				}
				continue
			}
			if err := syscall.Unlinkat(int(j.dir.Fd()), id+".slot"); err != nil {
				j.replayFailure()
				fsErr = err
				break
			}
			removed++
			j.mu.Lock()
			j.used -= j.slots[id].size
			delete(j.slots, id)
			j.mu.Unlock()
		}
		if removed > 0 {
			if err := j.dir.Sync(); err != nil {
				j.replayFailure()
				fsErr = errors.Join(fsErr, err)
			}
		}
		if fsErr != nil {
			j.mu.Lock()
			j.fault = fsErr
			j.mu.Unlock()
			return fsErr
		}
		if first != nil {
			return first
		}
	}
	return nil
}

func (j *Journal) Close() error {
	j.life.Lock()
	defer j.life.Unlock()
	if j.dir == nil {
		return nil
	}
	err := j.dir.Close()
	j.dir = nil
	return err
}
