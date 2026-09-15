// Package backup stores content-addressed snapshots of pi JSONL sessions.
//
// Run stages changed files as compressed (optionally age-encrypted) temporary
// files, hashes their plaintext, uploads missing hashes, and checks every upload
// with Stat before publishing a manifest and its latest pointer. Staging keeps
// memory bounded and uses the system temporary directory. Appending live files
// are captured through the size observed during scanning; their next append is
// picked up by the next run. Concurrent in-place edits are unsupported.
//
// A destination must have a single writer: callers must not overlap Run/Prune
// against the same destination. Pruning must not overlap restoration of a
// snapshot being expired. Backends do not supply distributed locking or
// multi-object transactions. An interruption during upload publishes no
// manifest. A failure after manifest publication can leave a complete snapshot
// without an updated latest pointer; Run returns the manifest alongside that
// error. Retention failures likewise return the already-committed manifest.
//
// Encryption settings apply to newly uploaded blobs. Existing plaintext or
// differently encrypted blobs are reused by hash, so enabling encryption does
// not retroactively encrypt history. Keep all identities needed by retained
// encrypted blobs. Decode detects each blob's own encoding independently.
//
// Encryption covers blob contents only. Manifests are stored as plain JSON
// and contain the hostname, the absolute sessions directory, and every
// session's relative path, size, mtime and content hash. Pi encodes each
// project's working directory into its session directory name, so manifests
// reveal which projects exist even when their contents are encrypted. Treat
// the destination as private; do not rely on age to hide metadata.
//
// Retention uses UTC calendar windows. A zero daily or monthly count disables
// that tier; both zero retains every manifest. The newest manifest is always
// retained. Prune also collects blobs with no remaining manifest references.
//
// Restore never removes unrelated local files. It reports differing files as
// conflicts unless overwrite is set. Writes are staged inside the target
// directory, verified, fsynced, and atomically published; no-overwrite mode uses
// a hard link for atomic no-clobber semantics, while overwrite mode uses rename.
// The restore filesystem must support hard links for no-overwrite publication.
package backup
