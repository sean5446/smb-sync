# SMB Sync App Plan

Status: draft, core/CLI-first  
Revision: 9  
Last updated: 2026-11-01

## Goal

Build a cross-platform tool that compares and two-way syncs local drives (USB,
internal) with SMB shares, and local drives with each other. The comparison should feel like Meld's folder view: a tree/table
of differences, metadata for both sides, and per-file sync actions.

The architecture must keep the sync engine independent of any UI. A CLI and the
initial browser UI are peers over the same core API. A future UI (Wails, Tauri,
TUI, or another desktop toolkit) should be replaceable without rewriting
scanning, diffing, state, or transfer logic.

Primary targets, in order:

1. Windows 10/11
2. KDE Plasma on Linux; other Linux desktops should work
3. macOS, after Windows/Linux are solid

Scanning, SMB I/O, and file transfers must never block the UI thread. The core
and CLI must remain fully usable when the GUI, native file picker, or desktop
portal is unavailable. The app must remain responsive when SMB is slow or
offline.

## Prior art: the existing `smb_sync.py`

A working Python script (pysmb, ~250 lines) already does part of this job, and
its shape is a requirement input, not just history.

What it gets right and this project must keep:

- Connect timeouts from the start (`connect(..., timeout=3)`).
- Shares enumerated directly, `IPC$` skipped.
- Bounded parallelism: two comparisons in a `ThreadPoolExecutor(max_workers=2)`.
- Dry-run as the default for anything destructive, with a typed confirmation.
- Credentials from `SMB_USER` / `SMB_PASS` / `SMB_IP` environment variables.

What it cannot do, which is the reason for this project:

- Comparison is a **set difference on path strings**. No size, no mtime, no hash,
  so a file modified on one side is invisible. Its own TODO says as much.
- No baseline, so one-sided files are ambiguous between added and deleted.
- Its other TODO, "ideally try to find if a file was moved rather than
  delete/copy", is exactly the rename detection specified above.
- Recursion is unbounded and synchronous, with no cancellation.
- Copy is a single `storeFile`/`retrieveFile` with no staging; a failed download
  does `os.remove` on the partial file, and a failed upload leaves a partial file
  on the server.

Two requirements fall out of it that this plan had missed, both now folded in:

1. **It syncs three drives, not two.** `/mnt/m` is the master, compared against
   both `/mnt/d` (USB) and the SMB host. The mapping model below therefore must
   not assume one side is always SMB.
2. **It has a `clean` operation** that deletes everything not matching an
   extension allowlist, which the author's own comment calls "super dangerous on
   the wrong folder". See the cleanup section.

Carry `SMB_USER` / `SMB_PASS` / `SMB_IP` forward as recognized environment
variables in `syncctl` so the existing habits keep working.

## Why Meld and Unison hang on network drives

Both tools were tried against this server and both froze. The causes are
design-level, and avoiding them is the reason this project exists:

- They operate on a **mounted** share (GVFS, KIO, or kernel CIFS). Every
  filesystem call becomes a blocking syscall with no timeout the application
  controls. When the mount stalls, the process sits in uninterruptible sleep and
  cancellation is impossible.
- They **stat every file individually**. On a 1.7 TB library that is hundreds of
  thousands of round trips, when SMB directory listings already carry the
  metadata.
- Their scan **runs on the UI thread** (Meld) or as a single blocking pass
  (Unison), so one slow directory freezes the whole program.
- They have **no watchdog**. A hung operation never surfaces as an error; it just
  never finishes.

Four rules follow, and they are binding on every phase of this plan:

1. Never mount. Talk SMB directly through library handles.
2. Never stat per file during a scan. Take metadata from `ReadDir`.
3. Every network call carries a `context.Context` with a deadline.
4. A stalled operation becomes a visible, cancellable error, never a freeze.

Each rule has a named test in the testing strategy. If one cannot be met, that
is a release blocker, not a known limitation.

## Technical decisions

| Area | Choice |
|---|---|
| Core language | Go 1.27+ |
| SMB client | `github.com/cloudsoda/go-smb2` (maintained fork; see below) |
| Database | SQLite via `modernc.org/sqlite` (pure Go, no cgo) |
| CLI | `syncctl`, a first-class adapter over the core |
| Initial UI shell | Local HTTP server + browser, no WebView dependency |
| Initial frontend | React + TypeScript + Vite |
| UI components | Tailwind CSS + shadcn/ui (Radix) + Lucide icons |
| Tree/table | TanStack Table + TanStack Virtual |
| UI state | Zustand |
| Forms/validation | React Hook Form + Zod |
| Notifications | Sonner |
| Credentials | OS keyring; CLI fallback via stdin/env; no plaintext by default |
| Concurrency helpers | `golang.org/x/sync` |
| Logging | `log/slog`, JSON to a rotating file plus stderr |

The frontend and the HTTP shell are not locked into the core. They are the first
UI adapter. The core, CLI, and database schema must remain usable without them.
A native-window shell (Wails or Tauri) may be added later as a thin wrapper
around the same server, but it must never become a dependency of the core.

Do not use rsync for v1. It cannot operate through SMB library handles, and the
direct SMB path avoids GVFS/KIO mounts and their freezes. rsync can be added
later as an optional backend for locally mounted POSIX paths.

## Architecture principles

1. **Core first.** Business logic lives in `internal/core` and the use-case
   packages. Core must not import HTTP, React, or CLI libraries.
2. **One API, many adapters.** The browser UI, `syncctl` CLI, and future UIs call
   the same application service layer.
3. **No UI-owned state.** Comparisons, plans, baselines, and transfers live in
   the backend and SQLite. The UI is a view over those results.
4. **Transport-neutral events.** Core emits progress/state events through an
   interface. The HTTP adapter forwards them to the browser as SSE; the CLI
   prints human text or NDJSON.
5. **Path logic is platform-aware, not platform-specific.** Windows/Linux path
   behavior is isolated behind interfaces with build tags where needed.
6. **No shelling out for core operations.** Do not require GVFS, KIO, rsync, or
   a mounted share. Optional adapters may use them later.
7. **CLI parity.** Every user-visible operation must have a CLI equivalent.
8. **Replaceable UI.** The frontend consumes DTOs and an event schema, not Go
   core types or shell-specific behavior.
9. **Never mount.** No code path requires a mounted share, GVFS, KIO, CIFS, or a
   desktop session. All remote I/O goes through SMB library handles that carry a
   cancellable context.
10. **Fail loud, never hang.** Every operation that touches disk or network has a
    deadline and a watchdog. The correct outcome of a stalled SMB server is a
    clear error the user can act on, not a spinner.

## Why this stack

`go-smb2` supports SMB 2.0.2 through 3.1.1, NTLMv2/Kerberos, encryption, DFS,
`io/fs`, and `context.Context`. `Share.ReadDir` returns metadata including
creation time, modification time, size, and attributes directly from the
directory listing. That avoids one network round trip per file, which is rule 2
above.

Use the `github.com/cloudsoda/go-smb2` fork, not `hirochachacha/go-smb2`.
Upstream has published no release in roughly three years and leaves issues
unanswered. The cloudsoda fork is the one rclone adopted in 2023, originally to
fix incorrect free-space reporting, and therefore carries by far the most
real-world mileage of any Go SMB client across Windows, Linux, and macOS. Pin an
exact version in `go.mod` and record the reason in a comment beside it.

The scan, diff, state, and transfer code is a normal Go library. `syncctl` uses
it directly, with no HTTP server and no desktop session.

The initial UI shell is a **local HTTP server** inside the same binary, serving
an embedded React bundle and a JSON + SSE API bound to loopback. This was chosen
over Wails v3 deliberately. WebView2 on Windows and GTK4/xdg-desktop-portal on
KDE are the same layers that make the existing tools unreliable, and Wails v3 is
newly stable. An HTTP shell has no WebView dependency, behaves identically on all
three platforms, survives a browser crash without losing a running job, works
over an SSH tunnel on a headless machine, and can be driven by Playwright in CI.
The costs are a browser tab instead of an app window and no native file picker;
the in-app SMB browser and typed paths cover the latter regardless.

Two library behaviors are load-bearing, and the transfer engine's shape depends
on them. Both must be re-verified against the pinned version before Phase 3
starts:

- **Free space.** VERIFIED. `Share.Statfs` returns `FileFsInfo`, and against the
  live server reports 2.1 TiB free of 3.7 TiB. The pre-transfer check is a real
  check on the remote side. The fork's original reason for existing was a bug in
  exactly this call, so it is covered by a live test.
- **Rename.** VERIFIED. The API has only `Rename(oldpath, newpath)` and no
  replace-if-exists variant. The rename-to-`.bak` sequence is therefore the only
  safe replacement path on the remote side, not a fallback, and there is no
  atomic replace to prefer over it.

Two further capabilities were found during Phase 1 and are now relied on:
`ListShares` returns the server's own share type flags, so admin and IPC shares
are filtered structurally rather than by matching names (which is what keeps a
real share called `!programs` visible); and `File.Readdir` populates file ids and
reparse tags from the listing.

Version risks:

- Pin the exact `cloudsoda/go-smb2` version. Re-check both behaviors above on
  every dependency bump; a silent change in either is a data-loss class bug.
