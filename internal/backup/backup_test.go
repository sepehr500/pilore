package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
)

type memoryBackend struct {
	mu      sync.Mutex
	objects map[string][]byte
	puts    map[string]int
}

func newMemoryBackend() *memoryBackend {
	return &memoryBackend{objects: make(map[string][]byte), puts: make(map[string]int)}
}

func (b *memoryBackend) Put(ctx context.Context, key string, r io.Reader, _ int64) error {
	data, err := io.ReadAll(contextReader{ctx, r})
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = data
	b.puts[key]++
	return nil
}

func (b *memoryBackend) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	data, ok := b.objects[key]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data))), nil
}

func (b *memoryBackend) Stat(ctx context.Context, key string) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	data, ok := b.objects[key]
	if !ok {
		return Info{}, ErrNotFound
	}
	return Info{Key: key, Size: int64(len(data))}, nil
}

func (b *memoryBackend) List(ctx context.Context, prefix string) ([]Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var infos []Info
	for key, data := range b.objects {
		if strings.HasPrefix(key, prefix) {
			infos = append(infos, Info{Key: key, Size: int64(len(data))})
		}
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Key < infos[j].Key })
	return infos, nil
}

func (b *memoryBackend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.objects, key)
	return nil
}

func (b *memoryBackend) String() string { return "memory" }

