package backup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// RestoreReport accounts for successful writes, identical files, and conflicts.
// Conflicts are not operation errors and are never overwritten without consent.
type RestoreReport struct {
	Written          int
	SkippedIdentical int
	Conflicts        []string
	Bytes            int64
}

type restoreResult struct {
	path   string
	status string
	bytes  int64
}

func localStatus(ctx context.Context, root *os.Root, entry FileEntry) (string, error) {
	info, err := root.Lstat(filepath.FromSlash(entry.Path))
	if errors.Is(err, os.ErrNotExist) {
		return "absent", nil
	}
	if err != nil {
		return "", fmt.Errorf("stat restore target %s: %w", entry.Path, err)
	}
	if !info.Mode().IsRegular() || info.Size() != entry.Size {
		return "conflict", nil
	}
	f, err := root.Open(filepath.FromSlash(entry.Path))
	if err != nil {
		return "", fmt.Errorf("read restore target %s: %w", entry.Path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx, f}); err != nil {
		return "", fmt.Errorf("hash restore target %s: %w", entry.Path, err)
	}
	if fmt.Sprintf("%x", h.Sum(nil)) == entry.SHA256 {
		return "identical", nil
	}
	return "conflict", nil
}

func entryMtime(entry FileEntry) time.Time {
	if entry.MtimeNS != 0 {
		return time.Unix(0, entry.MtimeNS)
	}
	return time.UnixMilli(entry.MtimeMS)
}

func restoreFile(ctx context.Context, o Options, root *os.Root, entry FileEntry, overwrite bool, download func(string, int64, error)) (restoreResult, error) {
	result := restoreResult{path: entry.Path}
	status, err := localStatus(ctx, root, entry)
	if err != nil {
		return result, err
	}
	if status == "identical" || (status == "conflict" && !overwrite) {
		result.status = status
		return result, nil
	}
	name := filepath.FromSlash(entry.Path)
	parent := filepath.Dir(name)
	if err := root.MkdirAll(parent, 0700); err != nil {
		return result, fmt.Errorf("create restore directory %s: %w", parent, err)
	}
	// Open the parent as a root so a parent rename cannot move the temp and
	// destination into different directories between create and publication.
	dir, err := root.OpenRoot(parent)
	if err != nil {
		return result, fmt.Errorf("open restore directory %s: %w", parent, err)
	}
	defer dir.Close()
	tmpName := ".pilore-restore-" + rand.Text()
	tmp, err := dir.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, fmt.Errorf("create restore temporary file: %w", err)
	}
	defer func() {
		tmp.Close()
		dir.Remove(tmpName)
	}()
	if err := decodeChecked(ctx, o.Backend, entry, o.Identities, tmp); err != nil {
		download("blobs/"+entry.SHA256, 0, err)
		return result, err
	}
	download("blobs/"+entry.SHA256, entry.BlobSize, nil)
	mtime := entryMtime(entry)
	if err := dir.Chtimes(tmpName, mtime, mtime); err != nil {
		return result, fmt.Errorf("set restore mtime %s: %w", entry.Path, err)
	}
	if err := tmp.Sync(); err != nil {
		return result, fmt.Errorf("sync restored %s: %w", entry.Path, err)
	}
	if err := tmp.Close(); err != nil {
		return result, fmt.Errorf("close restored %s: %w", entry.Path, err)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	base := filepath.Base(name)
	if overwrite {
		if err := dir.Rename(tmpName, base); err != nil {
			return result, fmt.Errorf("replace restored %s: %w", entry.Path, err)
		}
	} else {
		// Link provides portable atomic no-clobber publication. A check followed
		// by Rename would overwrite a local file created during the download.
		if err := dir.Link(tmpName, base); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return result, fmt.Errorf("publish restored %s: %w", entry.Path, err)
			}
			localEntry := entry
			localEntry.Path = base
			status, err := localStatus(ctx, dir, localEntry)
			if err != nil {
				return result, err
			}
			if status != "identical" {
				status = "conflict"
			}
			result.status = status
			return result, nil
		}
	}
	result.status, result.bytes = "written", entry.Size
	return result, nil
}

// Restore reproduces a manifest beneath target with atomic per-file writes and
// exact timestamps. Paths are validated before writing; os.Root confines all
// filesystem operations, including those involving pre-existing symlinks.
func Restore(ctx context.Context, o Options, manifestKey string, target string, overwrite bool) (RestoreReport, error) {
	var report RestoreReport
	o, err := normalize(ctx, o)
	if err != nil {
		return report, err
	}
	if target == "" {
		return report, fmt.Errorf("restore target directory is required")
	}
	m, err := selectedManifest(ctx, o.Backend, manifestKey)
	if err != nil {
		return report, err
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		return report, fmt.Errorf("create restore target: %w", err)
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return report, fmt.Errorf("open restore target: %w", err)
	}
	defer root.Close()
	download := phaseProgress(o, "download", len(m.Files))
	progress := phaseProgress(o, "restore", len(m.Files))
	results, err := parallelMap(ctx, o.Concurrency, m.Files, func(ctx context.Context, f FileEntry) (restoreResult, error) {
		r, err := restoreFile(ctx, o, root, f, overwrite, download)
		progress(f.Path, r.bytes, err)
		return r, err
	})
	for _, r := range results {
		switch r.status {
		case "written":
			report.Written++
			report.Bytes += r.bytes
		case "identical":
			report.SkippedIdentical++
		case "conflict":
			report.Conflicts = append(report.Conflicts, r.path)
		}
	}
	return report, err
}
