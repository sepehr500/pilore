package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDirBackendRoundTrip(t *testing.T) {
	t.Parallel()
	backend, err := NewDir(filepath.Join(t.TempDir(), "missing", "backup"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := backend.Put(ctx, "blobs/one", strings.NewReader("first"), 5); err != nil {
		t.Fatal(err)
	}
	if err := backend.Put(ctx, "manifests/a.json", strings.NewReader("manifest"), -1); err != nil {
		t.Fatal(err)
	}

	got, err := backend.Get(ctx, "blobs/one")
	if err != nil {
		t.Fatal(err)
	}
	contents, readErr := io.ReadAll(got)
	closeErr := got.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read error %v, close error %v", readErr, closeErr)
	}
	if string(contents) != "first" {
		t.Fatalf("Get = %q, want first", contents)
	}
	stat, err := backend.Stat(ctx, "blobs/one")
	if err != nil {
		t.Fatal(err)
	}
	if stat.Key != "blobs/one" || stat.Size != 5 || stat.ModTime.IsZero() {
		t.Fatalf("unexpected stat: %+v", stat)
	}

	listed, err := backend.List(ctx, "blobs/")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Key != "blobs/one" {
		t.Fatalf("List = %+v", listed)
	}
	if err := backend.Delete(ctx, "blobs/one"); err != nil {
		t.Fatal(err)
	}
	if err := backend.Delete(ctx, "blobs/one"); err != nil {
		t.Fatalf("idempotent Delete: %v", err)
	}
	if _, err := backend.Stat(ctx, "blobs/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat missing error = %v", err)
	}
	if _, err := backend.Get(ctx, "blobs/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing error = %v", err)
	}
}

func TestDirRejectsUnsafeKeys(t *testing.T) {
	t.Parallel()
	backend, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	unsafe := []string{"", ".", "..", "../escape", "a/../../escape", "/absolute", "C:/windows", "a:b", "a//b", "a/./b", `a\b`, "a/"}
	for _, key := range unsafe {
		if err := backend.Put(context.Background(), key, strings.NewReader("x"), 1); err == nil {
			t.Errorf("Put accepted unsafe key %q", key)
		}
	}
	for _, prefix := range []string{"..", "../", "../escape", "a/../../", "/absolute", "C:/windows", "a:b", `a\b`} {
		if _, err := backend.List(context.Background(), prefix); err == nil {
			t.Errorf("List accepted unsafe prefix %q", prefix)
		}
	}
}

func TestDirDoesNotFollowEscapingSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	backend, err := NewDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Put(context.Background(), "escape/object", strings.NewReader("bad"), 3); err == nil {
		t.Fatal("Put followed symlink outside backend root")
	}
	if _, err := os.Stat(filepath.Join(outside, "object")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outside object exists or unexpected error: %v", err)
	}
}

func TestDirPutIsAtomicOnCancellation(t *testing.T) {
	t.Parallel()
	backend, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := backend.Put(ctx, "object", strings.NewReader("old"), 3); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := backend.Put(canceled, "object", strings.NewReader("new"), 3); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put error = %v, want context.Canceled", err)
	}
	got, err := os.ReadFile(filepath.Join(backend.String(), "object"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old" {
		t.Fatalf("existing object changed to %q", got)
	}
	matches, err := filepath.Glob(filepath.Join(backend.String(), ".object.pilore-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary files leaked: %v", matches)
	}
}

func TestParseDestinationCancellationDoesNotCreateDir(t *testing.T) {
	t.Parallel()
	destination := filepath.Join(t.TempDir(), "must-not-exist")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ParseDestinationContext(ctx, destination); !errors.Is(err, context.Canceled) {
		t.Fatalf("ParseDestinationContext error = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled parse created destination or returned unexpected error: %v", err)
	}
	if _, err := NewS3(ctx, "bucket", "prefix"); !errors.Is(err, context.Canceled) {
		t.Fatalf("NewS3 error = %v, want context.Canceled", err)
	}
}

func TestParseDestinationDirExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	backend, err := ParseDestination("~/backups/new")
	if err != nil {
		t.Fatal(err)
	}
	dir, ok := backend.(*Dir)
	if !ok {
		t.Fatalf("backend type = %T", backend)
	}
	want := filepath.Join(home, "backups", "new")
	if dir.String() != want {
		t.Fatalf("String = %q, want %q", dir.String(), want)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Fatalf("destination not created: info=%v error=%v", info, err)
	}
}

func TestBackendReadObservesCancellation(t *testing.T) {
	t.Parallel()
	backend, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Put(context.Background(), "object", bytes.NewReader(make([]byte, 1024)), 1024); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	reader, err := backend.Get(ctx, "object")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	cancel()
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Read error = %v, want context.Canceled", err)
	}
}

type fakeS3Store struct {
	mu          sync.Mutex
	objects     map[string][]byte
	putAttempts map[string]int
}

func (s *fakeS3Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("list-type") == "2" {
		s.serveList(w, r)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		s.putAttempts[key]++
		if strings.HasSuffix(key, "/retry") && s.putAttempts[key] == 1 {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `<Error><Code>InternalError</Code><Message>retry me</Message></Error>`)
			return
		}
		contents, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.objects[key] = contents
		w.Header().Set("ETag", `"fake"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		contents, ok := s.objects[key]
		if !ok {
			s.notFound(w)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(contents)))
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(contents)
	case http.MethodHead:
		contents, ok := s.objects[key]
		if !ok {
			s.notFound(w)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(contents)))
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("ETag", `"fake"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
	}
}

