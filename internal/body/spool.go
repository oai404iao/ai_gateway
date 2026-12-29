package body

import (
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

type Spool struct {
	MaxBytes, MinFreeBytes int64
	mu                     sync.Mutex
	counters               SpoolStats
}

type SpoolStats struct {
	Capacity  int64   `json:"capacity_bytes"`
	MinFree   int64   `json:"min_free_bytes"`
	Reserved  int64   `json:"reserved_bytes"`
	Active    int64   `json:"active_files"`
	Bytes     int64   `json:"active_bytes"`
	Available *uint64 `json:"available_bytes"`
	Total     uint64  `json:"spooled_total"`
	Written   uint64  `json:"spooled_bytes_total"`
	Failures  uint64  `json:"storage_failures_total"`
}

func (s *Spool) Stats(dir string) SpoolStats {
	s.mu.Lock()
	v := s.counters
	v.Capacity = s.capacity()
	v.MinFree = s.MinFreeBytes
	s.mu.Unlock()
	var stat unix.Statfs_t
	if unix.Statfs(dir, &stat) == nil {
		available := stat.Bavail * uint64(stat.Bsize)
		v.Available = &available
	}
	return v
}

func (s *Spool) capacity() int64 {
	if s.MaxBytes == 0 {
		return 1 << 30
	}
	return s.MaxBytes
}

type EditFile interface {
	io.ReadWriteCloser
	Rewind() (int64, error)
}

// One charge per inode. Each replay owns a distinct descriptor and releases one reference.
type spoolFile struct {
	descriptor
	size int64
	refs int
}

type descriptor struct {
	disk   *os.File
	spool  *Spool
	close  func() error
	closed atomic.Bool
}

func (s *Spool) failure(err error) error {
	s.mu.Lock()
	s.counters.Failures++
	s.mu.Unlock()
	return errors.Join(ErrStorage, err)
}

func (s *Spool) create(dir string) (*spoolFile, error) {
	if dir == "" {
		return nil, s.failure(os.ErrInvalid)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, s.failure(err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, s.failure(err)
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, s.failure(os.ErrPermission)
	}
	file, err := os.CreateTemp(dir, "edit-*")
	if err != nil {
		return nil, s.failure(err)
	}
	f := &spoolFile{refs: 1}
	f.descriptor = descriptor{disk: file, spool: s, close: f.closer(file)}
	s.mu.Lock()
	s.counters.Active++
	s.counters.Total++
	s.mu.Unlock()
	if err = os.Remove(file.Name()); err != nil {
		f.Close()
		return nil, s.failure(err)
	}
	return f, nil
}

func (f *descriptor) readResult(n int, err error) (int, error) {
	// Cancelling an upload can close the descriptor during a read.
	if err == nil || err == io.EOF || f.closed.Load() && errors.Is(err, os.ErrClosed) {
		return n, err
	}
	return n, f.spool.failure(err)
}

func (f *descriptor) ReadAt(p []byte, off int64) (int, error) {
	return f.readResult(f.disk.ReadAt(p, off))
}

func (f *spoolFile) Read(p []byte) (int, error) { return f.readResult(f.disk.Read(p)) }
func (f *descriptor) Close() error {
	f.closed.Store(true)
	return f.close()
}

func (f *spoolFile) Rewind() (int64, error) {
	if _, err := f.disk.Seek(0, io.SeekStart); err != nil {
		return 0, f.spool.failure(err)
	}
	return f.size, nil
}

func (f *spoolFile) Write(p []byte) (int, error) { return f.write(f.disk, p) }

// Reserve before sampling the filesystem. Later writers must account for this
// write until it is either visible to statfs or rolled back.
func (s *Spool) reserve(n int64) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > s.capacity()-s.counters.Bytes-s.counters.Reserved {
		s.counters.Failures++
		return 0, false
	}
	s.counters.Reserved += n
	return s.counters.Reserved, true
}

func (f *spoolFile) checkSpace(pending int64) error {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(f.disk.Fd()), &stat); err != nil {
		return err
	}
	if stat.Bavail*uint64(stat.Bsize) < uint64(f.spool.MinFreeBytes)+uint64(pending) {
		return unix.ENOSPC
	}
	return nil
}

func (f *spoolFile) write(dst io.Writer, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s := f.spool
	requested := int64(len(p))
	pending, ok := s.reserve(requested)
	if !ok {
		return 0, ErrStorage
	}
	var n int
	var err error
	if s.MinFreeBytes > 0 {
		err = f.checkSpace(pending)
	}
	if err == nil {
		n, err = dst.Write(p)
	}
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	s.mu.Lock()
	s.counters.Reserved -= requested
	f.size += int64(n)
	s.counters.Bytes += int64(n)
	s.counters.Written += uint64(n)
	s.mu.Unlock()
	if err != nil {
		return n, s.failure(err)
	}
	return n, nil
}

func (f *spoolFile) duplicate() (*descriptor, error) {
	fd, err := unix.FcntlInt(f.disk.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, f.spool.failure(err)
	}
	file := os.NewFile(uintptr(fd), "edit-replay")
	f.spool.mu.Lock()
	f.refs++
	f.spool.mu.Unlock()
	return &descriptor{disk: file, spool: f.spool, close: f.closer(file)}, nil
}

func (f *spoolFile) closer(file *os.File) func() error {
	return sync.OnceValue(func() error {
		err := file.Close()
		s := f.spool
		s.mu.Lock()
		f.refs--
		if f.refs == 0 {
			s.counters.Active--
			s.counters.Bytes -= f.size
		}
		s.mu.Unlock()
		return err
	})
}
