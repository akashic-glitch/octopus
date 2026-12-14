package checkpoint

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

type cursor struct {
	Version time.Time
	ID      string
}

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	f := File[cursor]{Path: filepath.Join(dir, "sub", "checkpoint.json")}

	if _, ok, err := f.Load(); ok || err != nil {
		t.Fatalf("empty: ok=%v err=%v", ok, err)
	}
	want := cursor{Version: time.Date(2026, 11, 26, 1, 2, 3, 0, time.UTC), ID: "a01000000000001AAA"}
	if err := f.Save(want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := f.Load()
	if err != nil || !ok || !got.Version.Equal(want.Version) || got.ID != want.ID {
		t.Fatalf("got %+v ok=%v err=%v", got, ok, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(f.Path))
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
}

func TestCorruptFile(t *testing.T) {
	f := File[cursor]{Path: filepath.Join(t.TempDir(), "checkpoint.json")}
	os.WriteFile(f.Path, []byte("{"), 0o600)
	if _, _, err := f.Load(); err == nil {
		t.Error("want error for a corrupt checkpoint, not a silent restart")
	}
}
