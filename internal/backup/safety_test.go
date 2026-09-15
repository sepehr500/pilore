package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusDoesNotWrite(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "session")
	b := o.Backend.(*memoryBackend)
	if _, err := Status(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if len(b.objects) != 0 || len(b.puts) != 0 {
		t.Fatal("status wrote objects")
	}
	mustRun(t, o)
	puts := 0
	for _, count := range b.puts {
		puts += count
	}
	if _, err := Status(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	remaining := 0
	for _, count := range b.puts {
		remaining += count
	}
	if puts != remaining {
		t.Fatal("status rewrote existing objects")
	}
}

func TestStatusPreviewsPostRunRetention(t *testing.T) {
	o := optionsFor(t)
	o.KeepDaily = 30
	writeSession(t, o.SessionsDir, "a.jsonl", "session")
	first := mustRun(t, o)
	p, err := Status(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if time.Now().UTC().Format("2006-01-02") != first.Created.UTC().Format("2006-01-02") {
		t.Skip("test crossed UTC midnight")
	}
	if len(p.Prune) != 1 || p.Prune[0] != first.Key {
		t.Fatalf("status did not preview same-day expiration: %v", p.Prune)
	}
	mustRun(t, o)
	if _, err := o.Backend.Stat(t.Context(), first.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run did not apply previewed retention: %v", err)
	}
}

func TestSameSizeSubmillisecondChange(t *testing.T) {
	o := optionsFor(t)
	name := filepath.Join(o.SessionsDir, "a.jsonl")
	writeSession(t, o.SessionsDir, "a.jsonl", "first")
	mtime := time.Unix(1700000000, 123000001)
	if err := os.Chtimes(name, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	first := mustRun(t, o)
	writeSession(t, o.SessionsDir, "a.jsonl", "other")
	mtime = mtime.Add(time.Nanosecond)
	if err := os.Chtimes(name, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().UnixNano() == first.Files[0].MtimeNS {
		t.Skip("filesystem has no submillisecond timestamp precision")
	}
	p, err := Status(t.Context(), o)
	if err != nil || len(p.Modified) != 1 {
		t.Fatalf("missed same-size edit: %+v %v", p, err)
	}
	second := mustRun(t, o)
	if second.Files[0].SHA256 == first.Files[0].SHA256 {
		t.Fatal("same-size edit reused stale hash")
	}
}

func TestRestoreOldSnapshotAfterDeletion(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "first")
	old := mustRun(t, o)
	if err := os.Remove(filepath.Join(o.SessionsDir, "a.jsonl")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, o)
	target := t.TempDir()
	r, err := Restore(t.Context(), o, old.Key, target, false)
	if err != nil || r.Written != 1 {
		t.Fatalf("restore old snapshot: %+v %v", r, err)
	}
	b, err := os.ReadFile(filepath.Join(target, "a.jsonl"))
	if err != nil || string(b) != "first" {
		t.Fatalf("restored contents: %q %v", b, err)
	}
}

func TestRestoreCorruptBlobLeavesLocalUntouched(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "first")
	m := mustRun(t, o)
	if err := o.Backend.Put(t.Context(), "blobs/"+m.Files[0].SHA256, strings.NewReader("bad payload"), 11); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	writeSession(t, target, "a.jsonl", "local")
	if _, err := Restore(t.Context(), o, "", target, true); err == nil {
		t.Fatal("corrupt restore succeeded")
	}
	b, err := os.ReadFile(filepath.Join(target, "a.jsonl"))
	if err != nil || string(b) != "local" {
		t.Fatalf("corrupt restore touched local file: %q %v", b, err)
	}
	files, err := os.ReadDir(target)
	if err != nil || len(files) != 1 {
		t.Fatalf("restore leaked temporary files: %v %v", files, err)
	}
}

type arrivingFileBackend struct {
	Backend
	arrive func()
}

func (b arrivingFileBackend) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasPrefix(key, "blobs/") {
		b.arrive()
	}
	return b.Backend.Get(ctx, key)
}

func TestRestoreNoClobberRace(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "remote")
	mustRun(t, o)
	target := t.TempDir()
	o.Backend = arrivingFileBackend{Backend: o.Backend, arrive: func() {
		if err := os.WriteFile(filepath.Join(target, "a.jsonl"), []byte("arrived during download"), 0600); err != nil {
			panic(err)
		}
	}}
	r, err := Restore(t.Context(), o, "", target, false)
	if err != nil || len(r.Conflicts) != 1 || r.Written != 0 {
		t.Fatalf("no-clobber race: %+v %v", r, err)
	}
	b, err := os.ReadFile(filepath.Join(target, "a.jsonl"))
	if err != nil || string(b) != "arrived during download" {
		t.Fatalf("concurrently created file overwritten: %q %v", b, err)
	}
}

func TestMissingLatestIsNotFreshDestination(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "first")
	m := mustRun(t, o)
	if err := o.Backend.Delete(t.Context(), m.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := Status(t.Context(), o); err == nil {
		t.Fatal("dangling latest treated as fresh backup")
	}
}

func TestVerifySamplesDistinctBlobs(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "same")
	writeSession(t, o.SessionsDir, "b.jsonl", "same")
	writeSession(t, o.SessionsDir, "c.jsonl", "different")
	mustRun(t, o)
	for sample, expected := range map[int]int{0: 2, -1: 2, 1: 1, 10: 2} {
		r, err := Verify(t.Context(), o, "", sample)
		if err != nil || r.Files != 3 || r.Sampled != expected {
			t.Fatalf("sample %d: %+v %v", sample, r, err)
		}
	}
}

func TestCancelledRestoreWritesNothing(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "remote")
	mustRun(t, o)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o.Backend = arrivingFileBackend{Backend: o.Backend, arrive: cancel}
	target := t.TempDir()
	if _, err := Restore(ctx, o, "", target, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled restore, got %v", err)
	}
	files, err := os.ReadDir(target)
	if err != nil || len(files) != 0 {
		t.Fatalf("cancelled restore left files: %v %v", files, err)
	}
}
