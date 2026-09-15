# Security

pilore reads your pi session logs — which can contain source code, secrets you
pasted, and anything an agent printed — and stores derived data locally.

## What is stored where

| Path | Contents | Permissions |
|---|---|---|
| `~/.local/share/pilore/index.db` | Full-text index of every turn (chat text capped at 8k chars, tool output at 600) | dir created `0700` |
| `~/.local/share/pilore/user.db` | Your stars, tags and notes | dir created `0700` |
| `~/.config/pilore/backup.agekey` | age private key, if you ran `keygen` | `0600` |

The index is a cache: delete it and it is rebuilt from the JSONL files.

pilore creates its data directory `0700` but does not change the mode of a
directory that already exists, and the SQLite files themselves follow your
umask. On Windows no ACL is applied. If your home directory is traversable by
other users, check `~/.local/share/pilore` yourself.

## Backups

- Blobs (session contents) are zstd-compressed and, if `age_recipients` is set, encrypted.
- **Manifests are plain JSON.** They contain your hostname, the absolute sessions
  directory, and every session's relative path, size, mtime and SHA-256. Pi encodes
  each project's working directory into the session directory name, so a manifest
  reveals which projects you work on even when the contents are encrypted.
- Treat the destination as private. A bucket with public read exposes project names.
- Backups are content-addressed. Enabling encryption later does **not** re-encrypt
  blobs already uploaded in plaintext, and unchanged files keep referencing them
  indefinitely — `prune` only removes blobs no retained snapshot references. To
  move to encrypted storage, use a fresh destination.

## Tests

Two tests can read your real sessions and log their contents. They are opt-in and
skipped unless `PILORE_TEST_REAL=1` is set. Never paste `-v` output from those
tests into a public issue.

## Reporting

Use GitHub's private vulnerability reporting on this repository. Please do not
open a public issue for anything that could expose another user's sessions.