- The fork could stall the way upstream did. Mitigation: every SMB call goes
  through `internal/smb`, which exposes our own narrow interface, so the library
  stays swappable and mockable. No `go-smb2` type appears outside that package.
- Keep the CLI on the stable core API so a UI problem never blocks basic syncing.

## Cross-platform support

| Platform | Priority | GUI | CLI | Notes |
|---|---|---|---|---|
| Windows 10/11 | Primary | Browser UI on loopback | `syncctl.exe` | UNC paths, long paths, reserved names, Credential Manager |
| Linux/KDE | Primary | Browser UI on loopback | `syncctl` | No portal, KIO, or GVFS dependency; in-app SMB browser and CLI always work |
| macOS | Later | Browser UI on loopback | `syncctl` | Keychain; signing/notarization needed only if a native shell is added |

Requirements:

- Core, CLI, and database code must not depend on Node or a GUI toolkit. Keep the
  CLI buildable without cgo on Windows/Linux; any macOS keyring bindings stay
  isolated in a platform adapter.
- Do not require a mounted share, GVFS, KIO, a native file picker, or a desktop
  session for syncing.
- Use build-tagged helpers for platform differences: path separators, drive
  identity, case sensitivity, reserved names, long paths, file attributes, and
  credential storage.
- Ship the CLI alongside the GUI. Users can complete the full workflow from a
  terminal if a picker or WebView is unavailable.
- CI matrix: Linux and Windows are blocking; macOS is added when Phase 8 starts.
- Prefer `os.UserConfigDir()`/`os.UserCacheDir()` for per-user config and cache
  locations, with `--config`/`--db` overrides for portable use.

## Current server inventory

`smb://192.168.1.10/` is an SMB host, not a directory. It is a server root that
contains shares.

Observed shares:

| Share | Type | Notes |
|---|---|---|
| `!programs` | Disk | Real share; do not filter because of `!` |
| `Documents` | Disk | |
| `Games` | Disk | |
| `Music` | Disk | |
| `Pictures` | Disk | |
| `Software` | Disk | |
| `Video` | Disk | Existing use case |
| `IPC$` | IPC | Hide by default |

Anonymous share enumeration currently works, but credentials must be supported.
SMB1 is disabled on the server.

## Source and mapping model

Do not model `smb://host/` as a filesystem path. Model it as a connection.

```text
Connection
  host, port, username, credential reference
  -> Shares[]              (from Session.ListShareNames)
  -> Mappings[]            (local root <-> share + subpath)
```

A mapping has two sides. The plan calls them **local** and **remote** throughout,
but those are role names for the near and far side of one mapping: the far side
may itself be a local path, such as a second USB disk. Each side is an endpoint:

```text
Endpoint = local(root, volume_id) | smb(connection, share, subpath)
```

Valid combinations are local-to-smb and local-to-local. SMB-to-SMB stays a
non-goal. Everything downstream of the endpoint, the scanner interface, the
classifier, the baseline, and the transfer engine, is written against the
endpoint abstraction and does not branch on which kind it got. The local-to-local
case is not a special mode; it is the same code with a different endpoint, which
is also what makes it cheap to test without a network.

A mapping is the unit of scanning and syncing:

```text
Mapping
  local root:      E:\Video
  local volume id: <volume serial / UUID>   stable across drive-letter changes
  remote endpoint: smb(nas, Video, /)       or local(/mnt/d, <volume id>)
  remote subpath:  /            (or /Movies)
  case policy:     fold | sensitive         default fold
  include/exclude rules
```

A mapping is identified by its volume identity, not by the path string. `E:` can
become `F:` and a USB disk can mount at a different path on every boot. If the
recorded volume identity is not present, the mapping is reported as *offline*
and refuses to scan or sync. It must never silently bind to whatever now sits at
the old path, because that would diff a stranger's disk against the baseline and
propose mass deletions.

Multiple mappings can form a sync profile:

| Local | Remote |
|---|---|
| `E:\Video` | `smb://192.168.1.10/Video` |
| `E:\Music` | `smb://192.168.1.10/Music` |
| `E:\Pictures` | `smb://192.168.1.10/Pictures` |
| `E:\Documents` | `smb://192.168.1.10/Documents` |
| `E:\Games` | `smb://192.168.1.10/Games` |
| `E:\Software` | `smb://192.168.1.10/Software` |
| `E:\programs` | `smb://192.168.1.10/!programs` |

Requirements:

- Support an arbitrary number of mappings, including several that share one local
  root. A master drive compared against both a USB disk and the NAS is two
  mappings over the same `local_root`, each with its own baseline.
- Note the limit of that model honestly: pairwise baselines do not give true
  three-way convergence. Syncing master-to-USB and master-to-NAS in sequence
  converges in practice because the master is the hub, but a change made on the
  USB and a conflicting change made on the NAS are only ever reconciled through
  the master, one pair at a time. True N-way merge is a non-goal.
- Allow each share to be enabled/disabled independently.
- Offer an optional "map all disk shares to local folders of the same name"
  helper, but do not enable it automatically.
- Filter known admin/IPC shares by default (`IPC$`, `ADMIN$`, `C$`, `print$`),
  with an advanced toggle to show them.
- Allow manual share entry if enumeration is denied.
- Keep one baseline per mapping. Paths inside a mapping are relative and never
  include the share name.

## Path handling

Accepted user inputs:

```text
smb://192.168.1.10/                  host only: enumerate shares
smb://192.168.1.10/Video             share "Video", root
smb://192.168.1.10/Video/Movies      share "Video", subpath /Movies
\\192.168.1.10\Video\Movies          Windows UNC equivalent
```

Rules:

- Parse SMB URLs with `net/url`; do not split on `/` with assumptions.
- URI-decode share names and paths.
- Share names may contain spaces, `!`, `$`, and Unicode.
- Use POSIX separators for SMB paths and `filepath` for local paths.
- Store normalized relative keys with `/` separators and no leading slash.
- Preserve original display names; never show the folded key to the user.
- **Convert separators only at the user-input boundary.** A backslash is a legal
  character in a POSIX filename, so a path built from directory-listing
  components must never have its backslashes rewritten: doing so corrupts a file
  genuinely named `Caf\xe9.txt` into a two-component path and makes it
  permanently unsyncable. A typed or pasted path (`Movies\Action`,
  `\\server\share\path`) is the only place `\` means "separator". Likewise, `\`
  is forbidden in a *name* only when the destination is Windows.
- **Validate an entry name as a single component before joining it.** After the
  join, an injected separator is indistinguishable from a legitimate nested
  path, so a server returning `a/b` as one entry name would slip through a
  check that only ran on the joined path.
- Use volume serial/identity for local roots and `host/share/subpath` for remote
  roots, not drive letters alone. Persist the volume identity in `mappings`.

### Case and Unicode matching

Every relative path has two forms. The **display path** is the exact bytes the
source reported and is what gets written to disk and shown in the UI. The
**match key** is what the classifier, the baseline, and all lookups use.

Case policy is per mapping, defaulting to `fold`:

| Policy | Match key | Use when |
|---|---|---|
| `fold` (default) | Unicode *simple* case folding + NFC | Any mapping touching Windows or SMB, which is nearly all of them |
| `sensitive` | NFC-normalized only | Linux-to-Linux mappings where case-distinct filenames are intentional |

Use **simple** case folding, not full folding. Full folding maps `ß` to `ss`,
but NTFS and SMB treat those as distinct filenames, so full folding would merge
two files the server considers different, which is a data-loss bug. Simple
folding matches the uppercase-table behavior Windows and SMB actually implement.
Each rune maps to the smallest rune in its fold orbit.

Rules:

- Store both forms. `baseline` and `entries` key on the match key and carry the
  display path alongside it.
- Normalize to NFC under both policies. macOS hands out NFD, SMB servers
  generally store NFC, and without this an accented filename copied from a Mac
  re-syncs forever.
- Under `fold`, if one side contains two entries with the same match key, that is
  a **collision**: report both, sync neither, and name the conflicting paths. Do
  not pick one. Silently overwriting is the only genuinely destructive option
  here.
- A case-only rename on a `fold` mapping is a metadata change, not delete+add.
  Propagate it as a rename where the target filesystem allows it; otherwise
  record the new display name and leave the bytes alone.
- Changing a mapping's case policy invalidates its baseline. Require an explicit
  confirmation and a rescan.

### Untrusted path safety

Relative paths arriving from a remote share are untrusted input. They are used to
build local filesystem paths, so they must be validated before any local
operation, not after. A remote server, or anyone who can write to it, can name a
file anything.

Reject, and report as a skipped entry with a reason, any path that:

- contains `..` as a component, is absolute, or begins with a drive letter or UNC
  prefix after normalization;
- contains a NUL byte, or a path separator inside what should be one component;
- on Windows targets, contains `:` (alternate data stream), `<>"|?*`, or a
  component that is a reserved device name (`CON`, `PRN`, `AUX`, `NUL`, `COM1`-`COM9`,
  `LPT1`-`LPT9`, with or without an extension);
- on Windows targets, has a component ending in a dot or a space. Windows silently
  strips these, so `report.` and `report` become the same file, which turns a
  create into an overwrite.

Also:

- Build the destination path, then verify the result is still lexically inside
  the mapping root before opening anything. Do this even after the checks above.
