// Package diagnostics keeps bounded admin-only upstream captures, independent of metering.
package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

const maxRecord = 1 << 30
const maxPending = 192 << 20
const maxEntries = 65536
const tempPrefix = ".new-"

var ErrCapacity = errors.New("diagnostics capacity too small for record")
var errBusy = errors.New("diagnostics busy")

type entry struct {
	id   string
	size int64
	at   time.Time
}

type Store struct {
	pendingMu    sync.Mutex
	pending      map[string]chan struct{}
	pendingBytes int
	jobs         chan record
	stopped      chan struct{}

	mu          sync.Mutex
	dir         string
	limit, used int64
	retention   atomic.Int64
	queue       []entry
	seen        map[string]bool
}

func tempName(name string) bool {
	suffix, ok := strings.CutPrefix(name, tempPrefix)
	if !ok {
		return false
	}
	// Go's os.CreateTemp appends a uint32 in canonical decimal form.
	n, err := strconv.ParseUint(suffix, 10, 32)
	return err == nil && strconv.FormatUint(n, 10) == suffix
}

// New requires exclusive gateway ownership before reclaiming abandoned writes.
func New(dir string, maxBytes int64, days int) (*Store, error) {
	if dir == "" || maxBytes <= 0 {
		return nil, os.ErrInvalid
	}

	path := filepath.Join(dir, "raw-v1")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, os.ErrPermission
	}
	s := &Store{dir: path, limit: maxBytes, seen: map[string]bool{}}
	files, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		temp := tempName(file.Name())
		if !temp && (!ok || !consolehttp.ValidID(id)) {
			continue
		}
		info, err := file.Info()
		if err != nil {
			return nil, err
		}
		if temp {
			if !safeFile(info) || info.Mode()&^0600 != 0 {
				continue
			}
			if err := os.Remove(filepath.Join(path, file.Name())); err != nil {
				return nil, err
			}
			continue
		}
		if !safeFile(info) {
			return nil, os.ErrPermission
		}
		s.track(entry{id, info.Size(), info.ModTime()})
	}
	slices.SortFunc(s.queue, func(a, b entry) int { return a.at.Compare(b.at) })
	if err = s.SetRetention(days); err != nil {
		return nil, err
	}
	if err = s.trim(time.Now(), 0); err != nil {
		return nil, err
	}
	s.pending = make(map[string]chan struct{})
	s.jobs = make(chan record, 512)
	s.stopped = make(chan struct{})
	go s.run(s.jobs)
	return s, nil
}

func safeFile(info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1 && info.Size() <= maxRecord
}

