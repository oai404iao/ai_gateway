// Package diagnostics keeps bounded, redacted anomaly records, independent of metering.
package diagnostics

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/ledger"
)

const maxRecord = 2048
const maxEntries = 65536

var ErrCapacity = errors.New("diagnostics capacity too small for record")

type entry struct {
	id   string
	size int64
	at   time.Time
}

type Store struct {
	mu          sync.Mutex
	dir         string
	limit, used int64
	retention   time.Duration
	queue       []entry
	seen        map[string]bool
}

func validID(id string) bool { u, err := uuid.Parse(id); return err == nil && u.String() == id }

func New(dir string, maxBytes int64, days int) (*Store, error) {
	if dir == "" || maxBytes <= 0 {
		return nil, os.ErrInvalid
	}
	// Raw records from the old gateway must never enter this reader or its eviction queue.
	path := filepath.Join(dir, "redacted-v1")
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
		if !ok || !validID(id) {
			continue
		}
		info, err := file.Info()
		if err != nil {
			return nil, err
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
	return s, nil
}

func safeFile(info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1 && info.Size() <= maxRecord
}

func (s *Store) SetRetention(days int) error {
	if days == 0 {
		days = 7
	}
	if days < 1 || days > 3650 {
		return os.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retention = time.Duration(days) * 24 * time.Hour
	return s.trim(time.Now(), 0)
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".json") }
func (s *Store) track(e entry)         { s.queue = append(s.queue, e); s.used += e.size; s.seen[e.id] = true }
func (s *Store) trim(now time.Time, need int64) error {
	for len(s.queue) > 0 {
		e := s.queue[0]
		if s.used <= s.limit-need && now.Sub(e.at) < s.retention && len(s.queue) <= maxEntries && !(need > 0 && len(s.queue) == maxEntries) {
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

// Record never serializes a ledger event. Only persist the fields selected by project.
func (s *Store) Record(e ledger.Event) error {
	if s == nil {
		return nil
	}
	value, ok := project(e)
	if !ok {
		return nil
	}
	if !validID(e.ID) {
		return os.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	value.At = now
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	size := int64(len(data))
	if size > s.limit || size > maxRecord {
		return ErrCapacity
	}
	if err = s.trim(now, 0); err != nil || s.seen[e.ID] {
		return err
	}
	if err = s.trim(now, size); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".new-")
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
	if err = os.Rename(f.Name(), s.path(e.ID)); err != nil {
		return err
	}
	s.track(entry{e.ID, size, now})
	return nil
}

func (s *Store) read(id string) (record, error) {
	if s == nil || !validID(id) {
		return record{}, os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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
	if json.Unmarshal(data, &v) != nil || v.ID != id || !v.valid() {
		return record{}, os.ErrInvalid
	}
	return v, nil
}

func (s *Store) Register(m *http.ServeMux, svc *auth.Service) {
	m.HandleFunc("GET /console/v1/request-logs/{id}/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fail := func(code int) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(code)})
		}
		actor, err := svc.Authenticate(r)
		if errors.Is(err, auth.ErrPasswordChangeRequired) {
			fail(403)
			return
		}
		if err != nil {
			fail(401)
			return
		}
		if actor.Role != "admin" {
			fail(403)
			return
		}
		value, err := s.read(r.PathValue("id"))
		if errors.Is(err, os.ErrNotExist) {
			fail(404)
			return
		}
		if err != nil {
			fail(500)
			return
		}
		_ = json.NewEncoder(w).Encode(value.view())
	})
}