- Enforce the Windows path-length limit explicitly. Use `\\?\` extended-length
  paths for local I/O rather than hoping the limit is off.
- Apply the same checks to paths read from the baseline, not only to fresh scan
  results. A poisoned row from an earlier scan is still untrusted.
- Never follow SMB symlinks or reparse points unless explicitly enabled per
  mapping, and resolve the target before deciding whether it escapes the root.

## File picker and network browsing

The picker is an adapter concern, not a core requirement. `syncctl` accepts local
paths, SMB URLs, and UNC paths directly, so all functionality remains available
without any picker at all.

Because the UI runs in a browser, there is no native directory dialog, and
browser directory pickers are sandboxed and inconsistent. Both pickers are
therefore backend-served browsers over the same JSON API, which has the side
benefit of behaving identically on all three platforms.

### Local folder browser

The backend exposes a directory-listing endpoint and the frontend renders a
breadcrumb browser against it:

- Start from drive roots on Windows, and from `/` plus the user's home and common
  removable-media roots on Linux and macOS.
- List directories only, with name, modified time, and whether the entry is a
  mount point or removable volume.
- Show the resolved volume identity for the selected directory, since that is
  what the mapping will actually store.
- Every listing call is bounded by the same timeout and watchdog as SMB calls. A
  dead removable drive must not hang the browser.

The mapping editor must also accept a typed local path, and
`syncctl mappings add --local ...` must work with no UI running at all.

### SMB browser

Build an in-app SMB browser using go-smb2:

- Connection list with host, port, username, anonymous option, and test button.
- Share list from `Session.ListShareNames(ctx)`.
- Breadcrumb directory browser using `Share.ReadDir(ctx, path)`.
- Select a share/subdirectory as a mapping target.
- Show size and modified/created times in the browser.
- Support pasting `smb://...` and `\\server\share\path`.
- Support recent locations and favorites.

This is consistent across KDE and Windows and avoids KIO/GVFS/portal issues.
Dragging from Dolphin may provide a KIO URL rather than a local path; accept
dropped `smb://` text URIs where possible, but do not rely on it.

## Two-way sync model

A stateless two-way rsync cannot distinguish:

- a file newly created on one side, versus
- a file deleted from the other side.

Therefore the app must maintain a baseline of the last successful sync.

### First run

- Treat one-sided files as additions.
- Do not infer deletions.
- Files present on both sides but different are conflicts/unknown.
- Require confirmation before any overwrite.
- No content hashing by default.

### After baseline exists

Per relative path:

| State | Default action |
|---|---|
| `same` | none |
| `new_left` | copy left -> right |
| `new_right` | copy right -> left |
| `modified_left` | copy left -> right |
| `modified_right` | copy right -> left |
| `deleted_left` | delete right, if deletion propagation is enabled |
| `deleted_right` | delete left, if deletion propagation is enabled |
| `conflict_modified` | no action; user chooses |
| `conflict_delete_modify` | no action; user chooses |
| `type_conflict` | no action; user chooses |
| `metadata_only` | optional metadata sync |
| `renamed` | rename on the far side; never a re-copy. Always user-confirmed |

Deletion propagation is opt-in. Deletions always go to app-managed trash, never
permanent delete.

### Rename and move detection

Without this, reorganizing a folder re-sends its contents over SMB. For a 1.7 TB
library that is the difference between a rename and an overnight upload.

Detection is deliberately conservative and runs after classification, as a
post-pass over the candidate set:

- Candidates are a `deleted_*` and a `new_*` entry **on the same side of the same
  mapping** in the same plan.
- They pair only on an **exact** match of size and `mtime_ns`. Not the 1-2 second
  tolerance used for change detection: exact. A tolerance match here would pair
  unrelated files.
- Files below a size threshold (default 1 MiB) are never paired. Small files are
  cheap to re-copy and are where false pairs cluster, since many small files
  share a size and a timestamp.
- If a `deleted_*` entry has more than one candidate partner, pair none of them
  and leave all as delete+add.
- Where the platform provides a cheap stable file identity, use it to confirm the
  pair: inode plus device on POSIX, file index plus volume serial on Windows. A
  confirmed pair may skip the size/mtime rule; an identity mismatch vetoes a pair
  that size and mtime would otherwise accept.
- **The SMB side has this too, and it is free.** `FileStat.FileId` is the
  server's file reference number (the MFT record on NTFS, the inode on Samba)
  and arrives with the directory listing, as does `ReparsePointTag` for symlink
  detection. Verified against the live server: all 3,051 entries carried both a
  file id and a creation time with no extra round trips. Rename detection can
  therefore use identity confirmation on *both* sides, not just locally.

Rules:

- Renames are **always** presented in the plan preview for confirmation and are
  never applied automatically, not even under `--yes`. `--yes` confirms the plan
  the user already saw; a wrong rename pair is a silent data move.
- A rename executes as a rename on the destination, with the delete and the copy
  both removed from the plan. If the destination rename fails for any reason, fall
  back to the original delete+add pair rather than leaving the plan half applied.
- Record the rename in the journal as a single reversible operation.
- Directory renames are detected the same way and applied before their contents
  are evaluated, so a moved tree produces one operation instead of thousands.
- `syncctl plan` marks renamed pairs distinctly in human, JSON, and NDJSON output,
  and `--check` counts them as differences.

## Metadata and comparison

Collect for each entry:

- relative path
- kind: file, directory, symlink, other
- size
- modification time with nanoseconds when available
- creation time when available
- file attributes
- optional content hash
- `first_seen`
- `last_seen`

Comparison rules:

- Initial scan is metadata-only.
- Use size + mtime quick comparison.
- Use a configurable mtime tolerance of 1-2 seconds for SMB/NTFS/FAT.
- "Created" uses SMB `CreationTime` when available; otherwise use app
  `first_seen`.
- Do not hash 1.7 TB of data during normal scans.
- Optional hashes: small files, user-requested verification, or post-transfer
  verification.
- Show whether a match is "quick" or "verified" in the UI.

## Go package layout

```text
cmd/syncctl/                 single binary: CLI plus the `ui` subcommand
internal/core/               domain types, errors, platform-neutral contracts
internal/platform/           build-tagged OS/path/config helpers
internal/smb/                connection, share discovery, SMB paths
internal/localfs/            local source, metadata, copy/delete
internal/scan/               scanner, worker pool, progress events
internal/state/              SQLite schema, migrations, baseline, journal
internal/diff/               classifier and action planner
internal/match/              path normalization, case folding, match keys
internal/transfer/           copy/delete executor, resume, verification
internal/transfer/recovery/  startup reconciliation of interrupted journal rows
internal/keyring/            credential storage
internal/app/                use cases/services and DTOs; UI-agnostic
internal/events/             event contracts and sinks
internal/adapter/httpapi/    local HTTP + SSE server, DTO mapping, embedded UI
internal/adapter/cli/        command parsing, output, progress rendering
frontend/                    React application (initial UI)
PLAN.md                      this document
```

Import rules:

- `internal/core` imports only the standard library and small utility packages.
- `internal/app` may import core/scan/state/diff/transfer.
- `internal/adapter/*` may import `internal/app`, never the reverse.
- `frontend/` talks only to the documented DTOs and event schema.
- No HTTP or CLI types in core or application services.
- No `go-smb2` type escapes `internal/smb`. The rest of the codebase sees our own
  interface, so the library stays swappable and the scanner stays mockable.
- Core and CLI must be testable with no GUI and no network.

## Concurrency and responsiveness

- All network and disk work runs in Go goroutines, never on the UI thread.
- Every SMB operation receives a `context.Context`.
- Set connect timeout, per-directory timeout, and whole-scan cancellation.
- Bounded concurrency: **16 directory workers by default**, measured rather than
  guessed. Scanning is latency-bound (one round trip per directory), so it
  parallelises almost linearly at first:

| Workers | Documents (19,434 dirs) | Speedup | Efficiency |
|---|---|---|---|
| 1 | 5m02s | 1.0x | 100% |
| 2 | 2m39s | 1.9x | 95% |
| 4 | 1m29s | 3.4x | 85% |
| 8 | 48s | 6.3x | 78% |
| 16 | 31s | 9.8x | 61% |
| 32 | 25s | 12.3x | 38% |
| 48 | 23s | 13.4x | 28% |

  The earlier "2-4 workers" figure was a guess about consumer NAS limits and
  cost roughly 3x. Past 16 the curve flattens while concurrency keeps climbing,
  and these are shared home servers, so 16 is the default: about three-quarters
  of the achievable speedup at a third of the concurrency of 48. All workers
  share one SMB session rather than opening 16 connections.
- A single `Session`/`Share` should not be used concurrently in unsafe ways;
  use one session per worker where necessary.
- Watchdogs are **per phase**, not one global 60-second rule. A single global
  timeout either kills a legitimate slow enumeration or is too loose to catch a
  stalled copy. Enumeration of a very large directory emits nothing for a long
  time while being perfectly healthy; a byte copy that emits nothing for 30
  seconds is already broken.

| Phase | Watchdog | Progress signal |
|---|---|---|
| connect | 10 s hard deadline | connection established |
| share enumeration | 30 s | listing returned |
| directory listing | 120 s per directory | one `ReadDir` call completing |
| scan (overall) | 300 s with no completed directory | directories finished |
| copy / verify | 30 s with no bytes moved | `bytes_done` increasing |
| rename / replace / cleanup | 60 s | operation returning |

