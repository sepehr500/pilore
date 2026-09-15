package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// Backend is the storage interface used by the backup engine. Keys are
// slash-separated paths relative to the backend root.
type Backend interface {
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Stat(ctx context.Context, key string) (Info, error)
	List(ctx context.Context, prefix string) ([]Info, error)
	Delete(ctx context.Context, key string) error
	String() string
}

// Info describes one object in a Backend.
type Info struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// ErrNotFound is returned by Get and Stat when a key does not exist.
var ErrNotFound = errors.New("backup: not found")

// ParseDestination constructs a backend using a background context.
func ParseDestination(destination string) (Backend, error) {
	return ParseDestinationContext(context.Background(), destination)
}

// ParseDestinationContext constructs an S3 backend for s3:// destinations and
// a local directory backend for all other destinations.
func ParseDestinationContext(ctx context.Context, destination string) (Backend, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("parse backup destination: %w", err)
	}
	if len(destination) >= len("s3://") && destination[:len("s3://")] == "s3://" {
		return parseS3Destination(ctx, destination)
	}
	return NewDir(destination)
}

// backendReader makes reads observe cancellation even when the underlying
// reader itself has no context-aware API.
type backendReader struct {
	ctx context.Context
	r   io.Reader
}

func (r backendReader) Read(p []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.r.Read(p)
	}
}

// backendReadSeeker preserves seekability for request signing and retries.
type backendReadSeeker struct {
	ctx context.Context
	r   io.ReadSeeker
}

func (r backendReadSeeker) Read(p []byte) (int, error) {
	return (backendReader{ctx: r.ctx, r: r.r}).Read(p)
}

func (r backendReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Seek(offset, whence)
}
