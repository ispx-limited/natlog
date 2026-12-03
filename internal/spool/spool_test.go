package spool

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPutOldestRemove(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put([]byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put([]byte("second")); err != nil {
		t.Fatal(err)
	}
	if s.Files() != 2 || s.Size() != 11 {
		t.Errorf("files=%d size=%d", s.Files(), s.Size())
	}
	path, data, ok, err := s.Oldest()
	if err != nil || !ok || string(data) != "first" {
		t.Fatalf("Oldest = %q %v %v", data, ok, err)
	}
	if err := s.Remove(path, len(data)); err != nil {
		t.Fatal(err)
	}
	_, data, ok, _ = s.Oldest()
	if !ok || string(data) != "second" {
		t.Errorf("after remove, oldest = %q %v", data, ok)
	}
	// Reopening sizes up what is on disk and discards a half-written file.
	if err := os.WriteFile(filepath.Join(dir, "x.bin.tmp"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Files() != 1 || s2.Size() != 6 {
		t.Errorf("reopened files=%d size=%d", s2.Files(), s2.Size())
	}
	if _, err := os.Stat(filepath.Join(dir, "x.bin.tmp")); !os.IsNotExist(err) {
		t.Error("temporary file survived reopen")
	}
}

func TestFull(t *testing.T) {
	s, err := Open(t.TempDir(), 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put([]byte("6789")); !errors.Is(err, ErrFull) {
		t.Errorf("Put over the limit: %v", err)
	}
}