- A watchdog firing cancels that job, names the phase and the path it was on, and
  marks the connection unhealthy. It must never leave a goroutine blocked on a
  syscall that nothing can interrupt, which is exactly rule 1: no mounts.
- All values are configurable; the defaults are what ship.
- Retry transient errors 2-3 times with backoff.
- Stream scan results in batches to the calling adapter (SSE or CLI output).
- Persist to SQLite in WAL mode.
- Never scan all shares automatically on startup.
- Guard against two processes applying sync jobs to the same mapping at once.

## UI non-blocking guarantee

The UI is a viewer/controller over backend jobs. It must never wait for disk or
network work.

- `StartScan`, `ApplyPlan`, and similar operations return a job ID immediately.
- The frontend calls every potentially slow operation asynchronously and renders
  progress from events. No synchronous SMB, filesystem, or database work in the
  render path.
- The frontend never reads files or SMB shares directly.
- The backend runs scans and transfers in bounded worker pools.
- Progress events are coalesced/throttled to 4-5 per second and applied in
  batches.
- Tree data is virtualized and streamed/paged; never render all rows at once.
- Cancel is non-blocking and shows "cancelling" until the backend confirms.
- No modal progress dialog. A persistent job panel keeps the rest of the app
  usable. The only intentionally modal UI is confirmation of a destructive action.
- Jobs live in the backend, not the page. Closing the browser tab, reloading it,
  or losing the SSE connection must not cancel or corrupt a running job. On
  reconnect the frontend re-subscribes and receives current job state, not a
  replay from the beginning.
- SQLite writes happen in the backend, never on the UI thread.
- A watchdog and timeouts turn a hung SMB operation into a visible error instead
  of a frozen app.
- A network stall must not block navigation, filtering, or settings changes.

## Database schema

```sql
-- Every migration bumps this. The app refuses to open a database whose
-- version is newer than the binary understands, rather than corrupting it.
schema_version (
  version INTEGER NOT NULL,
  applied_at INTEGER NOT NULL
);

connections (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  host TEXT NOT NULL,
  port INTEGER NOT NULL DEFAULT 445,
  username TEXT,
  credential_key TEXT,
  created_at INTEGER NOT NULL
);

shares (
  id INTEGER PRIMARY KEY,
  connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  last_seen INTEGER,
  UNIQUE(connection_id, name)
);

profiles (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

mappings (
  id INTEGER PRIMARY KEY,
  profile_id INTEGER NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
  -- near side: always a local path
  local_root TEXT NOT NULL,
  local_volume_id TEXT NOT NULL,      -- volume serial/UUID; survives drive-letter changes
  -- far side: SMB share, or a second local path (USB to internal, etc.)
  remote_kind TEXT NOT NULL DEFAULT 'smb',    -- smb | local
  share_id INTEGER REFERENCES shares(id),     -- set when remote_kind = 'smb'
  remote_root TEXT,                           -- set when remote_kind = 'local'
  remote_volume_id TEXT,                      -- set when remote_kind = 'local'
  remote_subpath TEXT NOT NULL DEFAULT '',
  CHECK ((remote_kind = 'smb'   AND share_id    IS NOT NULL)
      OR (remote_kind = 'local' AND remote_root IS NOT NULL)),
  case_policy TEXT NOT NULL DEFAULT 'fold',   -- fold | sensitive
  propagate_deletes INTEGER NOT NULL DEFAULT 0,
  follow_symlinks INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  excludes_json TEXT NOT NULL DEFAULT '[]'
);

baseline (
  mapping_id INTEGER NOT NULL REFERENCES mappings(id) ON DELETE CASCADE,
  match_key TEXT NOT NULL,
  local_display_path TEXT,
  local_kind TEXT,
  local_size INTEGER,
  local_mtime_ns INTEGER,
  local_hash TEXT,
  remote_display_path TEXT,
  remote_kind TEXT,
  remote_size INTEGER,
  remote_mtime_ns INTEGER,
  remote_hash TEXT,
  synced_at INTEGER NOT NULL,
  PRIMARY KEY (mapping_id, match_key)
);

-- A resolution the user chose for a path, so a rescan does not re-ask.
conflict_resolutions (
  mapping_id INTEGER NOT NULL REFERENCES mappings(id) ON DELETE CASCADE,
  match_key TEXT NOT NULL,
  resolution TEXT NOT NULL,            -- prefer_local | prefer_remote | skip | keep_both
  -- the state the choice was made against; the resolution is void once either
  -- side changes again, so a stale answer can never silently overwrite new data
  local_size INTEGER,
  local_mtime_ns INTEGER,
  remote_size INTEGER,
  remote_mtime_ns INTEGER,
  decided_at INTEGER NOT NULL,
  PRIMARY KEY (mapping_id, match_key)
);

plans (
  id TEXT PRIMARY KEY,
  mapping_id INTEGER NOT NULL REFERENCES mappings(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL,
  status TEXT NOT NULL,
  options_json TEXT NOT NULL DEFAULT '{}',   -- the options the plan was built under
  summary_json TEXT NOT NULL
);

plan_actions (
  plan_id TEXT NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
  match_key TEXT NOT NULL,
  display_path TEXT NOT NULL,
  action TEXT NOT NULL,
  rename_from TEXT,                    -- set when action = rename
  seq INTEGER NOT NULL,                -- execution order: parents created before
                                       -- children, directories removed after contents
  bytes_total INTEGER NOT NULL DEFAULT 0,   -- needed for aggregate ETA
  status TEXT NOT NULL,
  PRIMARY KEY (plan_id, match_key)
);

jobs (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  mapping_id INTEGER,
  status TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  finished_at INTEGER,
  error TEXT
);

journal (
  id INTEGER PRIMARY KEY,
  mapping_id INTEGER NOT NULL,
  job_id TEXT,
  match_key TEXT NOT NULL,
  display_path TEXT NOT NULL,
  action TEXT NOT NULL,
  source TEXT,
  destination TEXT,
  stage_path TEXT,
  backup_path TEXT,
  -- recorded at start so an interrupted copy can prove the source is unchanged
  -- before resuming at an offset; a changed source forces a restart
  source_size INTEGER,
  source_mtime_ns INTEGER,
  bytes_done INTEGER NOT NULL DEFAULT 0,
  bytes_total INTEGER,
  status TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  finished_at INTEGER,
  error TEXT
);
```

Indexes:

```sql
CREATE INDEX idx_journal_open     ON journal(mapping_id, status);
CREATE INDEX idx_journal_job      ON journal(job_id);
CREATE INDEX idx_plan_actions_seq ON plan_actions(plan_id, seq);
CREATE INDEX idx_shares_conn      ON shares(connection_id);
CREATE INDEX idx_mappings_profile ON mappings(profile_id);
```

### Why there is no snapshot cache

Earlier revisions persisted every scan as a `snapshots` + `entries` pair, so the
UI could show the last result instantly while a refresh ran. Measurement against
the real server removed the justification, and both tables are now gone.

Cold scan of every share, 4 workers:

| Share | Files | Dirs | Size | Time | Dirs/sec |
|---|---|---|---|---|---|
| Documents | 89,238 | 19,434 | 26.4 GiB | 1m25s | 227 |
| Games | 25,269 | 1,101 | 337.8 GiB | 6.4s | 171 |
| Music | 14,367 | 1,260 | 92.0 GiB | 6.4s | 196 |
| Software | 8,614 | 825 | 25.6 GiB | 3.5s | 234 |
| Video | 2,514 | 537 | 1.2 TiB | 2.3s | 237 |
| Pictures | 6,254 | 175 | 31.0 GiB | 1.1s | 166 |
| !programs | 1,002 | 104 | 336 MiB | 0.5s | 215 |
| **Total** | **147,258** | **23,436** | **1.7 TiB** | **1m46s** | |

Throughput is flat at roughly 220 directories per second regardless of share,
while files per second varies 3.5x and total bytes are irrelevant: Video holds
1.2 TiB and scans in 2.3 s, Documents holds 26 GiB and takes 85 s. Scan cost is
one round trip per directory and nothing else, which gives a usable estimate:

```text
scan seconds ~= directories / 220
```

Three conclusions follow:

1. **A cache answers a question nobody asks.** Users open this app *because* they
   expect something changed, so they want current data, not a fast stale view.
   Persisting scans would add the largest table in the schema, a retention
   policy, pruning inside the scan transaction, and `auto_vacuum` tuning, to
   serve a view that is wrong by definition.
2. **Scope beats caching.** The only painful case is scanning an entire share,
   and the workflow is querying one folder. A folder with 500 directories is
   about 2.3 seconds. Scoped scanning is therefore a first-class operation, not
   an optimization.
3. **Memory is not the constraint.** 147k entries across both sides fits in tens
   of megabytes, so a scan never needed to be backed by a database to begin with.

What replaces it: scan results live in memory for the life of the request (CLI)
or the session (HTTP shell), so re-filtering or re-sorting a result the user is
already looking at costs nothing and never re-reads the network. Nothing is
written to disk.

