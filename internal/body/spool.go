package body

import (
	"sync"

	"golang.org/x/sys/unix"
)

type Spool struct {
	mu       sync.Mutex
	counters SpoolStats
}

type SpoolStats struct {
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
	s.mu.Unlock()
	var stat unix.Statfs_t
	if unix.Statfs(dir, &stat) == nil {
		available := stat.Bavail * uint64(stat.Bsize)
		v.Available = &available
	}
	return v
}