func writeSession(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func optionsFor(t *testing.T) Options {
	t.Helper()
	return Options{SessionsDir: t.TempDir(), Backend: newMemoryBackend()}
}

func mustRun(t *testing.T, o Options) *Manifest {
	t.Helper()
	m, err := Run(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func blobCount(t *testing.T, b Backend) int {
	t.Helper()
	infos, err := b.List(t.Context(), "blobs/")
	if err != nil {
		t.Fatal(err)
	}
	return len(infos)
}

func TestIncrementalRoundTrip(t *testing.T) {
	for _, kind := range []string{"memory", "dir"} {
		t.Run(kind, func(t *testing.T) {
			o := optionsFor(t)
			if kind == "dir" {
				b, err := ParseDestination(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				o.Backend = b
			}
			writeSession(t, o.SessionsDir, "project/a.jsonl", "first\n")
			writeSession(t, o.SessionsDir, "project/b.jsonl", "second\n")
			writeSession(t, o.SessionsDir, "project/c.jsonl", "third\n")
			writeSession(t, o.SessionsDir, "ignored.txt", "not a session")
			first := mustRun(t, o)
			if first.Totals.Files != 3 || blobCount(t, o.Backend) != 3 {
				t.Fatalf("unexpected first snapshot: %+v", first)
			}
			writeSession(t, o.SessionsDir, "project/a.jsonl", "first\nappended\n")
			writeSession(t, o.SessionsDir, "new/d.jsonl", "fourth\n")
			if err := os.Remove(filepath.Join(o.SessionsDir, "project/c.jsonl")); err != nil {
				t.Fatal(err)
			}
			p, err := Status(t.Context(), o)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.New) != 1 || len(p.Modified) != 1 || len(p.Unchanged) != 1 || len(p.Removed) != 1 {
				t.Fatalf("unexpected plan: %+v", p)
			}
			var hashCount int
			o.Progress = func(e Event) {
				if e.Phase == "hash" {
					hashCount++
				}
			}
			second := mustRun(t, o)
			if second.Key == first.Key || second.Totals.Files != 3 || hashCount != 2 || blobCount(t, o.Backend) != 5 {
				t.Fatalf("unexpected second snapshot: %+v, hashes=%d", second, hashCount)
			}
			for _, f := range second.Files {
				if f.Path == "project/c.jsonl" {
					t.Fatal("deleted session remains")
				}
			}
			if b, ok := o.Backend.(*memoryBackend); ok {
				for key, puts := range b.puts {
					if strings.HasPrefix(key, "blobs/") && puts != 1 {
						t.Errorf("blob %s uploaded %d times", key, puts)
					}
				}
			}
			hashCount = 0
			mustRun(t, o)
			if hashCount != 0 {
				t.Fatalf("unchanged files rehashed: %d", hashCount)
			}
			list, err := ListManifests(t.Context(), o.Backend)
			if err != nil || len(list) != 3 || len(list[0].Files) != 0 {
				t.Fatalf("list: %+v, %v", list, err)
			}
			if !list[0].Created.After(list[1].Created) {
				t.Fatal("manifests not newest first")
			}
		})
	}
}

func TestDedup(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "same bytes")
	writeSession(t, o.SessionsDir, "b.jsonl", "same bytes")
	m := mustRun(t, o)
	if blobCount(t, o.Backend) != 1 || m.Files[0].SHA256 != m.Files[1].SHA256 {
		t.Fatalf("not deduplicated: %+v", m)
	}
}

func TestCodec(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	for _, encrypted := range []bool{false, true} {
		for _, plaintext := range []string{"", "one\ntwo\n", strings.Repeat("a lot of compressible content\n", 10000)} {
			t.Run(fmt.Sprintf("age=%t/len=%d", encrypted, len(plaintext)), func(t *testing.T) {
				var recipients []age.Recipient
				if encrypted {
					recipients = []age.Recipient{id.Recipient()}
				}
				var encoded, decoded bytes.Buffer
				if err := Encode(t.Context(), &encoded, strings.NewReader(plaintext), recipients); err != nil {
					t.Fatal(err)
				}
				if err := Decode(t.Context(), &decoded, &encoded, []age.Identity{id}); err != nil {
					t.Fatal(err)
				}
				if decoded.String() != plaintext {
					t.Fatal("codec round trip differs")
				}
			})
		}
	}
	if err := Decode(t.Context(), io.Discard, strings.NewReader("garbage"), nil); err == nil {
		t.Fatal("unrecognized encoding accepted")
	}
	var encrypted bytes.Buffer
	if err := Encode(t.Context(), &encrypted, strings.NewReader("secret"), []age.Recipient{id.Recipient()}); err != nil {
		t.Fatal(err)
	}
	if err := Decode(t.Context(), io.Discard, &encrypted, nil); err == nil {
		t.Fatal("encrypted payload decoded without identity")
	}
}

func TestVerifyDetectsMissingAndCorrupt(t *testing.T) {
	for _, corruption := range []string{"missing", "truncated", "same-size"} {
		t.Run(corruption, func(t *testing.T) {
			o := optionsFor(t)
			writeSession(t, o.SessionsDir, "a.jsonl", strings.Repeat("content\n", 200))
			m := mustRun(t, o)
			if report, err := Verify(t.Context(), o, "", 0); err != nil || report.Files != 1 || report.Sampled != 1 {
				t.Fatalf("valid verify: %+v, %v", report, err)
			}
			b := o.Backend.(*memoryBackend)
			key := "blobs/" + m.Files[0].SHA256
			switch corruption {
			case "missing":
				delete(b.objects, key)
			case "truncated":
				b.objects[key] = b.objects[key][:3]
			case "same-size":
				b.objects[key][len(b.objects[key])-1] ^= 0xff
			}
			report, err := Verify(t.Context(), o, "latest", 0)
			if err == nil || len(report.Issues) == 0 {
				t.Fatalf("undetected %s: %+v, %v", corruption, report, err)
			}
		})
	}
}

func TestRestoreBytesMtimesAndConflicts(t *testing.T) {
	o := optionsFor(t)
	for name, text := range map[string]string{"project/a.jsonl": "a\n", "project/b.jsonl": "b\n", "empty.jsonl": ""} {
		writeSession(t, o.SessionsDir, name, text)
		mtime := time.Date(2025, 6, 1, 12, 30, 1, 123456789, time.UTC)
		if err := os.Chtimes(filepath.Join(o.SessionsDir, name), mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	m := mustRun(t, o)
	target := filepath.Join(t.TempDir(), "restored")
	report, err := Restore(t.Context(), o, m.Key, target, false)
	if err != nil || report.Written != 3 {
		t.Fatalf("restore: %+v, %v", report, err)
	}
	for _, f := range m.Files {
		original, err := os.ReadFile(filepath.Join(o.SessionsDir, f.Path))
		if err != nil {
			t.Fatal(err)
		}
		restored, err := os.ReadFile(filepath.Join(target, f.Path))
		if err != nil || !bytes.Equal(restored, original) {
			t.Fatalf("bytes differ for %s: %v", f.Path, err)
		}
		info, err := os.Stat(filepath.Join(target, f.Path))
		if err != nil || info.ModTime().UnixNano() != f.MtimeNS {
			t.Fatalf("mtime differs for %s: %v", f.Path, err)
		}
	}
	writeSession(t, target, "project/a.jsonl", "local changes")
	report, err = Restore(t.Context(), o, "", target, false)
	if err != nil || len(report.Conflicts) != 1 || report.SkippedIdentical != 2 || report.Written != 0 {
		t.Fatalf("conflict restore: %+v, %v", report, err)
	}
	local, _ := os.ReadFile(filepath.Join(target, "project/a.jsonl"))
	if string(local) != "local changes" {
		t.Fatal("conflict was overwritten")
	}
	report, err = Restore(t.Context(), o, "", target, true)
	if err != nil || report.Written != 1 || report.SkippedIdentical != 2 {
		t.Fatalf("overwrite: %+v, %v", report, err)
	}
}

func TestEncryptedAndMixedDestination(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "plain.jsonl", "plain session")
	mustRun(t, o)
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	o.Recipients, o.Identities = []age.Recipient{id.Recipient()}, []age.Identity{id}
	writeSession(t, o.SessionsDir, "encrypted.jsonl", "encrypted session")
	m := mustRun(t, o)
	if m.Encoding != "zstd+age" {
		t.Fatal("incorrect encoding")
	}
	if _, err := Verify(t.Context(), o, "", 0); err != nil {
		t.Fatal(err)
	}
	if r, err := Restore(t.Context(), o, "", t.TempDir(), false); err != nil || r.Written != 2 {
		t.Fatalf("mixed restore: %+v %v", r, err)
	}
	writeSession(t, o.SessionsDir, "dedup.jsonl", "plain session")
	mustRun(t, o)
	if blobCount(t, o.Backend) != 2 {
		t.Fatal("mixed encoding dedup failed")
	}
}

func fabricateManifest(t *testing.T, b Backend, created time.Time, text string) Manifest {
	t.Helper()
	var encoded bytes.Buffer
	if err := Encode(t.Context(), &encoded, strings.NewReader(text), nil); err != nil {
		t.Fatal(err)
	}
	entry := FileEntry{Path: "a.jsonl", Size: int64(len(text)), MtimeMS: created.UnixMilli(), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(text))), BlobSize: int64(encoded.Len())}
	if err := b.Put(t.Context(), "blobs/"+entry.SHA256, &encoded, entry.BlobSize); err != nil {
		t.Fatal(err)
	}
	m := Manifest{Key: ManifestKey(created), Version: 1, Created: created, Encoding: "zstd", Files: []FileEntry{entry}, Totals: totalFiles([]FileEntry{entry})}
	if err := putJSON(t.Context(), b, m.Key, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRetentionAndPrune(t *testing.T) {
	o := optionsFor(t)
	o.KeepDaily, o.KeepMonthly = 2, 2
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	latest := fabricateManifest(t, o.Backend, today.Add(3*time.Hour), "newest")
	duplicateDay := fabricateManifest(t, o.Backend, today.Add(time.Hour), "older today")
	yesterday := fabricateManifest(t, o.Backend, today.AddDate(0, 0, -1).Add(time.Hour), "yesterday")
	monthly := fabricateManifest(t, o.Backend, month.AddDate(0, -1, 0), "last month")
	ancient := fabricateManifest(t, o.Backend, month.AddDate(0, -3, 0), "ancient")
	orphan := "blobs/" + strings.Repeat("f", 64)
	if err := o.Backend.Put(t.Context(), orphan, strings.NewReader("orphan"), 6); err != nil {
		t.Fatal(err)
	}
	report, err := Prune(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{duplicateDay.Key, ancient.Key} {
		if _, err := o.Backend.Stat(t.Context(), key); !errors.Is(err, ErrNotFound) {
			t.Errorf("manifest should be removed %s: %v", key, err)
		}
	}
	// On the first of a month, yesterday wins that month's bucket instead.
	expectKept := []string{latest.Key, yesterday.Key}
	if yesterday.Created.Month() != monthly.Created.Month() || yesterday.Key == monthly.Key {
		expectKept = append(expectKept, monthly.Key)
	}
	for _, key := range expectKept {
		if _, err := o.Backend.Stat(t.Context(), key); err != nil {
			t.Errorf("kept manifest missing %s: %v", key, err)
		}
	}
	if _, err := o.Backend.Stat(t.Context(), orphan); !errors.Is(err, ErrNotFound) {
		t.Fatal("orphan retained")
	}
	if len(report.Manifests) < 2 || len(report.Blobs) < 3 {
		t.Fatalf("prune report: %+v", report)
	}
	m, err := selectedManifest(t.Context(), o.Backend, "")
	if err != nil || m.Key != latest.Key {
		t.Fatalf("latest: %+v %v", m, err)
	}
}

func TestRetentionCalendarWindows(t *testing.T) {
	now := time.Date(2026, 9, 11, 18, 0, 0, 0, time.UTC)
	var ms []Manifest
	for i, value := range []string{"2026-09-11T17:00:00Z", "2026-09-11T10:00:00Z", "2026-09-10T20:00:00Z", "2026-09-01T20:00:00Z", "2026-08-20T20:00:00Z", "2026-08-01T20:00:00Z", "2026-07-20T20:00:00Z"} {
		created, _ := time.Parse(time.RFC3339, value)
		ms = append(ms, Manifest{Key: fmt.Sprint(i), Created: created})
	}
	kept, deleted := retention(ms, 2, 2, now)
	var keys []string
	for _, m := range kept {
		keys = append(keys, m.Key)
	}
	if !reflect.DeepEqual(keys, []string{"0", "2", "4"}) || !reflect.DeepEqual(deleted, []string{"1", "3", "5", "6"}) {
		t.Fatalf("retention: kept=%v deleted=%v", keys, deleted)
	}
	kept, deleted = retention(ms, 0, 0, now)
	if len(kept) != len(ms) || len(deleted) != 0 {
		t.Fatal("zero retention did not keep all")
	}
	kept, _ = retention(ms[len(ms)-1:], 1, 1, now)
	if len(kept) != 1 {
		t.Fatal("newest overall must be retained even outside windows")
	}
}

type cancelBackend struct {
	Backend
	cancel context.CancelFunc
}

func (b cancelBackend) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if strings.HasPrefix(key, "blobs/") {
		b.cancel()
		return ctx.Err()
	}
	return b.Backend.Put(ctx, key, r, size)
}

func TestInterruptedRunDoesNotPublishManifest(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "first")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	memory := o.Backend
	o.Backend = cancelBackend{memory, cancel}
	if _, err := Run(ctx, o); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	infos, err := memory.List(t.Context(), "manifests/")
	if err != nil || len(infos) != 0 {
		t.Fatalf("interrupted run published manifest: %v %v", infos, err)
	}
}

type truncateBackend struct{ Backend }

func (b truncateBackend) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if strings.HasPrefix(key, "blobs/") {
		return b.Backend.Put(ctx, key, io.LimitReader(r, 1), 1)
	}
	return b.Backend.Put(ctx, key, r, size)
}

func TestRunStatsEveryUpload(t *testing.T) {
	o := optionsFor(t)
	memory := o.Backend
	o.Backend = truncateBackend{memory}
	writeSession(t, o.SessionsDir, "a.jsonl", "content")
	if _, err := Run(t.Context(), o); err == nil || !strings.Contains(err.Error(), "expected") {
		t.Fatalf("truncated upload accepted: %v", err)
	}
	infos, err := memory.List(t.Context(), "manifests/")
	if err != nil || len(infos) != 0 {
		t.Fatal("bad upload published manifest")
	}
}

func TestRestoreRejectsTraversalAndSymlinks(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "escape/a.jsonl", "content")
	m := mustRun(t, o)
	target, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(target, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(t.Context(), o, "", target, true); err == nil {
		t.Fatal("restore followed escaping symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "a.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restore wrote outside target")
	}
	m.Files[0].Path = "../outside.jsonl"
	if err := putJSON(t.Context(), o.Backend, m.Key, m); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(t.Context(), o, m.Key, t.TempDir(), false); err == nil {
		t.Fatal("traversing manifest accepted")
	}
}

func TestPruneFailsClosedOnCorruptManifest(t *testing.T) {
	o := optionsFor(t)
	writeSession(t, o.SessionsDir, "a.jsonl", "content")
	m := mustRun(t, o)
	if err := o.Backend.Put(t.Context(), m.Key, strings.NewReader("bad json"), 8); err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(t.Context(), o); err == nil {
		t.Fatal("prune accepted corrupt manifest")
	}
	if blobCount(t, o.Backend) != 1 {
		t.Fatal("prune deleted blob referenced by unreadable manifest")
	}
}

func TestCancellationAtEntry(t *testing.T) {
	o := optionsFor(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	operations := []func() error{
		func() error { _, err := Status(ctx, o); return err },
		func() error { _, err := Run(ctx, o); return err },
		func() error { _, err := Verify(ctx, o, "", 0); return err },
		func() error { _, err := Restore(ctx, o, "", t.TempDir(), false); return err },
		func() error { _, err := Prune(ctx, o); return err },
		func() error { _, err := ListManifests(ctx, o.Backend); return err },
		func() error { return Encode(ctx, io.Discard, strings.NewReader("test"), nil) },
		func() error { return Decode(ctx, io.Discard, strings.NewReader("test"), nil) },
	}
	for i, op := range operations {
		if err := op(); !errors.Is(err, context.Canceled) {
			t.Errorf("operation %d: expected cancellation, got %v", i, err)
		}
	}
}