The baseline is a different thing and stays. It is not a cache and exists for
correctness, not speed: it is the only way to tell "added on one side" from
"deleted on the other", and without it two-way sync is guessing. It is one row
per path rather than one row per path per scan, so it was never the expensive
part. `syncctl doctor` reports database size and baseline row counts.

Migrations run inside a transaction, are forward-only, and are tested against a
database populated by the previous version. Back up the database file before any
migration that drops or rewrites a table.

Credentials stay in the OS keyring. SQLite stores only a credential reference.

## Application service API

These use cases are UI-agnostic and are called by both the HTTP adapter and
`syncctl`.

```text
ConnectionService
  ListConnections()
  SaveConnection(...)
  DeleteConnection(id)
  TestConnection(id)

ShareService
  ListShares(connectionID)
  AddManualShare(connectionID, name)

ProfileService
  ListProfiles()
  ListMappings(profileID)
  SaveMapping(...)
  DeleteMapping(id)
  MapAllDiskShares(connectionID, localRoot)

ScanService
  StartScan(mappingIDs)
  CancelScan(jobID)
  GetCachedDiff(mappingID)

PlanService
  BuildPlan(mappingID, userActions)
  SavePlan(plan)
  GetPlan(planID)
  ApplyPlan(planID, options)
  CancelJob(jobID)

ConflictService
  ListResolutions(mappingID)
  SetResolution(mappingID, matchKey, resolution)
  ClearResolution(mappingID, matchKey)

HistoryService
  ListJournal(mappingID)
  UndoOperation(id)

MaintenanceService
  Doctor()                      connectivity, database, keyring, paths
  PruneSnapshots(mappingID)
  RecoverInterrupted()          runs at startup; exposed for manual re-run
```

Events are transport-neutral:

```text
connection.status
scan.started
scan.progress
scan.batch
scan.done
scan.error
transfer.progress
job.done
job.error
state.changed
```

Progress events use the same payload for every adapter:

```text
job_id, mapping_id, relpath, phase, bytes_done, bytes_total,
files_done, files_total, bytes_per_second, eta_seconds,
started_at, error
```

`phase` is `scan`, `copy`, `verify`, `rename`, `replace`, `delete`, or `cleanup`.
`bytes_per_second` is measured over a short rolling window and is also reported
as an average. The HTTP adapter forwards events as SSE with the payload
unchanged. The CLI adapter renders human-readable lines by default and emits the
same fields as NDJSON with `--output ndjson`. The two must be byte-comparable
for the same job, and a contract test asserts it.

## CLI

`syncctl` is a first-class interface, not a debugging afterthought. It must be
able to perform every operation the GUI can perform.

Command sketch:

```text
syncctl connections list
syncctl connections add --name nas --host 192.168.1.10 --user youruser
syncctl connections test --id 1
syncctl shares list --connection 1
syncctl profiles list
syncctl mappings list --profile 1
syncctl mappings add --local "/run/media/youruser/My Passport/Video" \
  --share Video --subpath / --profile 1
syncctl scan --mapping 1 [--cached] [--output json]
syncctl diff --mapping 1 [--status new_left,modified_left] [--output json]
syncctl plan --mapping 1 --suggest [--output json]
syncctl sync --mapping 1 --plan <id> --dry-run
syncctl sync --mapping 1 --apply --yes
syncctl journal --mapping 1 [--output json]
syncctl undo --id 42
syncctl conflicts list --mapping 1
syncctl conflicts set --mapping 1 --path "Movies/a.mkv" --resolution prefer_local
syncctl recover [--mapping 1]            reconcile interrupted journal rows
syncctl prune --mapping 1 [--keep 3]
syncctl ui [--port 0] [--open]           start the local HTTP shell
syncctl config path
syncctl doctor
```

CLI requirements:

- Accept local paths, `smb://` URLs, and Windows UNC paths directly.
- Support human, `json`, and `ndjson` output.
- Show current MB/s, average MB/s, ETA, and phase in human progress output; expose
  the same values numerically in JSON/NDJSON.
- Support `--no-input` and `--yes` for automation.
- Exit non-zero on errors; use a distinct code when `diff --check` finds
  differences.
- Read passwords from the OS keyring, `--password-stdin`, or an environment
  variable, never from a normal command-line argument.
- Use the same SQLite database and baseline as the GUI by default.
- Allow `--db` and `--config` overrides for tests and portable use.
- If the GUI and CLI run together, use SQLite WAL plus a process/job lock to
  prevent conflicting sync jobs.
- Provide `syncctl doctor` to check database, SMB connectivity, keyring, and
  platform-specific paths.
- Provide `syncctl init` as an optional interactive setup wizard; flags must work
  without a TTY.
- `--yes` confirms a plan the user has already seen. It never auto-approves a
  rename pair, which must be confirmed explicitly even in automation.
- Refuse to run against a mapping whose volume identity is missing, with a
  distinct message naming the expected volume. Do not fall back to the path.

Suggested exit codes:

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | operation/network/transfer error |
| 2 | usage or configuration error |
| 3 | differences found with `--check` |
| 4 | cancelled |
| 5 | authentication failure |

## Initial UI (replaceable)

This section describes the first browser UI, served by the local HTTP shell. It
must not define core behavior. A future UI, including a native-window shell, can
replace it as long as it consumes the application service API and event contract.

The shell is `syncctl ui`: the same binary starts a loopback server, prints the
URL, and optionally opens the default browser. Closing the browser does not stop
a running job.

### Main layout

- Left sidebar: connections, profiles, shares/mappings
- Center: comparison workspace
- Right/bottom: detail panel for selected entry
- Top bar: scan/refresh, filter, actions, job progress

### Compare view

Meld-like two-pane tree, or a unified tree with both-side columns. Prefer a
flattened virtualized tree for performance.

Columns:

- name/path
- status
- local size
- local modified
- remote size
- remote modified
- action

States/colors:

- same: normal, hidden by default
- new: green
- modified: blue
- deleted/missing: gray/red
- conflict: orange
- error: red

Features:

- hide unchanged by default
- filter by status, name, size, date
- expand/collapse directories
- multi-select
- copy left -> right
- copy right -> left
- delete
- skip
- keep both / rename
- bulk "apply suggested"
- dry-run preview with operation count and total bytes
- per-file and aggregate progress with MB/s, ETA, and phase
- pause/cancel without blocking the rest of the UI
- error list with retry

### Detail panel

- local and remote metadata
- quick vs verified match indicator
- optional text diff for small text files
- future: image/media preview

### Pickers and dialogs

- Local folder: backend-served directory browser, plus typed path fallback
- Remote folder: in-app SMB browser, plus typed SMB/UNC path fallback
- Connection editor: host, port, username, password/anonymous, test
- Mapping editor: local root, share, subpath, excludes
- Confirmation dialogs for destructive actions
- Trash/undo view
- CLI equivalents for every picker-driven action

## Transfer engine

### Staging and safe replacement

- Write new data to a sibling staging file in the destination directory so the
  final rename stays on the same filesystem: `<filename>.cp-<job>-<n>`.
- Never write directly over an existing target.
- Before starting, check destination free space. Require at least the staged file
  size plus a safety margin of `max(64 MiB, min(1% of file, 1 GiB))`. Abort before
  touching the destination if space is insufficient.
  - Local: use `statfs`/`GetDiskFreeSpaceEx`.
  - SMB: use `Share.Statfs`, which the pinned fork exposes. This is a real check,
    not a best effort. Still handle `STATUS_DISK_FULL` as a backstop, because the
    server may be filling from elsewhere between the check and the write.
  - Account for concurrent jobs so two transfers cannot both pass the same
    free-space check and exhaust the volume.
- Write, flush/fsync where supported, and verify size (and optional hash) while
  staged.
- If the target exists:
  1. Rename target to `<filename>.bak-<job>-<n>` in the same directory.
  2. Promote the staged file to the final name.
  3. Record both renames in the journal.
- The `.bak` step is a rename, not a second copy, so it does not require extra
  data space. The staged file is the only additional space requirement.
- If the target does not exist, promote the staged file directly.
- Flush the promoted file and, on POSIX where supported, fsync the parent
  directory before marking the operation committed.
- On failure, leave the original target untouched and remove/quarantine the
  partial staging file.
- On success, keep the `.bak` only until the job commits and the undo window
  expires, then move it to the app trash. Do not leave permanent sibling backups.
- Use an OS-specific atomic replace helper:
  - Linux: `rename`/`renameat2` semantics.
  - Windows: `MoveFileEx`/`ReplaceFile` with replace-existing, long-path aware.
  - SMB: **there is no replace-if-exists rename.** The rename-to-`.bak` sequence
    is the only safe path on the remote side, under a per-mapping lock, with
    startup recovery for interrupted renames. Treat the non-atomic window between
    the `.bak` rename and the promotion as a first-class state, not an edge case:
    it is the state the journal exists to recover.
- Exclude app-owned staging/backup names from scans by exact pattern, never broad
  user-file wildcards.
- Preserve mtime where possible.
- Stream with a bounded buffer; do not load whole files into memory.
- Resume large files by byte offset, but **only after proving the source is
  unchanged**. Compare the source's current size and `mtime_ns` against the values
  the journal recorded when the transfer started. On any mismatch, discard the
  staged file and restart the copy. Resuming into a source that changed mid-flight
  produces a file that is half old and half new and still passes a size check,
  which is the worst possible outcome: silent corruption that looks like success.
