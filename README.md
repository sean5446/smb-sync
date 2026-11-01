# smb-sync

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

```
go build -o syncctl ./cmd/syncctl
```

Go 1.27+. No cgo, no Node, no GUI toolkit. Builds for Linux, Windows, and macOS.

## Use

Everything below has an equivalent in the UI, and the UI has nothing the CLI
cannot do. They read the same config and the same database, so you can start a
comparison in one and resolve it in the other.

```
syncctl connections add --name nas --host 192.168.1.10 --user youruser
syncctl shares list --connection nas
syncctl mappings add --name video --local /mnt/m/Video --connection nas --share Video
syncctl scan --mapping 1
syncctl diff --mapping 1
syncctl doctor
```

Scanning costs one round trip per directory, so scope to the folder you care
about rather than scanning a whole share:

```
syncctl diff --mapping 1 --path "Movies/Action"
```

On the reference server a whole 19,434-directory share takes 30s; a 324-directory
folder inside it takes 0.7s.

### Baselines

Without a baseline, a file on only one side is ambiguous: it could be an
addition, or a deletion from the other side. The app refuses to guess and treats
it as an addition. Once both sides are aligned, record that:

```
syncctl baseline adopt --mapping 1
```

Only paths identical on both sides are adopted; anything differing stays visible
as a conflict. After that, deletions are detected and reported directionally.
Propagating them is opt-in per mapping (`--propagate-deletes`), and deletions
are never permanent.

```
syncctl plan --mapping 1
syncctl conflicts set --mapping 1 --path "Movies/a.mkv" --resolution prefer_local
```

### Syncing

`sync` is a dry run unless you pass `--apply`, and `--apply` prompts before
touching anything unless you also pass `--yes`.

```
syncctl sync --mapping 1 --path "Movies/Action"
```

```
syncctl sync --mapping 1 --apply
```

Narrow it to particular files with `--only` (repeatable) or `--only-from`, which
reads one path per line and takes `-` for stdin:

```
syncctl sync --mapping 1 --apply --only "Movies/a.mkv" --only "Movies/b.mkv"
```

A selection is checked against the plan that is actually about to run. If a path
no longer needs anything, or the plan now proposes something different from what
you were shown, it is skipped and reported rather than acted on.

Nothing is ever unlinked. A replaced file's previous content and any deleted
file go to `.sync-trash/<job-id>/` on the side they came from, and stay there
until you remove them.

```
syncctl journal --mapping 1
syncctl undo --id 42
```

If a run is interrupted, the next one reconciles it automatically; `syncctl
recover --mapping 1` does it on demand. A path recovery cannot settle safely is
quarantined and reported rather than guessed at.

Optional: `--verify` re-reads and hashes every file after copying, and
`--renames` detects moved files instead of re-copying them (always asking first).

A resolution applies only while both sides stay as they were when you decided.
Any change re-opens the conflict, so last week's answer can never silently
overwrite this week's edit.

Local-to-local works too, for comparing a USB disk against an internal drive:

```
syncctl mappings add --local /mnt/m --remote-local /mnt/d
```

Passwords are never accepted as command-line arguments. Use `SMB_PASS`,
`--password-stdin`, or the interactive prompt. The UI asks in the page and keeps
the answer in memory for as long as the server runs. Nothing writes a password
to the config file, and the OS keyring is still to come.

### The UI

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

```
go test ./...
```

Unit tests need no network: the scanner is written against an interface, so the
same code path that walks an SMB share is exercised against an in-memory tree.

Live tests against a real server run only when a `.env` exists at the repo root
with `smb_share`, `smb_user`, and `smb_pass`. That file is test-only
configuration, is gitignored, and is never read by the application at runtime.

```
go test ./test/integration/ -v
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
