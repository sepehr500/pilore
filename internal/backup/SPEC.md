# internal/backup — specification

Back up the pi sessions directory (`~/.pi/agent/sessions/**/*.jsonl` — typically
hundreds to thousands of files, append-only while live, immutable afterwards) to
a storage backend, with verification, restore, retention, optional compression
and encryption. This is the design the package was built from; `doc.go` is the
authoritative description of current behaviour where they differ.

## Non-negotiables

- Pure Go, no CGO. Single binary. Everything context-aware and cancellable.
- The backup is **content-addressed**: a blob is stored once under its SHA-256 of the
  *plaintext* file; a manifest is a list of (path → hash, size, mtime). Restoring any
  manifest reproduces that snapshot exactly.
- Incremental: a run only hashes files whose (size, mtime) changed since the last
  manifest, and only uploads blobs not already present.
- Never trust "uploaded" — after each upload, `Stat` the key and compare size.
- Restore is atomic per file (write temp in target dir, fsync, rename) and never
  overwrites a differing local file unless told to.
- Small, functional style; errors wrapped with context; no globals; no init().

## Package layout

```
internal/backup/
  backend.go      Backend interface + ParseDestination(string) (Backend, error)
  dir.go          Backend for a local directory (also covers rclone/NAS/Dropbox mounts)
  s3.go           Backend for s3://bucket/prefix (aws-sdk-go-v2; honours AWS_* env,
                  profiles, and a custom endpoint for R2/MinIO via PILORE_S3_ENDPOINT)
  manifest.go     Manifest type, JSON (de)serialisation, naming, latest pointer
  codec.go        blob encoding pipeline: zstd (klauspost/compress) → optional age
  engine.go       Plan / Run / Verify / Restore / Prune
  backup_test.go  tests against the dir backend and a fake in-memory backend
```

## Backend interface

```go
type Backend interface {
    // Put stores r under key. size is a hint (-1 unknown). Overwrites.
    Put(ctx context.Context, key string, r io.Reader, size int64) error
    Get(ctx context.Context, key string) (io.ReadCloser, error)   // ErrNotFound
    Stat(ctx context.Context, key string) (Info, error)           // ErrNotFound
    List(ctx context.Context, prefix string) ([]Info, error)      // recursive
    Delete(ctx context.Context, key string) error                 // idempotent
    String() string                                               // display form
}
type Info struct { Key string; Size int64; ModTime time.Time }
var ErrNotFound = errors.New("backup: not found")
```

`ParseDestination("s3://bucket/prefix")` → S3; anything else → Dir (path with `~`
expanded, created if missing).

## Remote layout

```
<dest>/
  blobs/<sha256-hex>            encoded payload (see codec)
  manifests/<RFC3339-UTC>.json  e.g. manifests/2026-09-11T19-42-07Z.json
  manifests/latest              text file containing the newest manifest key
  pilore-backup.json              {"version":1,"encoding":"zstd"|"zstd+age","created":...}
```

Manifest JSON:

```json
{
  "version": 1,
  "created": "2026-09-11T19:42:07Z",
  "host": "…", "sessions_dir": "/home/u/.pi/agent/sessions",
  "encoding": "zstd+age",
  "files": [
    {"path": "--home-u-proj--/2026-…jsonl", "size": 12345, "mtime_ms": 1778…,
     "sha256": "…", "blob_size": 2345}
  ],
  "totals": {"files": 250, "bytes": 400000000, "blob_bytes": 90000000}
}
```

`path` is relative to the sessions dir with forward slashes.

## Codec

- Encode: `zstd` (level default) then, if recipients configured, `age` encrypt
  (`filippo.io/age`, X25519 recipients; also accept `age1…` public keys and an
  identity file path for decryption). Decode is the reverse.
- The blob key is the SHA-256 of the **plaintext**, so dedup works regardless of
  encoding, and verification can decode + rehash a sample.
- Header detection: `age` output starts with `age-encryption.org/v1`; zstd frames
  start with magic `28 B5 2F FD`. `Decode` sniffs and applies the right pipeline so a
  destination can contain a mix (e.g. encryption enabled later).