- Where a hash is being computed for verification, persist the rolling hash state
  with the offset so a resumed copy need not re-read what it already wrote.
- Check cancellation between chunks.
- Close SMB handles on cancellation.
- Delete operations move files to `.sync-trash/<job-id>/<relpath>`.
- Journal every operation before and after execution.
- Update baseline only after successful replacement and verification. Write the
  baseline row in the same transaction that marks the journal row committed, so a
  crash between the two cannot leave the baseline claiming a sync that did not
  happen. A partially applied plan therefore leaves a partially updated baseline,
  which is correct: each path's baseline reflects that path's last real sync.

### Operation ordering

A plan is an ordered list, not a set. `plan_actions.seq` is assigned at build
time and executed in order within a mapping:

1. Directory creations, parents before children.
2. Renames, directories before their contents, so a moved tree is one operation.
3. File copies and overwrites.
4. File deletions.
5. Directory deletions, children before parents.

A directory delete only proceeds if the directory is empty after step 4. If it
is not, something outside the plan put a file there: skip it, report it, and do
not recurse. Never delete a directory tree wholesale.

### Startup recovery

`internal/transfer/recovery` owns this and runs before any job is accepted. It is
the component that makes an interrupted transfer safe, so it is built in Phase 3
alongside the engine, not bolted on later.

On startup, for every journal row not in a terminal state:

| Journal state | Recovery |
|---|---|
| staging written, not promoted | Delete the stale `.cp` file. The target was never touched. |
| target renamed to `.bak`, not promoted | Promote the staged file if it verifies; otherwise restore the `.bak` to the original name. |
| promoted, `.bak` not cleaned | Move the `.bak` to trash and mark committed. |
| delete staged to trash, not recorded | Record it; the file is recoverable from trash. |
| rename issued, outcome unknown | Probe both names and settle on whichever exists. |

Recovery is idempotent and logs every action it takes. If it cannot determine a
safe outcome for a row, it quarantines that path, reports it, and refuses to sync
that path until the user resolves it. Guessing is not an option here.

### Progress and throughput

- Measure throughput in the core from actual bytes copied and a monotonic clock.
- Report current MB/s over a 2-5 second rolling window plus average MB/s.
- Include bytes done/total, files done/total, ETA, and phase in every progress
  payload.
- Throttle progress events to 4-5 per second; do not emit an event per chunk.
- CLI human mode renders MB/s and ETA; JSON/NDJSON expose numeric fields.
- UI displays per-file and aggregate MB/s, ETA, and phase. Fast or tiny transfers
  may show an em dash when the rate is not stable.
- Verification and replacement phases have their own progress labels so the UI
  does not claim "copying" while the app is actually hashing or renaming.

## Exclusions

Default exclusions:

```text
Thumbs.db
.DS_Store
desktop.ini
$RECYCLE.BIN/
System Volume Information/
.sync-trash/
*.cp-<job>-<n>
*.bak-<job>-<n>
```

The staging/backup exclusions match app-generated names only. Do not hide normal
user files that merely end in `.bak`. Allow per-mapping custom excludes and
includes.

## Cleanup (extension filtering)

The previous script has a `clean(path, filter)` that deletes every file whose
extension is not in an allowlist, which its own comment calls "super dangerous on
the wrong folder". It is genuinely useful for stripping `.txt`, `.jpg`, and
`.html` debris out of a media tree, and it is also the single most destructive
thing in this design: one wrong path argument and an allowlist deletes a library.

Keep the capability, remove the footgun:

- It is a **separate command** (`syncctl clean`), never part of a sync plan, and
  never reachable by accident from a sync flow.
- Dry-run is the default. Applying requires `--apply` *and* a confirmation that
  echoes the resolved absolute path and the count and total size of what will go.
- Deletions go to the same app trash as every other delete, with the same undo
  window. The original script's `os.remove` is not acceptable here.
- The allowlist must be non-empty and explicit. There is no "clean with defaults".
- Refuse to run on a mapping root itself, or on any path with fewer than two
  components below the root, unless `--allow-root` is passed. Deleting at the top
  of a tree is almost always the mistake, not the intent.
- Refuse if the operation would remove more than a configurable share of the
  files in scope (default 50%), unless explicitly overridden. A filter that
  matches almost everything is a typo.
- Report what it skipped and why, and write every deletion to the journal.

## Security

- The local HTTP server binds to loopback only, on a random port by default, and
  requires a token minted at startup. The token is passed once in the launch URL
  and then held in a session cookie; it is never placed in a logged URL. Check
  `Origin` on every request and reject cross-origin ones, so a web page the user
  happens to have open cannot drive the sync engine.
- `.env` in this repository holds the development server's host and credentials
  for integration tests only. It must be listed in `.gitignore`, must never be
  read by the application at runtime, and must never be a credential source
  outside the test suite. The app itself reads credentials only from the keyring
  or an explicit prompt/stdin.
- Store passwords in the OS keyring (Windows Credential Manager, Linux Secret
  Service, macOS Keychain later).
- On headless Linux, fall back to `--password-stdin`, an environment variable, or
  an interactive prompt. Do not write plaintext credentials.
- Do not put passwords in normal command-line arguments or logs.
- Do not log credentials or full SMB URLs containing credentials.
- Validate share names and paths before use.
- Never follow SMB symlinks/reparse points unless explicitly enabled.
- Confirm destructive actions.
- Avoid wildcard deletes.
- Use exact file handles, not filename patterns.
- Validate every remote-supplied relative path before local use, per the
  untrusted path safety rules above.

## Logging

- `log/slog` with a JSON handler to a rotating file under `os.UserCacheDir()`,
  plus human-readable output on stderr for the CLI.
- Rotate at 10 MiB, keep 5 files. A long scan of this library can be chatty, and
  an unbounded log on the same USB disk being synced is its own failure mode.
- Levels: `info` for job lifecycle, `warn` for retries and skipped entries,
  `error` for failures. Per-file scan results are `debug` and off by default.
- Every log line for a job carries `job_id` and `mapping_id` so a failure can be
  traced across scan, plan, and transfer.
- Never log passwords, tokens, or SMB URLs containing credentials. A redaction
  helper wraps connection strings, and a test asserts that a connection with a
  password logs nothing containing it.
- `syncctl doctor --logs` prints the log location and the last errors.

## Testing strategy

### Go tests

- SMB URL/UNC parsing, including `!`, spaces, `$`, and Unicode
- path normalization and relative path generation
- classifier for all two-way states
- baseline updates and journal/plan transitions
- exclusion matching
- case folding and NFC normalization under both case policies
- collision detection: two paths folding to one key are reported, not merged
- untrusted path rejection: `..`, absolute, NUL, `:`, reserved device names,
  trailing dot/space, and escape-after-join
- rename pairing: exact size+mtime pairs, threshold refusal, ambiguous-pair veto,
  file-identity veto
- endpoint abstraction: the same classifier and transfer tests run against a
  local-to-local mapping with no network at all
- local copy/delete/trash behavior
- staged `.cp` copy, `.bak` rename, promotion, and failure rollback
- free-space refusal before the target is touched
- interrupted staged copy and startup recovery
- throughput/ETA calculation and progress payload fields
- resume refuses to continue when the source size or mtime changed
- per-phase watchdog fires in the right phase and cancels cleanly
- startup recovery for each journal state in the recovery table, including
  idempotence when run twice
- a mapping whose volume identity is absent refuses to scan rather than binding
  to whatever is at the path
- `clean` refuses an over-broad filter and a shallow path
- credential redaction: a connection with a password logs nothing containing it
- mocked SMB source for scan/plan/transfer tests
- adapter-contract tests proving CLI and HTTP receive the same DTOs/events
- import-graph test or lint rule: core/app must not import HTTP or CLI packages,
  and nothing outside `internal/smb` imports `go-smb2`
- CLI golden tests for human/JSON/NDJSON output and exit codes

### Integration tests

- connect to the router's SMB server using the `.env` test credentials
- enumerate shares
- scan Video and at least one other share
- compare against `rsync -ain` results
- cancel a scan mid-flight
- disconnect the network during a scan and transfer
- resume an interrupted large-file copy
- simulate a full destination disk and confirm the target is untouched
- kill the process between `.cp` write, `.bak` rename, and final promotion, then
  verify startup recovery
- run a large transfer while navigating, filtering, and cancelling in the UI
- test anonymous and credentialed connections
- compare a 1.7 TB-scale tree and confirm the scan stays cancellable throughout
- sync two local drives with no SMB involved at all
- run the same scan/plan through `syncctl` and the HTTP adapter
- complete a sync entirely from `syncctl` with no GUI or mounted share
- Windows UNC path handling

### Platform tests

- Windows: drive letters, UNC paths, long paths, reserved names, trailing dots
  and spaces, alternate data streams, Credential Manager
- Linux: KDE portal picker, fallback dialogs, Secret Service/keyring, AppImage/deb
- macOS later: Keychain, NFD/NFC normalization on a real HFS+/APFS volume

### Frontend tests

- virtualized tree with 100k synthetic rows
- filters and selection
- plan preview
- progress event handling, including MB/s, ETA, and phase changes
- UI remains interactive during a simulated stalled scan/transfer
- dialogs and forms
- picker failure path: typed SMB/UNC/local path still works

