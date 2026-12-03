// Package spool keeps encoded batches on disk while an output cannot take
// them. An output that fails to deliver a batch puts it here and goes on
// accepting events; a replayer drains the spool oldest first once the
// output recovers. The spool is what lets a UDP syslog burst survive a
// store restart: the events are already parsed and encoded, so the file is
// exactly the body that will be sent, and nothing is parsed twice.
//
// Files are named by nanosecond time and a sequence number, written to a
// temporary name and renamed, so a half-written file is never replayed.
// The spool has a byte limit; when full, Put refuses and the caller counts
// a drop, loudly, because that is data an ISP may be legally required to
// hold and the operator must know the disk was too small.
package spool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrFull is returned by Put when the spool is at its byte limit.
var ErrFull = errors.New("spool is full")

// Spool is one directory of batches.
type Spool struct {
	dir      string
	maxBytes int64
	mu       sync.Mutex
	seq      uint64
	size     atomic.Int64
	files    atomic.Int64
}

// Open creates dir if needed, sizes up what is already there, and returns
// the spool. maxBytes of zero means no limit.
func Open(dir string, maxBytes int64) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("spool: %w", err)
	}
	s := &Spool{dir: dir, maxBytes: maxBytes}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("spool: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".tmp") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		if info, err := e.Info(); err == nil {
			s.size.Add(info.Size())
			s.files.Add(1)
		}
	}
	return s, nil
}

// Put stores one batch.
func (s *Spool) Put(data []byte) error {
	if s.maxBytes > 0 && s.size.Load()+int64(len(data)) > s.maxBytes {
		return ErrFull
	}
	s.mu.Lock()
	s.seq++
	name := fmt.Sprintf("%020d-%06d.bin", time.Now().UnixNano(), s.seq)
	s.mu.Unlock()
	final := filepath.Join(s.dir, name)
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("spool: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("spool: %w", err)
	}
	s.size.Add(int64(len(data)))
	s.files.Add(1)
	return nil
}

// Oldest returns the oldest batch and its path, or ok false when empty.
func (s *Spool) Oldest() (path string, data []byte, ok bool, err error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return "", nil, false, fmt.Errorf("spool: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".bin") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return "", nil, false, nil
	}
	sort.Strings(names)
	path = filepath.Join(s.dir, names[0])
	data, err = os.ReadFile(path)
	if err != nil {
		return "", nil, false, fmt.Errorf("spool: %w", err)
	}
	return path, data, true, nil
}

// Remove deletes a delivered batch.
func (s *Spool) Remove(path string, size int) error {
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	s.size.Add(-int64(size))
	s.files.Add(-1)
	return nil
}

// Size is the bytes held.
func (s *Spool) Size() int64 { return s.size.Load() }

// Files is the number of batches held.
func (s *Spool) Files() int64 { return s.files.Load() }
