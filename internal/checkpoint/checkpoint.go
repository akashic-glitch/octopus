// Package checkpoint persists a poller's state (how far it has got, and for
// Baby Shark the calls waiting on a transcript) as JSON in a file, so a
// restart carries on where it left off.
package checkpoint

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// File stores a value of type T as JSON in a file (on a Fly volume in
// production). Octopus stores a source.Cursor.
type File[T any] struct {
	Path string
}

// Load returns the saved value, or ok=false if none has been saved yet.
func (f File[T]) Load() (c T, ok bool, err error) {
	raw, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, false, err
	}
	return c, true, nil
}

// Save writes the value atomically: a crash leaves the old or the new
// value, never a partial file.
func (f File[T]) Save(c T) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(f.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".checkpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.Path)
}