## Phases

### Phase 1: Core + CLI — COMPLETE

Verified against the live server (`192.168.1.10`, 2,514 files / 1.2 TiB in the
Video share):

| Requirement | Result |
|---|---|
| Scan a share without mounting it | 2,514 files, 537 dirs, 1.2 TiB in 2.4 s |
| Cancellation is prompt | Ctrl-C mid-scan unwinds in 6 ms, exit code 4 |
| Unreachable host fails fast | Errors in exactly the 2 s connect deadline |
| Stalled server becomes an error | Watchdog fires with the phase and reason |
| Free space on the remote | 2.1 TiB of 3.7 TiB reported |
| `diff --check` exit code | Returns 3 when differences exist |

Two bugs were found by tests rather than by use, both in untrusted-path
handling: an entry name containing a separator was accepted because validation
ran only on the joined path, and backslashes were treated as separators on
POSIX, where they are legal filename characters. Both are fixed and covered.

Original scope:

- Go module with no UI dependency
- core types, mapping model, and path normalization
- SMB connection and share enumeration
- mount a share and recursively scan metadata
- local directory scan
- normalized key comparison
- `internal/match`: normalization, case folding, match keys, collision detection
- untrusted path validation for both platforms
- per-phase timeouts and watchdogs from the first scan onward
- `syncctl` skeleton: connections, shares, mappings, scan, diff
- human and JSON output

Acceptance: `syncctl scan` and `syncctl diff` compare Video without mounting it
in KDE and without any GUI. Additionally, and as the real bar for this project:
pulling the network cable mid-scan produces a named error within the phase
watchdog window and leaves no stuck goroutine. A scan that cannot be interrupted
is a failed Phase 1, however correct its output.

### Phase 2: Baseline and plans — COMPLETE

Rescoped after the measurements above: no snapshot cache, no retention, no
pruning. What is persisted is what must survive to make two-way sync correct.

Verified live. The full state table, demonstrated on a local-to-local mapping
after adopting a baseline and then diverging both sides:

| Change made | Reported as |
|---|---|
| deleted a file locally | `deleted local` |
| edited a file locally | `modified local` |
| edited a file remotely | `modified remote` |
| edited the same file on both sides | `CONFLICT both` |
| added a new file locally | `new local` |

Telling the first case apart from the last is the entire reason the baseline
exists, and it is what Phase 1 structurally could not do.

Also verified: a stored resolution stops applying the moment either side
changes again (the path drops out of the plan and back into "needs a decision");
deletion propagation stays off until enabled per mapping; `diff --check` still
exits 3; scoped scans of individual Documents folders take 0.7-6.3 s against
30 s for the whole share, tracking directory count as predicted.

One bug worth recording: the CLI's own `--workers` default of 4 silently
shadowed the scanner's measured default of 16, costing 2.7x on every scan
(Documents 1m23s instead of 30s). The CLI now passes 0 for "use the core
default" so there is one source of truth.

Delivered:

- schema, indexes, and forward-only migrations with `schema_version`
- baseline read/write, keyed on match key
- baseline-aware classifier: the full state table, including deletions
- `syncctl baseline adopt` to declare two already-aligned sides in sync without
  transferring anything, which is how an existing library gets its first
  baseline
- per-mapping case policy honored end to end
- persisted conflict resolutions, invalidated when either side changes
- persisted plans with ordering and byte totals; dry-run output
- scoped scanning: `--path` on scan, diff, and plan, so the common case is a
  folder rather than a whole share
- CLI `plan`, `diff --check`, `baseline show|adopt|clear`, `conflicts list|set`

Deferred to Phase 3, where they belong with the engine that uses them: the
`jobs` and `journal` tables exist in the schema but nothing writes to them yet,
and rename detection is specified but not implemented.

Deviation from the schema above: connections and mappings stay in the JSON
config rather than moving into SQLite. Human-editable configuration and
machine-managed state are different things, and keeping config in a file the
user can read, diff, and back up is worth the split. The database holds only
derived state. `doctor` reports baselines whose mapping no longer exists, since
that is the drift this split makes possible.

### Phase 3: Transfer engine — COMPLETE (live SMB write unverified)

Verified end to end on a local-to-local mapping: first copy, baseline written
by the copy, one-sided edit propagated, the replaced original preserved in the
trash, deletion propagated to the trash, and `undo` restoring it.

**Not yet verified: an actual write to the SMB server.** The read path is
exercised against it continuously, and the write path is the same `core.Store`
interface with the local side fully covered, but SMB-specific write behavior on
this server (rename semantics under load, `Statfs` during a transfer, server
quirks on promotion) has not been observed. That verification needs a
deliberate write to the NAS and should be the first thing done next.

Two bugs were found by tests rather than by use, both capable of silent data
loss:

- **Path traversal.** `CheckContained` cleaned the path before checking it, and
  `path.Clean("/" + "../outside")` is `/outside`: Clean discards a leading `..`
  at the root, so the escape vanished before it could be detected and the later
  join escaped the mapping for real. Now the raw components are inspected, and
  the joined result is re-checked against the root.
- **Resume reading its own journal row.** The journal row for the current copy
  is written before the copy starts, and `resumeOffset` then found *that* row,
  concluded an unrelated orphaned staging file was a valid prefix of the new
  source, and appended to it. The result would be a file of exactly the right
  size made of two different files' bytes, passing every check. The lookup now
  excludes the current row.

Delivered:

- local copy
- SMB upload/download
- sibling `.cp` staging and `.bak` safe replacement
- free-space check before touching the destination, using `Share.Statfs` remotely
- OS-specific atomic replace; rename-to-`.bak` on SMB
- `internal/transfer/recovery` startup reconciliation, built with the engine
- trash and journal, including source size/mtime for resume validation
- cancellation, and resume that verifies the source is unchanged first
- user-confirmed rename and move detection
- verification
- MB/s, ETA, and phase in core progress events
- CLI `sync --apply`, `journal`, `undo`, `recover`
- cross-process job lock with heartbeat and stale takeover

Deviation worth recording: the no-replace rename contract is enforced on *every*
platform, not just SMB. Go's `os.Rename` replaces silently on POSIX, which would
destroy the backup the staging sequence depends on, so local renames go through
`RENAME_NOREPLACE` on Linux and `MoveFileEx` without the replace flag on
Windows. macOS uses check-then-rename and is marked for a `renamex_np` syscall
before it becomes a supported target. One contract everywhere means one set of
recovery states rather than per-platform reasoning.

### Phase 4: Initial HTTP UI adapter

- loopback HTTP + SSE server over the same application service API
- loopback binding, origin checks, and startup token
- embedded React bundle; `syncctl ui` starts and optionally opens it
- connection editor
- share list
- mapping editor
- backend-served local folder browser plus typed-path fallback
- in-app SMB browser
- paste SMB/UNC paths
- reconnect to running jobs after a reload or dropped stream
- no sync logic added to the UI

Acceptance: the UI and CLI can inspect the same state and produce the same plan,
the UI remains interactive during a full scan and transfer, and reloading the
page mid-transfer reattaches to the job rather than restarting or orphaning it.

**Status: complete.** `internal/adapter/httpui`, exercised against a
local-to-local mapping in a real browser.

Acceptance, checked:

- *Same state, same plan.* The UI's comparison and the CLI's `diff` returned
  the same six rows for the same mapping; a conflict resolved with the UI's
  "keep local" button showed up in `syncctl conflicts list` and changed the
  CLI's plan the same way it changed the UI's.
- *Interactive during work.* Progress streams while a job runs and the job can
  be cancelled from the page.
- *Reload reattaches.* A full page reload during a sync that was waiting for
  approval came back attached to the same job, with the same plan still
  pending and the progress line intact. The job is never restarted and never
  orphaned, because the page looks up the mapping's active job on load rather
  than assuming it started one.

Delivered:

- loopback-only bind, refused outright for any other address
- 256-bit startup token, handed off once in the URL and then moved into a
  strict same-site cookie so it leaves the address bar, history and Referer
- Host and Origin checks against DNS rebinding and cross-site requests
- a CSP with no inline script or style and no external origins
- job manager with an event ring, contiguous sequence numbers, explicit gap
  reporting, and SSE resume from a sequence number
- one job per mapping, with a second attempt refused and told which job to
  attach to instead
- connection editor, share list, mapping editor, local folder browser, in-app
  SMB browser, comparison table, plan preview, history and undo
- passwords held in memory only, never returned to the page and never written
  to the config file
- `syncctl ui`, which prints the URL and optionally opens a browser

#### Deviation: no React, and no build step

The plan said an embedded React bundle. It is plain ES modules served from
`go:embed` instead.

A React bundle needs Node in the build, which means CI needs Node, the lockfile
needs maintaining, and the shipped bundle can rot independently of the binary it
lives in. The stated priorities for this project are stable, cross-platform and
robust, and "one Go toolchain builds the whole product" serves all three better
than a component model does at this size. The page is about a thousand lines and
builds DOM directly, which also makes the CSP strict enough to be worth having.

If Phase 5's virtualized tree turns out to want a framework, the decision can be
revisited then; nothing in the HTTP API assumes what renders it.

