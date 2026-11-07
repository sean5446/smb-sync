# smb-sync

[![CI](https://github.com/sean5446/smb-sync/actions/workflows/ci.yml/badge.svg)](https://github.com/sean5446/smb-sync/actions/workflows/ci.yml)

Compare and two-way sync local drives with SMB shares, without mounting them.

Built because Meld and Unison both hang when scanning network drives: they work
through a mounted share (GVFS, KIO, CIFS), so every filesystem call is a blocking
syscall with no timeout the application controls, and they stat every file
individually. This talks SMB directly through library handles, takes metadata
from directory listings, and puts a deadline and a watchdog on every call.

Scanning a 1.2 TiB share with 2,514 files takes about 2.4 seconds, and Ctrl-C
unwinds in single-digit milliseconds.

See [PLAN.md](PLAN.md) for the full design. **Status: Phase 4 complete** — core,
scanning, baseline-aware comparison, plans, a transfer engine that copies and
deletes, and a browser UI over the same API the CLI uses.

Copying has been verified end to end between two local drives, through both the
CLI and the UI. Writing to an SMB server has not yet been exercised against a
live share, so treat the first real SMB sync as a test: dry-run it first, and
start with a small folder.

## Build

```bash
go build -o syncctl ./cmd/syncctl
```

Go 1.27+. No cgo, no Node, no GUI toolkit. Builds for Linux, Windows, and macOS.

Examples below say `./syncctl`, which is what you have straight after a build.
Drop the `./` once it is on your PATH:

```bash
sudo install -m 0755 syncctl /usr/local/bin/syncctl
```

### Prebuilt binaries

Every push to `main` builds five targets and attaches them to the run, under
**Actions → CI → the run → Artifacts**:

| Target | Artifact |
|---|---|
| Linux x86-64 | `syncctl-linux-amd64` |
| Linux ARM64 | `syncctl-linux-arm64` |
| Windows x86-64 | `syncctl-windows-amd64.exe` |
| macOS Apple Silicon | `syncctl-darwin-arm64` |
| macOS Intel | `syncctl-darwin-amd64` |

They are pure-Go, statically linked, and cross-compiled from one Linux runner,
so there is no toolchain to install and nothing to match against your libc.
Mark it executable after downloading:

```bash
chmod +x syncctl-linux-amd64
```

#### A caveat on the macOS builds

They build and run, but macOS is a **deferred target** (Phase 8 in
[PLAN.md](PLAN.md)) and the binaries are best-effort rather than supported, for
two reasons.

The first is cosmetic: they are unsigned and un-notarized, so anything
downloaded through a browser is quarantined and refuses to launch. Strip the
attribute, having satisfied yourself where the file came from:

```bash
xattr -d com.apple.quarantine syncctl-darwin-arm64
```

The second is not cosmetic. The safe-replace sequence depends on a rename that
refuses to overwrite an existing file. Linux has `RENAME_NOREPLACE` and Windows
has `MoveFileEx` without the replace flag; macOS has `renamex_np`, but it is not
exposed by `golang.org/x/sys/unix`, so the darwin build falls back to
check-then-rename. The per-mapping lock means another `syncctl` cannot exploit
that window, so the only exposure is a *different* application writing into the
destination path in the instant between the check and the rename. Narrow, but
real, and it is why macOS is not called supported yet.

Building from source on a Mac has exactly the same gap — it is a property of the
code, not of how the binary was produced.

## Try it in a minute, without a server

Local-to-local is a first-class mapping, so the whole tool can be exercised on
two ordinary folders. Nothing here touches a network.

```bash
mkdir -p demo/master/Movies demo/backup/Movies
printf 'same on both' > demo/master/Movies/holiday.mkv
printf 'same on both' > demo/backup/Movies/holiday.mkv
printf 'only on master' > demo/master/Movies/wedding.mkv
cd demo
```

Create a mapping between them. `--config` and `--db` keep this experiment out of
your real configuration; leave them off to use the per-user defaults.

```bash
../syncctl --config cfg.json --db state.db \
  mappings add --name demo --local ./master --remote-local ./backup
```

Compare. Nothing is written:

```bash
../syncctl --config cfg.json --db state.db diff --mapping 1
```

```
STATUS     LOCAL                   REMOTE  PATH
new local  14 B  2026-11-07 06:51  -       Movies/wedding.mkv

1 difference: 1 new local (2 same)

No baseline yet: one-sided files are treated as additions and
deletions cannot be detected. If both sides are already aligned, run
  syncctl baseline adopt --mapping N
```

See what a sync would do. `sync` is a dry run unless you pass `--apply`:

```bash
../syncctl --config cfg.json --db state.db sync --mapping 1
```

```
Dry run: nothing was changed. This is what would happen.
1 file to copy, 0 files to delete, 0 directories to create, 14 B, in 0s
```

Do it. `--apply` prompts first unless you add `--yes`:

```bash
../syncctl --config cfg.json --db state.db sync --mapping 1 --apply
```

Then look at what happened, and open the same state in the browser:

```bash
../syncctl --config cfg.json --db state.db journal --mapping 1
```

```bash
../syncctl --config cfg.json --db state.db ui
```

Delete `demo/` when you are done; nothing outside it was touched.

## Connecting to a share

Replace the host and user with your own — `192.168.1.10` and `youruser` are
placeholders, not defaults.

```bash
./syncctl connections add --name nas --host 192.168.1.10 --user youruser
```

The password is asked for interactively. For scripts, set `SMB_PASS` or pipe it
with `--password-stdin`; it is never accepted as a command-line argument, where
it would land in shell history and the process table.

```bash
./syncctl shares list --connection nas
```

```bash
./syncctl mappings add --name video --local /mnt/m/Video --connection nas --share Video
```

```bash
./syncctl doctor
```

`doctor` reports the platform, the config and database in use, and whether each
mapping's endpoints are reachable — the first thing to run when something is
behaving oddly.

Local-to-local needs no connection at all, which is how you compare a USB disk
against an internal drive:

```bash
./syncctl mappings add --name usb --local /mnt/m --remote-local /mnt/d
```

## Comparing

```bash
./syncctl diff --mapping 1
```

Scanning costs one round trip per directory, so scope to the folder you care
about rather than walking a whole share:

```bash
./syncctl diff --mapping 1 --path "Movies/Action"
```

On the reference server a whole 19,434-directory share takes 30s; a
324-directory folder inside it takes 0.7s. `--path` works on `scan`, `diff`,
`plan` and `sync`.

Add `--check` to make `diff` exit 3 when anything differs, for scripts.

### Baselines

Without a baseline, a file on only one side is ambiguous: it could be an
addition, or a deletion from the other side. The app refuses to guess and treats
it as an addition. Once both sides are aligned, record that:

```bash
./syncctl baseline adopt --mapping 1
```

It explains itself and asks before recording; add `--yes` in a script. Only
paths identical on both sides are adopted, and the rest is reported:

```
Adopted 2 paths as in sync.
1 path exists on both sides but differs; not adopted, so it stays visible as a conflict.
1 path exists on only one side; not adopted, so it remains an addition to copy.
```

After that, deletions are detected and reported directionally. Propagating them
is opt-in per mapping (`--propagate-deletes` when you create it), and deletions
are never permanent.

```bash
./syncctl plan --mapping 1
```

A plan shows what it refused to decide rather than quietly leaving it out:

```
2 paths need a decision and are not in the plan:
  Movies/party.mkv  (differs on both sides, and was never recorded as in sync,
                     so there is nothing to say which side changed)
```

Decide one:

```bash
./syncctl conflicts set --mapping 1 --path "Movies/party.mkv" --resolution prefer_local
```

A resolution applies only while both sides stay as they were when you decided.
Any change re-opens the conflict, so last week's answer can never silently
overwrite this week's edit.

## Syncing

`sync` is a dry run unless you pass `--apply`, and `--apply` prompts before
touching anything unless you also pass `--yes`.

```bash
./syncctl sync --mapping 1 --path "Movies/Action"
```

```bash
./syncctl sync --mapping 1 --apply
```

Narrow it to particular files with `--only` (repeatable), or `--only-from`,
which reads one path per line and takes `-` for stdin:

```bash
./syncctl sync --mapping 1 --apply --only "Movies/a.mkv" --only "Movies/b.mkv"
```

A selection is checked against the plan that is actually about to run. If a path
no longer needs anything, or the plan now proposes something different from what
you were shown, it is skipped and reported rather than acted on.

Two options worth knowing: `--verify` re-reads and hashes every file after
copying, and `--renames` detects moved files instead of re-copying them, always
asking first.

### Undo and recovery

Nothing is ever unlinked. A replaced file's previous content and any deleted
file go to `.sync-trash/<job-id>/` on the side they came from, and stay there
until you remove them.

```bash
./syncctl journal --mapping 1
```

```bash
./syncctl undo --id 42
```

If a run is interrupted, the next one reconciles it automatically; `recover`
does it on demand. A path recovery cannot settle safely is quarantined and
reported rather than guessed at.

```bash
./syncctl recover --mapping 1
```

### Output formats

Every command takes `--output json` or `--output ndjson`. NDJSON streams
progress events as they happen, which is what to parse from a script:

```bash
./syncctl --output ndjson sync --mapping 1 --apply --yes
```

## The UI

```
syncctl ui
```

This starts a loopback HTTP server, prints a URL containing a one-time token,
and opens it. It is the same binary and the same code paths as the CLI: no
Node, no bundler, no WebView2 redistributable on Windows, no GTK or portal on
Linux.

The browser is the only UI dependency, and nothing is loaded from the internet.

Anything on your machine can reach a loopback port, so the token is what makes
the session yours. It is handed over once in the URL and then moves into a
strict same-site cookie, which is why the address bar goes clean after the page
loads. Don't paste the startup URL anywhere.

The server refuses to bind to anything but loopback, rejects requests whose
`Host` is not a loopback name (which is what a DNS rebinding attack supplies),
and rejects cross-origin requests outright.

The page is built around one question — what is different, and what do you want
done about it. **Compare** is the only prominent button; everything else lives
behind `⋯`. The comparison is the page, every row has a checkbox, and the bar at
the bottom says exactly what is about to happen before you commit to it.

Long operations run as jobs with a live progress stream. Closing the tab or
reloading the page does not restart or orphan a job: the page looks up the
mapping's running job and reattaches, resuming the event stream from where it
stopped. One job at a time per mapping; a second attempt is told which job to
watch instead.

Applying a sync asks for approval *while the job holds the mapping lock*, with
the plan it is about to run on screen. That is deliberate — approving a plan
built by an earlier request would mean approving something that may no longer
be what runs.

Output is `--output human` (default), `json`, or `ndjson`.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | operation or network error |
| 2 | usage or configuration error |
| 3 | `diff --check` found differences |
| 4 | cancelled |
| 5 | authentication failure |

## Tests

```bash
go test ./...
```

Nothing there needs a network. The scanner is written against an interface, so
the same code path that walks an SMB share is exercised against an in-memory
tree, and the whole HTTP surface is tested over two local folders.

CI runs this with the race detector, which is worth doing locally before a
change to the job manager, the event stream or the scanner:

```bash
go test -race ./...
```

Live tests against a real server run only when a `.env` exists at the repo root
with `smb_share`, `smb_user`, and `smb_pass`. That file is test-only
configuration, is gitignored, and is never read by the application at runtime.
Without it those tests skip, which is why CI stays hermetic.

```bash
go test ./test/integration/ -v
```

The share-scanning benchmarks hammer a real server for several minutes, so they
are behind an environment variable rather than running as part of the suite:

```bash
BENCH=1 go test ./test/integration/ -run Benchmark -v
```

## Design notes

- **Never mount.** No GVFS, KIO, CIFS, or desktop session on any code path.
- **Never stat per file during a scan.** Metadata comes from the listing, which
  over SMB also supplies the server's file id and reparse tag for free.
- **Every network call carries a deadline**, with per-phase watchdogs: a copy
  that moves no bytes for 30s is broken, while a directory listing that takes
  two minutes may be perfectly healthy.
- **A stalled operation becomes a named error**, never a spinner.
- Paths have a display form (exact bytes, written to disk) and a match key
  (folded and NFC-normalized, what the classifier joins on).
- Mappings are bound to a volume id, not a path string, so a USB disk that comes
  back as `F:` instead of `E:` keeps its baseline instead of diffing a stranger's
  disk.
- Without a baseline, a one-sided file is an addition and never a deletion.
- A destination file's content is never destroyed until a complete, verified
  replacement exists beside it. Every step is journalled before the next, so a
  crash at any point leaves a state recovery can reason about.
- Free space is checked before the destination is touched, and an unknown
  answer is a refusal rather than an assumption.
- Renames never replace an existing file, on any platform, because the backup
  step depends on that.
- A subset is applied by carrying the selection *into* the run, not by posting
  a plan back. Each picked path travels with the action the user was shown, so
  a file that changed in between is refused and reported instead of being acted
  on under a decision that no longer applies.
- The UI adds no sync logic. Every endpoint is one call into the same
  application service the CLI calls, which is what stops the two from drifting
  into disagreeing about the state of a mapping.
- Scans are never cached. Measurement showed a full scan costs directories÷220
  seconds, and people open this app expecting something changed, so serving
  them a fast stale answer is the wrong trade. The database holds only what
  must survive for correctness: baseline, resolutions, plans, journal.