## Engine API

```go
type Options struct {
    SessionsDir string
    Backend     Backend
    Recipients  []age.Recipient   // nil → no encryption
    Identities  []age.Identity    // for restore/verify of encrypted blobs
    KeepDaily, KeepMonthly int    // retention; 0 = keep all
    Concurrency int               // uploads/downloads in flight (default 4)
    Progress    func(Event)       // optional
}

type Event struct { Phase string; Done, Total int; Bytes int64; Key string; Err error }
// Phases: "scan", "hash", "upload", "manifest", "verify", "prune", "download", "restore"

type Plan struct {
    Manifest     *Manifest   // the previous manifest (nil on first run)
    New, Modified, Unchanged []FileEntry
    Removed      []FileEntry // present remotely, gone locally (kept in history, noted)
    UploadBytes  int64       // plaintext bytes to upload
    Prune        []string    // manifest keys retention would delete
}

func Status(ctx, Options) (*Plan, error)             // scan + diff, no writes; drives the UI
func Run(ctx, Options) (*Manifest, error)            // full incremental backup
func Verify(ctx, Options, manifestKey string, sample int) (VerifyReport, error)
func Restore(ctx, Options, manifestKey string, target string, overwrite bool) (RestoreReport, error)
func Prune(ctx, Options) (PruneReport, error)        // apply retention, delete unreferenced blobs
func ListManifests(ctx, Backend) ([]Manifest, error) // newest first, totals only (no files) is fine
```

Run steps: scan local → load latest manifest → diff by (path, size, mtime) → hash
changed files (parallel) → upload missing blobs (parallel, Stat-verify each) → write
manifest → update `latest` → prune per retention → return manifest.
If the run is interrupted, no manifest is written; already-uploaded blobs simply
make the next run cheaper.

Retention: keep the newest manifest of each of the last `KeepDaily` calendar days and
the newest of each of the last `KeepMonthly` calendar months; always keep the newest
overall. Blobs referenced by no kept manifest are deleted.

Verify: for every file in the manifest `Stat` the blob and compare `blob_size`;
additionally download + decode + rehash `sample` random blobs (or all when
sample ≤ 0).

Restore: download each blob (parallel), decode, verify sha256, write atomically to
`target/<path>`. If a local file exists and its hash differs → conflict; skip unless
`overwrite`. Report conflicts, written, skipped-identical.

## CLI (add to cmd/pilore/main.go — keep the existing commands untouched)

```
pilore backup                 run an incremental backup to the configured destination
pilore backup status          show plan (changed since last backup, bytes, prune)
pilore backup list            list manifests
pilore backup verify [key]    verify latest (or given) manifest
pilore backup restore [key] [--to dir] [--overwrite]
pilore backup prune
flags on all: --dest <path|s3://…>  (overrides config)
```

Config already has `[backup] destination, age_recipients, age_identity, keep_daily,
keep_monthly` in `internal/config`. If `age_identity` doesn't exist and recipients
are empty, encryption is off. Add a helper `pilore backup keygen` that writes a new age
identity to the configured identity path (0600) and prints the recipient.

## Tests (must pass with `go test ./internal/backup/`)

- Round trip: create temp sessions dir with a few files → Run → mutate one file, add
  one, delete one → Run again → second manifest has 1 modified + 1 new, uploaded only
  those blobs; deleted file absent from manifest.
- Dedup: two identical files → one blob.
- Codec: zstd only and zstd+age round trip; Decode sniffs both.
- Verify detects a corrupted/missing blob.
- Restore into an empty dir reproduces bytes + mtimes; restore over a differing file
  reports a conflict and leaves it untouched; with overwrite replaces it.
- Prune: fabricate manifests with old `created` dates, check retention keeps the
  right ones and deletes orphaned blobs.
- Interrupted Run (cancel ctx mid-upload) writes no manifest.
- The S3 backend is exercised only if `PILORE_TEST_S3=s3://…` is set (skip otherwise).

## Deliverable

Working package + CLI subcommands + tests, `go vet` clean, `gofmt`ed. Report the
public API you ended up with and anything in this spec you had to deviate from.
