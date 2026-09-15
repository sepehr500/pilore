package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
)

// Options configures one operation. Progress calls are serialized within an
// operation; callbacks should return promptly and must not modify the options.
// A destination must have only one writer (Run or Prune) at a time.
type Options struct {
	SessionsDir            string
	Backend                Backend
	Recipients             []age.Recipient
	Identities             []age.Identity
	KeepDaily, KeepMonthly int
	Concurrency            int
	Progress               func(Event)
}

// Event reports operation progress. Bytes is cumulative within a phase.
type Event struct {
	Phase       string
	Done, Total int
	Bytes       int64
	Key         string
	Err         error
}

// Plan describes metadata changes since the latest snapshot. UploadBytes is an
// upper bound: content deduplication after hashing can reduce actual transfers.
type Plan struct {
	Manifest                 *Manifest
	New, Modified, Unchanged []FileEntry
	Removed                  []FileEntry
	UploadBytes              int64
	Prune                    []string
}

func normalize(ctx context.Context, o Options) (Options, error) {
	if err := ctx.Err(); err != nil {
		return o, err
	}
	if o.Backend == nil {
		return o, fmt.Errorf("backup backend is required")
	}
	if o.KeepDaily < 0 || o.KeepMonthly < 0 || o.Concurrency < 0 {
		return o, fmt.Errorf("retention and concurrency must be nonnegative")
	}
	if o.Concurrency == 0 {
		o.Concurrency = 4
	}
	if o.Progress != nil {
		callback := o.Progress
		var mu sync.Mutex
		o.Progress = func(e Event) {
			mu.Lock()
			defer mu.Unlock()
			callback(e)
		}
	}
	return o, nil
}

func phaseProgress(o Options, phase string, total int) func(string, int64, error) {
	var mu sync.Mutex
	var done int
	var bytes int64
	return func(key string, size int64, err error) {
		if o.Progress == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		done++
		bytes += size
		o.Progress(Event{Phase: phase, Done: done, Total: total, Bytes: bytes, Key: key, Err: err})
	}
}

func scan(ctx context.Context, o Options) ([]FileEntry, error) {
	if o.SessionsDir == "" {
		return nil, fmt.Errorf("sessions directory is required")
	}
	root, err := os.OpenRoot(o.SessionsDir)
	if err != nil {
		return nil, fmt.Errorf("open sessions directory: %w", err)
	}
	defer root.Close()
	var files []FileEntry
	progress := phaseProgress(o, "scan", 0)
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(p, ".jsonl") || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("session %s is not a regular file", p)
		}
		files = append(files, FileEntry{Path: p, Size: info.Size(), MtimeMS: info.ModTime().UnixMilli(), MtimeNS: info.ModTime().UnixNano()})
		progress(p, info.Size(), nil)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan sessions: %w", err)
	}
	return files, ctx.Err()
}

func sameMetadata(a, b FileEntry) bool {
	if a.Size != b.Size {
		return false
	}
	if a.MtimeNS != 0 && b.MtimeNS != 0 {
		return a.MtimeNS == b.MtimeNS
	}
	return a.MtimeMS == b.MtimeMS
}

func diff(files []FileEntry, previous *Manifest) *Plan {
	p := &Plan{Manifest: previous}
	old := make(map[string]FileEntry)
	if previous != nil {
		for _, f := range previous.Files {
			old[f.Path] = f
		}
	}
	for _, f := range files {
		prev, exists := old[f.Path]
		switch {
		case !exists:
			p.New = append(p.New, f)
			p.UploadBytes += f.Size
		case sameMetadata(f, prev):
			p.Unchanged = append(p.Unchanged, prev)
		default:
			p.Modified = append(p.Modified, f)
			p.UploadBytes += f.Size
		}
		delete(old, f.Path)
	}
	for _, f := range old {
		p.Removed = append(p.Removed, f)
	}
	sort.Slice(p.Removed, func(i, j int) bool { return p.Removed[i].Path < p.Removed[j].Path })
	return p
}

func buildPlan(ctx context.Context, o Options) (*Plan, error) {
	files, err := scan(ctx, o)
	if err != nil {
		return nil, err
	}
	previous, err := selectedManifest(ctx, o.Backend, "")
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	return diff(files, previous), nil
}