func (s *fakeS3Store) serveList(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	s.mu.Lock()
	defer s.mu.Unlock()
	var contents strings.Builder
	count := 0
	for key, value := range s.objects {
		if strings.HasPrefix(key, prefix) {
			count++
			fmt.Fprintf(&contents, "<Contents><Key>%s</Key><LastModified>2026-01-02T03:04:05Z</LastModified><ETag>&quot;fake&quot;</ETag><Size>%d</Size><StorageClass>STANDARD</StorageClass></Contents>", key, len(value))
		}
	}
	w.Header().Set("Content-Type", "application/xml")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>bucket</Name><Prefix>%s</Prefix><KeyCount>%d</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>%s</ListBucketResult>`, prefix, count, contents.String())
}

func (s *fakeS3Store) notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
}

func TestS3BackendAgainstHTTPServer(t *testing.T) {
	store := &fakeS3Store{objects: make(map[string][]byte), putAttempts: make(map[string]int)}
	server := httptest.NewServer(store)
	defer server.Close()
	t.Setenv("PILORE_S3_ENDPOINT", server.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "fake-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fake-secret-key")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	backend, err := NewS3(ctx, "bucket", "root")
	if err != nil {
		t.Fatal(err)
	}
	// strings.Reader exercises the seek-preserving path. The plain Reader
	// exercises spooling and must survive the server's first 500 response.
	if err := backend.Put(ctx, "objects/seekable", strings.NewReader("seekable"), 8); err != nil {
		t.Fatal(err)
	}
	nonSeekable := io.LimitReader(strings.NewReader("retryable"), 9)
	if err := backend.Put(ctx, "objects/retry", nonSeekable, 9); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	attempts := store.putAttempts["root/objects/retry"]
	store.mu.Unlock()
	if attempts < 2 {
		t.Fatalf("PUT attempts = %d, want a retry", attempts)
	}

	stat, err := backend.Stat(ctx, "objects/retry")
	if err != nil || stat.Size != 9 {
		t.Fatalf("Stat = %+v, %v", stat, err)
	}
	reader, err := backend.Get(ctx, "objects/retry")
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || string(got) != "retryable" {
		t.Fatalf("Get = %q, read=%v close=%v", got, readErr, closeErr)
	}
	infos, err := backend.List(ctx, "objects/")
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(infos))
	for _, info := range infos {
		keys = append(keys, info.Key)
	}
	slices.Sort(keys)
	if want := []string{"objects/retry", "objects/seekable"}; !slices.Equal(keys, want) {
		t.Fatalf("List keys = %v, want %v", keys, want)
	}
	if err := backend.Delete(ctx, "objects/retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Get(ctx, "objects/retry"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get deleted error = %v, want ErrNotFound", err)
	}
	if _, err := backend.Stat(ctx, "objects/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat missing error = %v, want ErrNotFound", err)
	}
}

func TestS3ListPaginationFailsClosed(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "fake-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fake-secret-key")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	t.Run("two pages", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml")
			if r.URL.Query().Get("continuation-token") == "page-2" {
				writeS3ListPage(w, false, "", "root/objects/b")
				return
			}
			writeS3ListPage(w, true, "page-2", "root/objects/a")
		}))
		defer server.Close()
		t.Setenv("PILORE_S3_ENDPOINT", server.URL)
		backend, err := NewS3(context.Background(), "bucket", "root")
		if err != nil {
			t.Fatal(err)
		}
		infos, err := backend.List(context.Background(), "objects/")
		if err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(infos))
		for _, info := range infos {
			keys = append(keys, info.Key)
		}
		if want := []string{"objects/a", "objects/b"}; !slices.Equal(keys, want) {
			t.Fatalf("List keys = %v, want %v", keys, want)
		}
	})

	for _, malformed := range []struct {
		name string
		next func(*http.Request) string
	}{
		{name: "missing token", next: func(*http.Request) string { return "" }},
		{name: "empty token", next: func(*http.Request) string { return "\x00" }},
		{name: "repeated token", next: func(*http.Request) string { return "same-token" }},
	} {
		t.Run(malformed.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				writeS3ListPage(w, true, malformed.next(r), "root/objects/partial")
			}))
			defer server.Close()
			t.Setenv("PILORE_S3_ENDPOINT", server.URL)
			backend, err := NewS3(context.Background(), "bucket", "root")
			if err != nil {
				t.Fatal(err)
			}
			infos, err := backend.List(context.Background(), "objects/")
			if err == nil {
				t.Fatalf("List returned partial success: %+v", infos)
			}
			if infos != nil {
				t.Fatalf("List returned partial infos on error: %+v", infos)
			}
		})
	}
}

func writeS3ListPage(w io.Writer, truncated bool, nextToken, key string) {
	next := ""
	if nextToken == "\x00" {
		next = "<NextContinuationToken></NextContinuationToken>"
	} else if nextToken != "" {
		next = "<NextContinuationToken>" + nextToken + "</NextContinuationToken>"
	}
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>bucket</Name><KeyCount>1</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>%t</IsTruncated>%s<Contents><Key>%s</Key><LastModified>2026-01-02T03:04:05Z</LastModified><ETag>&quot;fake&quot;</ETag><Size>1</Size><StorageClass>STANDARD</StorageClass></Contents></ListBucketResult>`, truncated, next, key)
}

func TestS3BackendIntegration(t *testing.T) {
	destination := os.Getenv("PILORE_TEST_S3")
	if destination == "" {
		t.Skip("PILORE_TEST_S3 is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	destination = strings.TrimRight(destination, "/") + "/pilore-backend-test-" + time.Now().UTC().Format("20060102T150405.000000000")
	backend, err := ParseDestinationContext(ctx, destination)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"objects/a", "objects/nested/b"}
	defer func() {
		for _, key := range keys {
			_ = backend.Delete(context.Background(), key)
		}
	}()
	if err := backend.Put(ctx, keys[0], strings.NewReader("known"), 5); err != nil {
		t.Fatal(err)
	}
	if err := backend.Put(ctx, keys[1], strings.NewReader("unknown"), -1); err != nil {
		t.Fatal(err)
	}
	infos, err := backend.List(ctx, "objects/")
	if err != nil {
		t.Fatal(err)
	}
	gotKeys := make([]string, 0, len(infos))
	for _, info := range infos {
		gotKeys = append(gotKeys, info.Key)
	}
	slices.Sort(gotKeys)
	if !slices.Equal(gotKeys, keys) {
		t.Fatalf("listed keys = %v, want %v", gotKeys, keys)
	}
	reader, err := backend.Get(ctx, keys[1])
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || string(got) != "unknown" {
		t.Fatalf("Get = %q, %v", got, err)
	}
}
