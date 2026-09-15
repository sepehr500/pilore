package backup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Dir stores backup objects below a directory on the local filesystem. It
// opens an os.Root for each operation so a long-lived Dir does not retain file
// descriptors.
type Dir struct {
	path string
}

// NewDir expands a leading ~, creates path when necessary, and returns a local
// directory backend.
func NewDir(name string) (*Dir, error) {
	expanded, err := expandHome(name)
	if err != nil {
		return nil, fmt.Errorf("backup directory %q: %w", name, err)
	}
	if expanded == "" {
		return nil, errors.New("backup directory: empty path")
	}
	absolute, err := filepath.Abs(expanded)
	if err != nil {
		return nil, fmt.Errorf("backup directory %q: make absolute: %w", expanded, err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("backup directory %q: create: %w", absolute, err)
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, fmt.Errorf("backup directory %q: open: %w", absolute, err)
	}
	if err := root.Close(); err != nil {
		return nil, fmt.Errorf("backup directory %q: close: %w", absolute, err)
	}
	return &Dir{path: absolute}, nil
}

func expandHome(name string) (string, error) {
	if name != "~" && !strings.HasPrefix(name, "~/") && !strings.HasPrefix(name, `~\`) {
		if strings.HasPrefix(name, "~") {
			return "", errors.New("~user paths are not supported")
		}
		return name, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home: %w", err)
	}
	if name == "~" {
		return home, nil
	}
	return filepath.Join(home, name[2:]), nil
}

func (d *Dir) String() string { return d.path }

func (d *Dir) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := validateKey(key); err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return fmt.Errorf("put %q: open backend: %w", key, err)
	}
	defer root.Close()

	parent := path.Dir(key)
	if parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return fmt.Errorf("put %q: create parent: %w", key, err)
		}
	}
	tmpName, f, err := createRootTemp(root, parent, path.Base(key))
	if err != nil {
		return fmt.Errorf("put %q: create temporary file: %w", key, err)
	}
	keep := false
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if !keep {
			_ = root.Remove(tmpName)
		}
	}()

	if _, err := io.Copy(f, backendReader{ctx: ctx, r: r}); err != nil {
		return fmt.Errorf("put %q: write temporary file: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("put %q: sync temporary file: %w", key, err)
	}
	if err := f.Close(); err != nil {
		f = nil
		return fmt.Errorf("put %q: close temporary file: %w", key, err)
	}
	f = nil
	if err := root.Rename(tmpName, key); err != nil {
		return fmt.Errorf("put %q: install: %w", key, err)
	}
	keep = true
	return nil
}

func createRootTemp(root *os.Root, parent, base string) (string, *os.File, error) {
	for range 100 {
		var token [12]byte
		if _, err := rand.Read(token[:]); err != nil {
			return "", nil, err
		}
		name := fmt.Sprintf(".%s.pilore-%x", base, token)
		if parent != "." {
			name = path.Join(parent, name)
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return name, f, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, errors.New("too many temporary-file collisions")
}

type dirReadCloser struct {
	ctx  context.Context
	file *os.File
	root *os.Root
}

func (r *dirReadCloser) Read(p []byte) (int, error) {
	return (backendReader{ctx: r.ctx, r: r.file}).Read(p)
}

func (r *dirReadCloser) Close() error {
	return errors.Join(r.file.Close(), r.root.Close())
}

func (d *Dir) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateKey(key); err != nil {
		return nil, fmt.Errorf("get %q: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("get %q: %w", key, err)
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return nil, fmt.Errorf("get %q: open backend: %w", key, err)
	}
	f, err := root.Open(key)
	if err != nil {
		_ = root.Close()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("get %q: %w", key, ErrNotFound)
		}
		return nil, fmt.Errorf("get %q: %w", key, err)
	}
	return &dirReadCloser{ctx: ctx, file: f, root: root}, nil
}

func (d *Dir) Stat(ctx context.Context, key string) (Info, error) {
	if err := validateKey(key); err != nil {
		return Info{}, fmt.Errorf("stat %q: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return Info{}, fmt.Errorf("stat %q: %w", key, err)
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return Info{}, fmt.Errorf("stat %q: open backend: %w", key, err)
	}
	defer root.Close()
	info, err := root.Stat(key)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Info{}, fmt.Errorf("stat %q: %w", key, ErrNotFound)
		}
		return Info{}, fmt.Errorf("stat %q: %w", key, err)
	}
	if !info.Mode().IsRegular() {
		return Info{}, fmt.Errorf("stat %q: not a regular file", key)
	}
	return Info{Key: key, Size: info.Size(), ModTime: info.ModTime()}, nil
}

func (d *Dir) List(ctx context.Context, prefix string) ([]Info, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, fmt.Errorf("list %q: %w", prefix, err)
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return nil, fmt.Errorf("list %q: open backend: %w", prefix, err)
	}
	defer root.Close()

	infos := make([]Info, 0)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || name == "." || !strings.HasPrefix(name, prefix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		infos = append(infos, Info{Key: name, Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list %q: %w", prefix, err)
	}
	return infos, nil
}

func (d *Dir) Delete(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return fmt.Errorf("delete %q: open backend: %w", key, err)
	}
	defer root.Close()
	if err := root.Remove(key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	return nil
}

func validateKey(key string) error {
	if key == "" {
		return errors.New("empty key")
	}
	if strings.ContainsRune(key, '\x00') || strings.ContainsAny(key, `\:`) {
		return errors.New("key must be a portable slash path")
	}
	if strings.HasPrefix(key, "/") || path.IsAbs(key) {
		return errors.New("absolute key")
	}
	if path.Clean(key) != key || key == "." || containsParentSegment(key) {
		return errors.New("non-canonical or traversing key")
	}
	return nil
}

func validatePrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if strings.ContainsRune(prefix, '\x00') || strings.ContainsAny(prefix, `\:`) {
		return errors.New("prefix must be a portable slash path")
	}
	if strings.HasPrefix(prefix, "/") || path.IsAbs(prefix) {
		return errors.New("absolute prefix")
	}
	trimmed := strings.TrimSuffix(prefix, "/")
	if trimmed == "" || path.Clean(trimmed) != trimmed || trimmed == "." || containsParentSegment(trimmed) {
		return errors.New("non-canonical or traversing prefix")
	}
	return nil
}

func containsParentSegment(name string) bool {
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}