func (s *Store) SetRetention(days int) error {
	if days < 1 || days > 3650 {
		return os.ErrInvalid
	}
	s.retention.Store(int64(time.Duration(days) * 24 * time.Hour))
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.jobs != nil && len(s.jobs) == 0 {
		s.jobs <- record{}
	}
	return nil
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".json") }
func (s *Store) track(e entry)         { s.queue = append(s.queue, e); s.used += e.size; s.seen[e.id] = true }
func (s *Store) trim(now time.Time, need int64) error {
	for len(s.queue) > 0 {
		e := s.queue[0]
		if s.used <= s.limit-need && now.Sub(e.at) < time.Duration(s.retention.Load()) && len(s.queue) <= maxEntries && !(need > 0 && len(s.queue) == maxEntries) {
			break
		}
		if err := os.Remove(s.path(e.id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		delete(s.seen, e.id)
		s.used -= e.size
		s.queue[0] = entry{}
		s.queue = s.queue[1:]
	}
	return nil
}

func (v record) size() int {
	n := len(v.Request) + len(v.Body) + len(v.Frame) + len(v.Tail) + len(v.Lifecycle)
	if v.Usage != nil {
		n += len(v.Usage.Raw)
	}
	for _, headers := range [][][2]string{v.RequestHeaders, v.Headers} {
		for _, pair := range headers {
			n += len(pair[0]) + len(pair[1])
		}
	}
	return n
}

func (s *Store) RecordLifecycle(e ledger.Event, c *Capture, request []byte, facts upstream.Facts, life Lifecycle) error {
	if s == nil {
		return nil
	}
	snapshot, err := life.snapshot()
	if err != nil {
		return err
	}
	return s.record(e, c, request, facts, snapshot)
}

func (s *Store) record(e ledger.Event, c *Capture, request []byte, facts upstream.Facts, life json.RawMessage) error {
	if !consolehttp.ValidID(e.ID) {
		return os.ErrInvalid
	}
	value, ok := c.project(e, request, facts, life)
	if !ok {
		return nil
	}
	size := value.size()
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.jobs == nil {
		return os.ErrClosed
	}
	if s.pending[e.ID] != nil {
		return nil
	}
	if len(s.jobs) == cap(s.jobs) || size > maxPending-s.pendingBytes || int64(size) > s.limit {
		return ErrCapacity
	}
	s.pending[e.ID] = make(chan struct{})
	s.pendingBytes += size
	s.jobs <- value
	return nil
}

func (s *Store) run(jobs <-chan record) {
	defer close(s.stopped)
	for v := range jobs {
		if v.ID == "" {
			s.mu.Lock()
			err := s.trim(time.Now(), 0)
			s.mu.Unlock()
			if err != nil {
				slog.Warn("diagnostic retention update failed")
			}
			continue
		}
		if err := s.write(v); err != nil {
			slog.Warn("diagnostic write failed", "id", v.ID)
		}
		s.pendingMu.Lock()
		s.release(v)
		s.pendingMu.Unlock()
	}
}

func (s *Store) release(v record) {
	close(s.pending[v.ID])
	delete(s.pending, v.ID)
	s.pendingBytes -= v.size()
}

func (s *Store) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.close(ctx, false)
}

func (s *Store) Shutdown(ctx context.Context) {
	s.close(ctx, true)
}

func (s *Store) close(ctx context.Context, discard bool) {
	dropped := 0
	s.pendingMu.Lock()
	if s.jobs != nil {
		close(s.jobs)
		if discard {
			for v := range s.jobs {
				if v.ID != "" {
					s.release(v)
					dropped++
				}
			}
		}
		s.jobs = nil
	}
	s.pendingMu.Unlock()
	if dropped != 0 {
		slog.Warn("diagnostics discarded", "dropped", dropped)
	}
	select {
	case <-s.stopped:
	case <-ctx.Done():
		slog.Warn("diagnostics shutdown timed out")
	}
}

func (s *Store) write(value record) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	size := int64(len(data))
	if size > s.limit || size > maxRecord {
		return ErrCapacity
	}
	if err = s.trim(now, 0); err != nil || s.seen[value.ID] {
		return err
	}
	if err = s.trim(now, size); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, tempPrefix)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), s.path(value.ID)); err != nil {
		return err
	}
	s.track(entry{value.ID, size, now})
	return nil
}

func (s *Store) read(ctx context.Context, id string) (record, error) {
	if s == nil || !consolehttp.ValidID(id) {
		return record{}, os.ErrNotExist
	}
	s.pendingMu.Lock()
	done := s.pending[id]
	s.pendingMu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return record{}, errBusy
		}
	}
	return s.withReadLock(ctx, func() (record, error) { return s.readFile(id) })
}

func (s *Store) withReadLock(ctx context.Context, read func() (record, error)) (record, error) {
	if ctx.Err() != nil || !s.mu.TryLock() {
		return record{}, errBusy
	}
	type result struct {
		value record
		err   error
	}
	done := make(chan result, 1)
	go func() {
		v, err := read()
		s.mu.Unlock()
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		return record{}, errBusy
	}
}

func (s *Store) readFile(id string) (record, error) {
	if err := s.trim(time.Now(), 0); err != nil {
		return record{}, err
	}
	if !s.seen[id] {
		return record{}, os.ErrNotExist
	}
	f, err := os.OpenFile(s.path(id), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return record{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return record{}, err
	}
	if !safeFile(info) {
		return record{}, os.ErrPermission
	}
	var v record
	data, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return record{}, err
	}
	if json.Unmarshal(data, &v) != nil || v.ID != id || v.At.IsZero() || v.Trigger == "" {
		return record{}, os.ErrInvalid
	}
	return v, nil
}

func (s *Store) Register(m *http.ServeMux, svc *auth.Service) {
	m.HandleFunc("GET /console/v1/request-logs/{id}/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		fail := func(code int) {
			consolehttp.Error(w, code, http.StatusText(code))
		}
		if _, ok := auth.RequireAdmin(w, r, svc.Authenticate); !ok {
			return
		}

		value, err := s.read(r.Context(), r.PathValue("id"))
		if errors.Is(err, errBusy) {
			fail(http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, os.ErrNotExist) {
			fail(404)
			return
		}
		if err != nil {
			fail(500)
			return
		}
		consolehttp.Write(w, 200, value)
	})
}