// Status scans and compares metadata without hashing, uploading, or deleting.
func Status(ctx context.Context, o Options) (*Plan, error) {
	o, err := normalize(ctx, o)
	if err != nil {
		return nil, err
	}
	p, err := buildPlan(ctx, o)
	if err != nil {
		return nil, err
	}
	ms, err := allManifests(ctx, o.Backend)
	if err != nil {
		return nil, err
	}
	// Preview the retention that follows this backup, including the new
	// snapshot superseding an earlier backup in the same calendar bucket.
	now := time.Now().UTC()
	prospective := append([]Manifest{{Key: ManifestKey(now), Created: now}}, ms...)
	sort.Slice(prospective, func(i, j int) bool { return prospective[i].Created.After(prospective[j].Created) })
	_, p.Prune = retention(prospective, o.KeepDaily, o.KeepMonthly, now)
	return p, ctx.Err()
}

type stagedBlob struct {
	entry FileEntry
	name  string
}

func stageFile(ctx context.Context, root *os.Root, entry FileEntry, recipients []age.Recipient) (stagedBlob, error) {
	f, err := root.Open(filepath.FromSlash(entry.Path))
	if err != nil {
		return stagedBlob{}, fmt.Errorf("open session %s: %w", entry.Path, err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return stagedBlob{}, fmt.Errorf("stat session %s: %w", entry.Path, err)
	}
	if !before.Mode().IsRegular() || before.Size() < entry.Size ||
		(before.Size() == entry.Size && before.ModTime().UnixNano() != entry.MtimeNS) {
		return stagedBlob{}, fmt.Errorf("session %s changed while scanning; retry backup", entry.Path)
	}
	tmp, err := os.CreateTemp("", "pilore-backup-blob-*")
	if err != nil {
		return stagedBlob{}, fmt.Errorf("stage %s: %w", entry.Path, err)
	}
	keep := false
	defer func() {
		tmp.Close()
		if !keep {
			os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	limited := &io.LimitedReader{R: f, N: entry.Size}
	if err := Encode(ctx, tmp, io.TeeReader(limited, h), recipients); err != nil {
		return stagedBlob{}, fmt.Errorf("encode %s: %w", entry.Path, err)
	}
	after, err := f.Stat()
	if err != nil {
		return stagedBlob{}, fmt.Errorf("restat session %s: %w", entry.Path, err)
	}
	// Live sessions are append-only: capture exactly the scanned prefix. Reject
	// truncation or in-place changes; a growing file is picked up next run.
	if limited.N != 0 || after.Size() < before.Size() ||
		(after.Size() == before.Size() && !after.ModTime().Equal(before.ModTime())) {
		return stagedBlob{}, fmt.Errorf("session %s changed while reading; retry backup", entry.Path)
	}
	info, err := tmp.Stat()
	if err != nil {
		return stagedBlob{}, fmt.Errorf("stat staged %s: %w", entry.Path, err)
	}
	if err := tmp.Close(); err != nil {
		return stagedBlob{}, fmt.Errorf("close staged %s: %w", entry.Path, err)
	}
	entry.SHA256 = fmt.Sprintf("%x", h.Sum(nil))
	entry.BlobSize = info.Size()
	keep = true
	return stagedBlob{entry, tmp.Name()}, nil
}

func uploadBlob(ctx context.Context, backend Backend, staged stagedBlob) (FileEntry, int64, error) {
	entry := staged.entry
	key := "blobs/" + entry.SHA256
	info, err := backend.Stat(ctx, key)
	if err == nil {
		if info.Size <= 0 {
			return entry, 0, fmt.Errorf("existing blob %s is empty; verify destination", key)
		}
		entry.BlobSize = info.Size // Existing blob may use a different encoding.
		return entry, 0, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return entry, 0, fmt.Errorf("stat %s: %w", key, err)
	}
	f, err := os.Open(staged.name)
	if err != nil {
		return entry, 0, fmt.Errorf("open staged blob: %w", err)
	}
	defer f.Close()
	if err := putChecked(ctx, backend, key, f, entry.BlobSize); err != nil {
		return entry, 0, err
	}
	return entry, entry.BlobSize, nil
}

// Run creates and publishes a complete incremental snapshot. Failed uploads
// never publish a manifest. Encoded staging files are removed on every exit.
func Run(ctx context.Context, o Options) (*Manifest, error) {
	o, err := normalize(ctx, o)
	if err != nil {
		return nil, err
	}
	metadata, err := loadMetadata(ctx, o)
	if err != nil {
		return nil, err
	}
	p, err := buildPlan(ctx, o)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(o.SessionsDir)
	if err != nil {
		return nil, fmt.Errorf("open sessions root: %w", err)
	}
	defer root.Close()
	changed := append(append([]FileEntry{}, p.New...), p.Modified...)
	hashProgress := phaseProgress(o, "hash", len(changed))
	staged, err := parallelMap(ctx, o.Concurrency, changed, func(ctx context.Context, f FileEntry) (stagedBlob, error) {
		s, err := stageFile(ctx, root, f, o.Recipients)
		hashProgress(f.Path, f.Size, err)
		return s, err
	})
	defer func() {
		for _, s := range staged {
			if s.name != "" {
				os.Remove(s.name)
			}
		}
	}()
	if err != nil {
		return nil, err
	}
	unique := make([]stagedBlob, 0, len(staged))
	seen := make(map[string]bool)
	for _, s := range staged {
		if !seen[s.entry.SHA256] {
			unique = append(unique, s)
			seen[s.entry.SHA256] = true
		}
	}
	uploadProgress := phaseProgress(o, "upload", len(unique))
	uploaded, err := parallelMap(ctx, o.Concurrency, unique, func(ctx context.Context, s stagedBlob) (FileEntry, error) {
		f, transferred, err := uploadBlob(ctx, o.Backend, s)
		uploadProgress("blobs/"+s.entry.SHA256, transferred, err)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	sizes := make(map[string]int64, len(uploaded))
	for _, f := range uploaded {
		sizes[f.SHA256] = f.BlobSize
	}
	files := append([]FileEntry{}, p.Unchanged...)
	for _, s := range staged {
		s.entry.BlobSize = sizes[s.entry.SHA256]
		files = append(files, s.entry)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("resolve hostname: %w", err)
	}
	sessionsDir, err := filepath.Abs(o.SessionsDir)
	if err != nil {
		return nil, fmt.Errorf("resolve sessions directory: %w", err)
	}
	m := &Manifest{Version: 1, Created: time.Now().UTC(), Host: host, SessionsDir: sessionsDir,
		Encoding: encoding(o.Recipients), Files: files, Totals: totalFiles(files)}
	m.Key = ManifestKey(m.Created)
	if err := validateManifest(m); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := putJSON(ctx, o.Backend, "pilore-backup.json", metadata); err != nil {
		return nil, err
	}
	if err := putJSON(ctx, o.Backend, m.Key, m); err != nil {
		return m, fmt.Errorf("publish manifest %s (it may already exist): %w", m.Key, err)
	}
	if err := putLatest(ctx, o.Backend, m.Key); err != nil {
		// The snapshot is complete even if publication of its pointer failed.
		// Do not delete it: a backend may have persisted latest before erroring.
		return m, fmt.Errorf("snapshot stored at %s but latest update failed: %w", m.Key, err)
	}
	phaseProgress(o, "manifest", 1)(m.Key, m.Totals.Bytes, nil)
	if _, err := Prune(ctx, o); err != nil {
		return m, fmt.Errorf("snapshot %s saved but retention failed: %w", m.Key, err)
	}
	return m, nil
}

// parallelMap retains results even on failure so callers can clean up resources.
func parallelMap[T, R any](ctx context.Context, concurrency int, items []T, fn func(context.Context, T) (R, error)) ([]R, error) {
	results := make([]R, len(items))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int)
	errs := make(chan error, 1)
	var wg sync.WaitGroup
	for range min(concurrency, len(items)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				result, err := fn(ctx, items[i])
				results[i] = result
				if err != nil {
					select {
					case errs <- err:
					default:
					}
					cancel()
					return
				}
			}
		}()
	}
feed:
	for i := range items {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errs:
		return results, err
	default:
		return results, ctx.Err()
	}
}
