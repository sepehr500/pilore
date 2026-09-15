package backup

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"
)

// FileEntry describes a plaintext session and its content-addressed blob.
// MtimeNS supplements the required millisecond timestamp so rapid same-size
// edits are detected and restores preserve the original timestamp precision.
type FileEntry struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	MtimeMS  int64  `json:"mtime_ms"`
	MtimeNS  int64  `json:"mtime_ns,omitempty"`
	SHA256   string `json:"sha256"`
	BlobSize int64  `json:"blob_size"`
}

// Totals summarizes the logical snapshot (duplicate content is counted per file).
type Totals struct {
	Files     int   `json:"files"`
	Bytes     int64 `json:"bytes"`
	BlobBytes int64 `json:"blob_bytes"`
}

// Manifest is a complete snapshot. Key is populated when loading or publishing
// and is not serialized into the manifest itself.
type Manifest struct {
	Key         string      `json:"-"`
	Version     int         `json:"version"`
	Created     time.Time   `json:"created"`
	Host        string      `json:"host"`
	SessionsDir string      `json:"sessions_dir"`
	Encoding    string      `json:"encoding"`
	Files       []FileEntry `json:"files"`
	Totals      Totals      `json:"totals"`
}

// ManifestKey uses UTC and nanosecond precision to avoid same-second collisions.
func ManifestKey(created time.Time) string {
	return "manifests/" + created.UTC().Format("2006-01-02T15-04-05.000000000Z") + ".json"
}

func validManifestKey(key string) bool {
	return strings.HasPrefix(key, "manifests/") && strings.HasSuffix(key, ".json") &&
		path.Dir(key) == "manifests" && validRelativePath(key)
}

func validRelativePath(p string) bool {
	return p != "" && p != "." && !strings.ContainsAny(p, "\\\x00:") &&
		!strings.HasPrefix(p, "/") && p != ".." && !strings.HasPrefix(p, "../") && path.Clean(p) == p
}

func validateManifest(m *Manifest) error {
	if m.Version != 1 || m.Created.IsZero() {
		return fmt.Errorf("invalid manifest version or creation time")
	}
	if m.Encoding != "zstd" && m.Encoding != "zstd+age" {
		return fmt.Errorf("unsupported manifest encoding %q", m.Encoding)
	}
	seen := make(map[string]bool, len(m.Files))
	blobSizes := make(map[string]int64, len(m.Files))
	plainSizes := make(map[string]int64, len(m.Files))
	for _, f := range m.Files {
		if !validRelativePath(f.Path) || seen[f.Path] {
			return fmt.Errorf("invalid or duplicate manifest path %q", f.Path)
		}
		seen[f.Path] = true
		hash, err := hex.DecodeString(f.SHA256)
		if err != nil || len(hash) != 32 || strings.ToLower(f.SHA256) != f.SHA256 || f.Size < 0 || f.BlobSize <= 0 {
			return fmt.Errorf("invalid manifest entry %q", f.Path)
		}
		if size, ok := blobSizes[f.SHA256]; ok && size != f.BlobSize {
			return fmt.Errorf("inconsistent blob size for %q", f.Path)
		}
		if size, ok := plainSizes[f.SHA256]; ok && size != f.Size {
			return fmt.Errorf("inconsistent plaintext size for %q", f.Path)
		}
		blobSizes[f.SHA256] = f.BlobSize
		plainSizes[f.SHA256] = f.Size
	}
	if m.Totals != totalFiles(m.Files) {
		return fmt.Errorf("manifest totals do not match files")
	}
	return nil
}

func totalFiles(files []FileEntry) Totals {
	t := Totals{Files: len(files)}
	for _, f := range files {
		t.Bytes += f.Size
		t.BlobBytes += f.BlobSize
	}
	return t
}

func readObject(ctx context.Context, backend Backend, key string, limit int64) ([]byte, error) {
	r, err := backend.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(contextReader{ctx, r}, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("object %s exceeds %d byte limit", key, limit)
	}
	return b, nil
}

