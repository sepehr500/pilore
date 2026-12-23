<p align="center">
  <img src="assets/logo-512.png" width="160" alt="pilore — a slice of pie seen through a monocle">
</p>

# pilore

A terminal UI for the sessions your [pi](https://github.com/badlogic/pi-mono) coding agent (or [oh-my-pi](https://github.com/can1357/oh-my-pi)) leaves behind: browse them by how much they mattered, search every turn, open one in pi, and back the whole corpus up.

<p align="center">
  <img src="assets/demo.gif" width="900" alt="pilore: browsing sessions ranked by importance, typing a query to drill down with matched turns highlighted, then grouping by project and revealing one-shots">
</p>

## Why

After a few months with an agent you have a thousand sessions and no memory of which ones mattered. Keyword search alone doesn't help: the word you remember appears in forty tool dumps. pilore ranks by **behaviour** — how often you came back, how long you stayed, how many times the context filled up — and treats keyword search as a filter on top of that. Throwaway one-question sessions are hidden by default.

Every row carries a log-time sparkline (`4mo │ 5wk │ 7d`, right edge = today) so "the thing I was hammering on two weeks ago" is visible at a glance.

## Install

```sh
go install github.com/sepehr500/pilore/cmd/pilore@latest
```

Or grab a binary from [Releases](https://github.com/sepehr500/pilore/releases). Pure Go, no CGO; Linux, macOS, Windows.

First launch indexes your sessions (on the order of 10s per GB on a laptop SSD); subsequent launches open in under a second and refresh changed files in the background.

## Use

`pilore` opens with the cursor in the search box. Type to filter; `↑↓` move; `↵` opens the session in pi in its original directory.

| Key | | Key | |
|---|---|---|---|
| `↵` | open in pi | `esc` | clear query · again: command mode |
| `⇥` `⇧↑↓` | step through matching turns | `/` `i` | back to the search box |
| `space` `^P` | preview pane (auto-hidden under 112 cols) | `s` `^S` | sort: importance · recent · visits · turns · span · trend · cost (· relevance when searching) |
| `g` `^G` | group by project (`→←` fold) | `J` `^T` | journal: weeks first (`[ ]` jump) |
| `^N` | show one-shots | `*` `^K` | star |
| `^R` | re-index | `?` `F1` | legend + full key reference |

Single-letter keys work in command mode (after `esc`); the `ctrl` forms work while typing.

**Views**

- **Activity** — the default. Every non-trivial session, importance-sorted, sparkline + metrics, preview on the right. Throwaway one-shots (1 visit, ≤3 turns, ≤12 messages) are hidden in browse mode until `^N`.
- **Drill-down** — type a query. Matches span all turns, session titles, project paths, touched files, and commands with Porter stemming and camelCase/snake_case splitting, and never hide matching one-shots. Supports inline filters (`p:proj`, `f:file`, `in:title|user|chat|pi|tool`, `after:7d`, `before:2026-11`, `"exact phrase"`, `-exclude`). Rows show `terms` and `hits Y/P/T` (You / Pi / Tool output). Title, project, and user hits rank highest; tool-output-only hits rank lowest, with importance breaking ties.

  <img src="assets/screenshot-search.png" width="900" alt="pilore drill-down: search results with term coverage and per-role hit counts, matched turns highlighted in the preview">
- **Grouped** (`g`) — projects as headers with summed sparklines; selecting a header shows a project dashboard (cost by model family — split evenly when a session used several — files touched across sessions, commands run most).
- **Journal** (`J`) — weeks as the primary axis. A session appears under every week it was active with a Mon–Sun spark.

**CLI**

```sh
pilore index              # refresh the index, print stats
pilore top -n 20          # most important sessions
pilore search <query>     # ranked search (-n, -p, -f, --since, --in, --user, --sort, --json, --no-refresh)
```

## Backup

```sh
pilore backup keygen                       # optional: create an age key
pilore backup --dest s3://bucket/prefix    # or a directory; also configurable
pilore backup status | list | verify | restore --to DIR | prune
```

Content-addressed and incremental: unchanged files upload nothing, identical content is stored once, and live sessions are captured at the size seen during scanning (pi only appends). Blobs are zstd-compressed and optionally age-encrypted; every upload is checked for presence and size (`verify` re-hashes); restores are atomic and never clobber differing local files without `--overwrite`. Retention keeps daily and monthly snapshots.

**Manifests are not encrypted** — they list file names, which encode your project directories. See [SECURITY.md](SECURITY.md).

## oh-my-pi

Works out of the box. omp is a pi fork with the same JSONL format; pilore reads its title slot and `title_change` entries, indexes `~/.omp/agent/sessions` alongside pi's tree when it exists, and `↵` resumes with `omp --resume`. The preview pane shows which tool a session came from. Multiple sources are configurable — see `[[sources]]` in the example config.

## Configure

`~/.config/pilore/config.toml` — see [`config.example.toml`](config.example.toml). Everything is optional: sessions dir, pi binary, ranking weights, the one-shot threshold, animations, backup destination and retention.

## How it works

- **Source of truth is pi's JSONL.** The SQLite/FTS5 index at `~/.local/share/pilore/index.db` is a disposable cache, rebuilt on schema change or corruption. Refresh is incremental by (mtime, size); parsing is parallel; there are no migrations.
- **Importance** = `3·ln(1+visits) + ln(1+turns) + 1.5·compactions + ln(1+span_days) (+4 if starred)`, times a recency factor `0.4 + e^(−age_days/30)` that decays to a floor rather than zero. A *visit* is a run of your messages with no gap over 2h. All weights are configurable and applied at render time — changing them never reindexes.
- **Stars** live in a separate sidecar DB so index rebuilds can't lose them (tags and notes have a schema there but no UI yet).
- Related: [pirecall](https://github.com/spences10/pirecall) syncs pi sessions to SQLite for analytics from the shell; pilore is the interactive complement.

## Screens

<img src="assets/screenshot-browse.png" width="900" alt="pilore browse view: importance-sorted sessions with sparklines, a preview pane showing why the selected session ranks, its visit timeline, and recent exchanges">

## Develop

```sh
make build test vet      # go 1.25+
make screenshots         # re-render README screenshots from the synthetic corpus (needs `freeze`)
make demo                # re-render the README gif: scripted frames of the real model -> freeze -> ffmpeg
PILORE_TEST_REAL=1 go test ./internal/tui/ -run RealIndex -v   # render against your own index (logs real titles)
```

MIT. Logo: a slice of pie through a monocle, generated with Riverflow 2.5. Screenshots and the demo gif are rendered from an invented corpus (`internal/tui/screenshot_test.go`, `demo_test.go`), not real sessions.