#### Deviation: approval happens inside the job, not between two requests

The obvious shape is "POST to build a plan, show it, POST again to apply it".
That is wrong here. Between those two requests the files can change, so the user
would be approving a plan that is no longer the one about to run.

Instead the sync job builds its plan while holding the mapping lock, publishes
it, and blocks in its `Confirm` callback until the page answers. The lock
heartbeat keeps running, so nothing else can touch the mapping in the meantime,
and the plan that was approved is the plan that executes. The wait is capped at
ten minutes so a tab closed mid-decision cannot hold the mapping until the
process exits.

#### Bug found while building this

`http.Server.Shutdown` waits for every connection that is not idle, and a
connection that has been opened but has never sent a request never becomes idle.
Browsers open those speculatively and Go's own transport does too, so Ctrl-C
hung for the full grace period with a browser attached. Shutdown now falls back
to `Close` once the grace period expires; measured shutdown with a live page
attached went from 5.0s to 0.04s.

#### Phase 4b: the first version was not usable

The first UI shipped every CLI verb as a button of equal weight — Scan, Compare,
Plan, Dry run, Sync, Adopt baseline, Recover — in CLI order, above the results.
That is an adapter, not an interface: it required knowing the model before you
could use it, and it buried the comparison, which is the only thing anyone opens
this for. The feedback was blunt and correct.

Rebuilt around one question: what is different, and what do you want done about
it.

- **One primary action.** "Compare" is the only prominent button; everything
  else moved behind a `⋯` disclosure with plain-English labels ("Count files",
  "Dry run everything", "Finish interrupted run"). The visible surface went
  from ten buttons to two.
- **A headline sentence**, first thing on the page: "Not compared yet.", "Both
  sides match.", "6 differences.", "1 difference, 1 conflict to decide."
- **The baseline explains itself** where it matters, with the action inline,
  instead of printing a row count: "No baseline yet, so a file on one side only
  is treated as new and never as deleted. [Record both sides as in sync]"
- **Per-file selection.** Every actionable row has a checkbox, ticked by
  default. A sticky bar says exactly what is about to happen — "2 files,
  2 folders · 14 B" — and carries Preview and Apply. Unticked rows dim and
  strike through.
- Direction is a glyph (→ ← ✕) so a long list can be scanned, and the side
  names became "here" and "the far side" in prose while the columns stay
  labelled.

##### Applying a subset, safely

`Sync` plans and applies in one locked pass, so a subset cannot be "build a
plan, post back the rows you want". The selection travels into the run:
`SyncOptions.Only` carries each picked path *and the action the user was shown*,
and `diff.SelectPlan` resolves it against the plan that is actually about to
execute.

Three things can have changed in between, and all three are reported rather
than absorbed:

- the path no longer needs anything — skipped, listed as such
- the plan now proposes a *different* action for it — refused, and the user is
  told what they chose and what it is now
- the copy needs a directory that was not ticked — pulled in automatically,
  because selecting a file but not the folder it lands in is not a choice, it
  is a way to make the copy fail

The CLI has the same capability: `sync --only PATH` (repeatable) and
`--only-from FILE` (one path per line, `-` for stdin, because a real selection
is longer than a command line holds).

##### Three bugs this rebuild exposed

- **A CSS class-name collision.** The new action bar used `.bar`, which the
  stylesheet already defined for a progress indicator the rewrite had deleted.
  The dead rule's `height: 4px; overflow: hidden` won on source order and
  clipped the bar so its buttons were invisible. The dead rules are gone and
  the class is `.actionbar`.
- **Embedded assets were cacheable.** They live inside the binary, so an
  upgrade changes them without changing their URL, which means a new syncctl
  can serve a new API to a cached old page. They are now `no-store`; there is
  nothing to save by caching a few kilobytes off loopback.
- **A counter that vanished when it was zero.** `Summary.Modified` was
  `json:"modified,omitempty"`, so the field was absent at zero, so adding it to
  the other conflict counters in JavaScript produced `NaN`, which is falsy —
  and a page showing a conflict announced "Both sides match." The tag is gone:
  a summary whose shape depends on its values is a trap for any client. The
  page also coalesces defensively, and now counts outstanding decisions from
  the rows rather than from status counters, since a resolved conflict keeps
  its status forever but no longer needs anyone.

#### Open question this phase surfaced

A file that is already identical on both sides at sync time never gets a
baseline row, because baseline rows are written when a transfer commits and an
identical file produces no transfer. The consequence shows up later: edit that
file on both sides and the result is reported as "differs on both sides, with no
baseline to say which changed", even though the mapping has a baseline and the
sync that aligned everything has already run.

`baseline adopt` is the current answer, and it works, but it has to be run
deliberately. The alternative is for a successful sync to adopt the rows it
compared and found equal, which would make the baseline cover everything the
sync looked at rather than only what moved. That changes when deletions become
detectable, so it is a decision rather than a fix, and it is listed under open
decisions rather than changed quietly.

### Phase 5: Compare UI

- virtualized Meld-like tree
- filters and status colors
- per-file actions
- plan preview
- progress and job queue with MB/s, ETA, and phase
- non-blocking navigation and cancellation during transfers
- detail panel

### Phase 6: Multi-share profiles

- multiple mappings, including several sharing one local root
- local-to-local mappings (USB to internal drive) exercised end to end
- map-all-shares helper
- per-share and aggregate summaries
- per-mapping scan concurrency
- `syncctl clean` with every rail from the cleanup section
- CLI parity for profile/mapping operations

### Phase 7: Packaging and platform validation

- single-binary Windows build, no WebView2 redistributable
- single-binary KDE/Linux build, no portal or GTK dependency
- `syncctl` is the whole product; the UI is a subcommand of it
- test in-app SMB browser vs CLI path input vs typed paths
- test SMB2/3 server, encryption, guest and credentialed modes
- installer and version pinning
- CI builds for Windows and Linux

### Phase 8: macOS (deferred)

- macOS build of the same binary
- Keychain integration
- NFD/NFC normalization validated against a real macOS volume
- CLI parity
- signing and notarization only if a native-window shell is added later

## Decided in revision 3

| Question | Decision |
|---|---|
| SMB library | `cloudsoda/go-smb2`. Upstream is effectively unmaintained; the fork is what rclone ships. |
| Case and Unicode matching | Per-mapping policy, default `fold` + NFC. `sensitive` available for Linux-to-Linux. |
| Rename and move detection | Yes, with exact size+mtime pairing and a size threshold. Always user-confirmed, never automatic. |
| UI shell | Local HTTP server + browser. No WebView2, no GTK4 portal. A native shell may wrap it later. |
| First milestone | CLI-only, then the HTTP UI. (Was open decision 5.) |
| Mapping endpoints | Generalized to local-to-smb and local-to-local, after the prior script's three-drive workflow. |

## Open decisions

1. Should one-sided files on first run always be additions, or should the user
   choose a "prefer newer" policy? Recommendation: additions only.
2. Should deletion propagation be enabled per mapping or globally? Recommendation:
   per mapping, off by default. The schema already assumes per mapping.
3. Should "map all disk shares" create mappings automatically under one local
   root, or only open the mapping editor pre-filled? Recommendation: pre-fill and
   require confirmation.
4. Do you need text-file diff inside the app in v1, or metadata + copy/delete
   only? Recommendation: defer text diff until after sync is reliable.
5. Should `clean` ship at all in v1, given how destructive it is? Recommendation:
   yes, but in Phase 6 and only with every rail in the cleanup section.
6. Should `.bak` remain a visible sibling backup, move to app trash after commit,
   or be deleted after verification? Recommendation: keep it only during the job,
   then move it to app trash for the undo window.
7. Should a successful sync adopt a baseline row for every path it compared and
   found identical, not only for the paths it transferred? Recommendation: yes.
   Today those paths stay outside the baseline, so a later edit on both sides is
   misreported as having no baseline at all. (Surfaced in Phase 4.)
8. Should the app fall back to unsafe in-place replacement when free space is
   insufficient? Recommendation: no; abort before touching the target and let the
   user free space or choose another destination.
9. Is the hub-and-spoke workflow (master compared against both USB and NAS) worth
   a first-class "profile sync" command that runs the pair of mappings in the
   right order, or is running two mappings manually enough? Recommendation: start
   manual, add the command in Phase 6 once pairwise sync is proven.

## Non-goals for v1

- Syncing SMB-to-SMB between different servers
- True three-way or N-way merge across more than two endpoints at once
- Automatic rename application without user confirmation
- Mounting a share, or any dependency on GVFS, KIO, CIFS, or a desktop session
- A native-window shell in v1
- Cloud storage backends
- Real-time filesystem watching
- Complete three-way merge
- Permanent deletion without confirmation
- Content hashing of the entire library by default
- macOS as a blocking v1 target (deferred to Phase 8)
- UI-only functionality that cannot also be performed by `syncctl`
- Making the native file picker the only way to choose a local or remote source
- Coupling core sync behavior to HTTP, React, or any specific UI toolkit
- Blocking the UI thread on scans, SMB I/O, transfers, or SQLite writes
- Permanent sibling `.bak` files left behind after successful jobs
- Resuming a transfer whose source changed underneath it
- Reading credentials from `.env` at runtime; it is test-only configuration