func readManifest(ctx context.Context, backend Backend, key string) (*Manifest, error) {
	if !validManifestKey(key) {
		return nil, fmt.Errorf("invalid manifest key %q", key)
	}
	b, err := readObject(ctx, backend, key, 64<<20)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", key, err)
	}
	if err := validateManifest(&m); err != nil {
		return nil, fmt.Errorf("validate manifest %s: %w", key, err)
	}
	m.Key = key
	return &m, nil
}

func selectedManifest(ctx context.Context, backend Backend, key string) (*Manifest, error) {
	if key != "" && key != "latest" && key != "manifests/latest" {
		return readManifest(ctx, backend, key)
	}
	b, err := readObject(ctx, backend, "manifests/latest", 4096)
	if err == nil {
		key := strings.TrimSpace(string(b))
		m, err := readManifest(ctx, backend, key)
		if errors.Is(err, ErrNotFound) {
			// A dangling pointer is damage, not an empty destination. In
			// particular, Status/Run must not silently discard backup history.
			return nil, fmt.Errorf("latest references missing manifest %q; repair destination: %v", key, err)
		}
		return m, err
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	// Recover a published manifest if a prior run lost its latest-pointer update.
	ms, err := allManifests(ctx, backend)
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, fmt.Errorf("no backup manifests: %w", ErrNotFound)
	}
	return &ms[0], nil
}

func allManifests(ctx context.Context, backend Backend) ([]Manifest, error) {
	if backend == nil {
		return nil, fmt.Errorf("backup backend is required")
	}
	infos, err := backend.List(ctx, "manifests/")
	if err != nil {
		return nil, fmt.Errorf("list manifests: %w", err)
	}
	ms := make([]Manifest, 0, len(infos))
	for _, info := range infos {
		if !validManifestKey(info.Key) {
			continue
		}
		m, err := readManifest(ctx, backend, info.Key)
		if err != nil {
			return nil, err
		}
		ms = append(ms, *m)
	}
	sort.Slice(ms, func(i, j int) bool {
		if ms[i].Created.Equal(ms[j].Created) {
			return ms[i].Key > ms[j].Key
		}
		return ms[i].Created.After(ms[j].Created)
	})
	return ms, nil
}

// ListManifests returns snapshots newest first, without the file lists.
func ListManifests(ctx context.Context, backend Backend) ([]Manifest, error) {
	ms, err := allManifests(ctx, backend)
	for i := range ms {
		ms[i].Files = nil
	}
	return ms, err
}

func putChecked(ctx context.Context, backend Backend, key string, r io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := backend.Put(ctx, key, r, size); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	info, err := backend.Stat(ctx, key)
	if err != nil {
		return fmt.Errorf("stat uploaded %s: %w", key, err)
	}
	if info.Size != size {
		return fmt.Errorf("uploaded %s: size %d, expected %d", key, info.Size, size)
	}
	return ctx.Err()
}

func putJSON(ctx context.Context, backend Backend, key string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", key, err)
	}
	return putChecked(ctx, backend, key, bytes.NewReader(b), int64(len(b)))
}

func putLatest(ctx context.Context, backend Backend, key string) error {
	b := []byte(key + "\n")
	return putChecked(ctx, backend, "manifests/latest", bytes.NewReader(b), int64(len(b)))
}

type repositoryMetadata struct {
	Version  int       `json:"version"`
	Encoding string    `json:"encoding"`
	Created  time.Time `json:"created"`
}

func loadMetadata(ctx context.Context, o Options) (repositoryMetadata, error) {
	m := repositoryMetadata{Version: 1, Encoding: encoding(o.Recipients), Created: time.Now().UTC()}
	b, err := readObject(ctx, o.Backend, "pilore-backup.json", 4096)
	if errors.Is(err, ErrNotFound) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("parse backup metadata: %w", err)
	}
	if m.Version != 1 || m.Created.IsZero() || (m.Encoding != "zstd" && m.Encoding != "zstd+age") {
		return m, fmt.Errorf("unsupported backup metadata")
	}
	m.Encoding = encoding(o.Recipients)
	return m, nil
}
