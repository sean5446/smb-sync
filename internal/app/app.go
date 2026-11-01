// Package app holds the use cases every adapter calls.
//
// The CLI is the only adapter in Phase 1; the HTTP shell in Phase 4 calls these
// same methods. Nothing here knows about terminals, flags, or HTTP.
package app

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"github.com/sean5446/smb-sync/internal/config"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/diff"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/localfs"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
	"github.com/sean5446/smb-sync/internal/smb"
	"github.com/sean5446/smb-sync/internal/state"
	"github.com/sean5446/smb-sync/internal/transfer"
)

// Credentials resolves a password for a connection.
//
// Phase 1 reads from the environment or stdin. Phase 3 adds the OS keyring
// behind this same interface, so no caller changes.
type Credentials interface {
	Password(conn core.Connection) (string, error)
}

type App struct {
	Cfg      *config.File
	DB       *state.DB
	Creds    Credentials
	Timeouts core.Timeouts
	Sink     events.Sink
	Workers  int
}

func New(cfg *config.File, db *state.DB, creds Credentials) *App {
	return &App{
		Cfg:      cfg,
		DB:       db,
		Creds:    creds,
		Timeouts: core.DefaultTimeouts(),
		Sink:     events.Discard,
	}
}

// TestConnection dials a server and enumerates its shares.
func (a *App) TestConnection(ctx context.Context, name string) ([]smb.ShareInfo, error) {
	conn, err := a.Cfg.Connection(name)
	if err != nil {
		return nil, err
	}
	return a.ListShares(ctx, conn)
}

// ListShares enumerates shares on a connection.
func (a *App) ListShares(ctx context.Context, conn core.Connection) ([]smb.ShareInfo, error) {
	client, err := a.dial(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.ListShares(ctx)
}

func (a *App) dial(ctx context.Context, conn core.Connection) (*smb.Client, error) {
	var password string
	if !conn.Anonymous {
		p, err := a.Creds.Password(conn)
		if err != nil {
			return nil, err
		}
		password = p
	}
	return smb.Connect(ctx, conn, password, a.Timeouts)
}

// ScanResult pairs the two sides of one mapping's scan.
type ScanResult struct {
	Mapping core.Mapping `json:"mapping"`
	Local   *scan.Result `json:"local"`
	Remote  *scan.Result `json:"remote"`
}

// Scan walks both sides of a mapping, optionally scoped to a subtree.
//
// The two sides run concurrently because they are independent and one is
// usually far slower than the other. A failure on either side fails the scan:
// treating an unreachable remote as "empty" would classify the entire library
// as new.
func (a *App) Scan(ctx context.Context, mappingID int, subpath string) (*ScanResult, error) {
	m, err := a.Cfg.Mapping(mappingID)
	if err != nil {
		return nil, err
	}

	localLister, err := a.openEndpoint(ctx, m.Local)
	if err != nil {
		return nil, fmt.Errorf("local endpoint: %w", err)
	}
	defer localLister.Close()

	remoteLister, err := a.openEndpoint(ctx, m.Remote)
	if err != nil {
		return nil, fmt.Errorf("remote endpoint: %w", err)
	}
	defer remoteLister.Close()

	n := match.New(m.Policy())
	opts := scan.Options{
		Timeouts:       a.Timeouts,
		Workers:        a.Workers,
		Excludes:       append(append([]string{}, scan.DefaultExcludes...), m.Excludes...),
		FollowSymlinks: m.FollowSymlinks,
		Target:         match.TargetForGOOS(runtime.GOOS),
		Subpath:        subpath,
	}

	type out struct {
		res *scan.Result
		err error
	}
	lch := make(chan out, 1)
	rch := make(chan out, 1)

	go func() {
		r, err := scan.Walk(ctx, localLister, n, opts, a.Sink, core.SideLocal)
		lch <- out{r, err}
	}()
	go func() {
		r, err := scan.Walk(ctx, remoteLister, n, opts, a.Sink, core.SideRemote)
		rch <- out{r, err}
	}()

	l, r := <-lch, <-rch
	if l.err != nil {
		return nil, fmt.Errorf("scanning local %s: %w", localLister.Describe(), l.err)
	}
	if r.err != nil {
		return nil, fmt.Errorf("scanning remote %s: %w", remoteLister.Describe(), r.err)
	}
	return &ScanResult{Mapping: m, Local: l.res, Remote: r.res}, nil
}

// Diff scans both sides and classifies the result against the baseline.
//
// The baseline and the stored resolutions are loaded with the *same* scope as
// the scan. That is a correctness requirement, not an optimization: a scan of
// one folder compared against the whole baseline would see every path outside
// that folder as missing from both sides and report the rest of the library as
// deleted.
func (a *App) Diff(ctx context.Context, mappingID int, subpath string, opts diff.Options) (*ScanResult, *diff.Result, error) {
	sr, err := a.Scan(ctx, mappingID, subpath)
	if err != nil {
		return nil, nil, err
	}

	m := sr.Mapping
	opts.PropagateDeletes = m.PropagateDeletes

	if a.DB != nil {
		baseline, err := a.DB.LoadBaseline(ctx, mappingID, subpath)
		if err != nil {
			return nil, nil, fmt.Errorf("loading baseline: %w", err)
		}
		// An empty map still means "a baseline exists and this subtree has no
		// rows"; nil means none was ever recorded. The classifier distinguishes
		// them, so only substitute when the mapping genuinely has no baseline.
		count, err := a.DB.BaselineCount(ctx, mappingID)
		if err != nil {
			return nil, nil, err
		}
		if count > 0 {
			opts.Baseline = baseline
		}

		res, err := a.DB.LoadResolutions(ctx, mappingID, subpath)
		if err != nil {
			return nil, nil, fmt.Errorf("loading resolutions: %w", err)
		}
		opts.Resolutions = res
	}

	return sr, diff.Compare(sr.Local, sr.Remote, opts), nil
}

// Plan scans, classifies, builds an ordered plan, and persists it.
func (a *App) Plan(ctx context.Context, mappingID int, subpath string, opts diff.Options) (*diff.Result, *core.Plan, error) {
	_, res, err := a.Diff(ctx, mappingID, subpath, opts)
	if err != nil {
		return nil, nil, err
	}
	p := diff.BuildPlan(mappingID, subpath, res)
	if a.DB != nil {
		if err := a.DB.SavePlan(ctx, p); err != nil {
			return res, nil, fmt.Errorf("saving plan: %w", err)
		}
	}
	return res, p, nil
}

// AdoptBaselineResult reports what an adoption recorded and what it refused.
type AdoptBaselineResult struct {
	Adopted int `json:"adopted"`
	// Differing are paths present on both sides but not identical. They are
	// never adopted: recording them as "in sync" would tell a later run that
	// whichever side changed next is the only change, and the other side's
	// content would be overwritten without ever being shown as a conflict.
	Differing int `json:"differing"`
	// OneSided are paths on only one side. They stay un-adopted so the next
	// sync still sees them as additions to copy.
	OneSided int `json:"one_sided"`
}

// AdoptBaseline records two already-aligned sides as being in sync, without
// transferring anything.
//
// This is how an existing library gets its first baseline. Only paths that are
// genuinely identical on both sides are adopted; everything else is left for a
// normal sync to handle.
func (a *App) AdoptBaseline(ctx context.Context, mappingID int, subpath string) (*AdoptBaselineResult, error) {
	if a.DB == nil {
		return nil, fmt.Errorf("no database")
	}
	sr, res, err := a.Diff(ctx, mappingID, subpath, diff.Options{IncludeSame: true})
	if err != nil {
		return nil, err
	}
	_ = sr

	now := time.Now().UnixNano()
	out := &AdoptBaselineResult{}
	var entries []core.BaselineEntry

	for _, row := range res.Rows {
		switch {
		case row.Local == nil || row.Remote == nil:
			out.OneSided++
			continue
		case row.Status != core.StatusSame:
			out.Differing++
			continue
		}
		entries = append(entries, core.BaselineEntry{
			MatchKey:          row.MatchKey,
			LocalDisplayPath:  row.Local.DisplayPath,
			LocalKind:         row.Local.Kind,
			LocalSize:         row.Local.Size,
			LocalMTimeNS:      row.Local.MTimeNS,
			RemoteDisplayPath: row.Remote.DisplayPath,
			RemoteKind:        row.Remote.Kind,
			RemoteSize:        row.Remote.Size,
			RemoteMTimeNS:     row.Remote.MTimeNS,
			SyncedAt:          now,
		})
		out.Adopted++
	}

	if err := a.DB.PutBaseline(ctx, mappingID, entries); err != nil {
		return nil, err
	}
	// Paths the baseline still lists but neither side has were deleted
	// independently on both; drop them so they stop being reconsidered.
	if len(res.Stale) > 0 {
		if err := a.DB.DeleteBaseline(ctx, mappingID, res.Stale); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// openEndpoint turns an endpoint into a lister, whichever kind it is.
func (a *App) openEndpoint(ctx context.Context, ep core.Endpoint) (core.Store, error) {
	switch ep.Kind {
	case core.EndpointLocal:
		l, err := localfs.Open(ep.Root)
		if err != nil {
			return nil, err
		}
		// A mapping is bound to a volume, not a path string. If the recorded
		// volume is not here, refuse rather than diffing whatever took its place.
		if err := l.VerifyVolume(ep.VolumeID); err != nil {
			return nil, err
		}
		return l, nil

	case core.EndpointSMB:
		conn, err := a.Cfg.Connection(ep.Connection)
		if err != nil {
			return nil, err
		}
		client, err := a.dial(ctx, conn)
		if err != nil {
			return nil, err
		}
		share, err := client.Mount(ctx, ep.Share, ep.Subpath)
		if err != nil {
			client.Close()
			return nil, err
		}
		return &closer{Store: share, also: client.Close}, nil

	default:
		return nil, fmt.Errorf("unknown endpoint kind %q", ep.Kind)
	}
}

// closer ties a share's lifetime to its session.
type closer struct {
	core.Store
	also func() error
}

func (c *closer) Close() error {
	err := c.Store.Close()
	if cerr := c.also(); err == nil {
		err = cerr
	}
	return err
}

// RemoteFreeSpace reports total and available bytes on a mapping's SMB side.
//
// The Phase 3 transfer engine refuses to touch a destination without this
// check, so the capability is exercised from Phase 1 onward rather than
// discovered to be missing later. The fork exists partly because upstream
// reported these numbers wrongly, which is reason enough to verify it against a
// real server.
func (a *App) RemoteFreeSpace(ctx context.Context, mappingID int) (total, free uint64, err error) {
	m, err := a.Cfg.Mapping(mappingID)
	if err != nil {
		return 0, 0, err
	}
	if m.Remote.Kind != core.EndpointSMB {
		return 0, 0, fmt.Errorf("mapping %d has no SMB side", mappingID)
	}
	l, err := a.openEndpoint(ctx, m.Remote)
	if err != nil {
		return 0, 0, err
	}
	defer l.Close()

	c, ok := l.(*closer)
	if !ok {
		return l.Statfs(ctx)
	}
	return c.Store.Statfs(ctx)
}

// SyncOptions controls an apply run.
type SyncOptions struct {
	Subpath string
	DryRun  bool
	Verify  bool
	// Renames enables user-confirmed move detection.
	Renames bool
	// Only narrows the run to the actions the user picked. An empty slice
	// means the whole plan; a non-empty one is checked against the plan that
	// is actually about to run, so a selection cannot be applied to a file
	// that changed meaning since it was chosen.
	Only []core.SelectedAction
	// Confirm is called with the plan, and with how a narrowed run resolved,
	// before anything is applied. Returning false aborts. A nil Confirm means
	// proceed, which callers use only after the user has already approved.
	//
	// The report is passed here rather than only returned at the end because
	// "two of the six files you picked no longer apply" is something to say
	// before the user approves, not after the run.
	Confirm func(*core.Plan, *diff.SelectionReport) bool
}

// SyncResult is everything a caller needs to report an apply run.
type SyncResult struct {
	Plan     *core.Plan               `json:"plan"`
	Diff     *diff.Result             `json:"-"`
	Recovery *transfer.RecoveryReport `json:"recovery,omitempty"`
	// Selection reports how a narrowed run resolved against the fresh plan.
	Selection *diff.SelectionReport `json:"selection,omitempty"`
	Report    *transfer.Report      `json:"report,omitempty"`
	Aborted   bool                  `json:"aborted,omitempty"`
}

// Sync scans, plans, and applies, under a lock and after recovery.
//
// The order is deliberate. Recovery runs first because an interrupted previous
// run may have left a file mid-replace, and planning against that state would
// produce nonsense. The lock is taken before either, because two processes
// doing this to one mapping would interleave staging sequences on the same
// files.
func (a *App) Sync(ctx context.Context, mappingID int, opts SyncOptions) (*SyncResult, error) {
	m, err := a.Cfg.Mapping(mappingID)
	if err != nil {
		return nil, err
	}

	local, remote, closeAll, err := a.openBoth(ctx, m)
	if err != nil {
		return nil, err
	}
	defer closeAll()

	lock, err := a.DB.AcquireLock(ctx, mappingID, "sync-"+time.Now().UTC().Format("150405"))
	if err != nil {
		return nil, err
	}
	defer lock.Release()

	out := &SyncResult{}

	rec := &transfer.Recovery{MappingID: mappingID, Local: local, Remote: remote, DB: a.DB}
	recRep, err := rec.Run(ctx)
	if err != nil {
		return nil, fmt.Errorf("recovering interrupted operations: %w", err)
	}
	if !recRep.Empty() {
		out.Recovery = recRep
	}

	dopts := diff.Options{}
	_, res, err := a.Diff(ctx, mappingID, opts.Subpath, dopts)
	if err != nil {
		return nil, err
	}
	if opts.Renames {
		diff.DetectRenames(res, diff.DefaultRenameOptions())
	}
	out.Diff = res

	p := diff.BuildPlan(mappingID, opts.Subpath, res)
	// Narrowing happens before the plan is saved and before it is shown for
	// approval, so the plan on record, the plan the user approves, and the plan
	// that executes are all the same object.
	if len(opts.Only) > 0 {
		var rep *diff.SelectionReport
		p, rep = diff.SelectPlan(p, opts.Only)
		out.Selection = rep
	}
	if err := a.DB.SavePlan(ctx, p); err != nil {
		return nil, fmt.Errorf("saving plan: %w", err)
	}
	out.Plan = p

	if opts.Confirm != nil && !opts.Confirm(p, out.Selection) {
		out.Aborted = true
		return out, nil
	}

	eng := &transfer.Engine{
		MappingID: mappingID, Local: local, Remote: remote, DB: a.DB,
		Sink: a.Sink, Timeouts: a.Timeouts, Verify: opts.Verify, DryRun: opts.DryRun,
	}
	rep, err := eng.Apply(ctx, p)
	out.Report = rep
	if err != nil {
		return out, err
	}
	return out, nil
}

// Recover reconciles interrupted operations without syncing anything.
func (a *App) Recover(ctx context.Context, mappingID int) (*transfer.RecoveryReport, error) {
	m, err := a.Cfg.Mapping(mappingID)
	if err != nil {
		return nil, err
	}
	local, remote, closeAll, err := a.openBoth(ctx, m)
	if err != nil {
		return nil, err
	}
	defer closeAll()

	lock, err := a.DB.AcquireLock(ctx, mappingID, "recover")
	if err != nil {
		return nil, err
	}
	defer lock.Release()

	rec := &transfer.Recovery{MappingID: mappingID, Local: local, Remote: remote, DB: a.DB}
	return rec.Run(ctx)
}

// Undo restores one journalled deletion from the trash.
func (a *App) Undo(ctx context.Context, journalID int64) (*state.JournalEntry, error) {
	entry, err := a.DB.GetJournal(ctx, journalID)
	if err != nil {
		return nil, fmt.Errorf("%w: journal entry %d", core.ErrNotFound, journalID)
	}
	if entry.Status != state.JournalTrashed {
		return nil, fmt.Errorf("journal entry %d is %q; only trashed deletions can be undone",
			journalID, entry.Status)
	}

	m, err := a.Cfg.Mapping(entry.MappingID)
	if err != nil {
		return nil, err
	}
	local, remote, closeAll, err := a.openBoth(ctx, m)
	if err != nil {
		return nil, err
	}
	defer closeAll()

	lock, err := a.DB.AcquireLock(ctx, entry.MappingID, "undo")
	if err != nil {
		return nil, err
	}
	defer lock.Release()

	dst := remote
	if core.Action(entry.Action) == core.ActionDeleteLocal {
		dst = local
	}
	if err := transfer.Restore(ctx, dst, *entry); err != nil {
		return nil, err
	}
	return entry, nil
}

// openBoth opens both sides and returns a single cleanup.
func (a *App) openBoth(ctx context.Context, m core.Mapping) (local, remote core.Store, closeAll func(), err error) {
	local, err = a.openEndpoint(ctx, m.Local)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("local endpoint: %w", err)
	}
	remote, err = a.openEndpoint(ctx, m.Remote)
	if err != nil {
		local.Close()
		return nil, nil, nil, fmt.Errorf("remote endpoint: %w", err)
	}
	return local, remote, func() { local.Close(); remote.Close() }, nil
}

// OpenSMB mounts a share for browsing, with the session tied to the returned
// store's lifetime.
//
// The folder picker in the UI needs to list directories on a share that is not
// part of any mapping yet, which is the one case openEndpoint cannot serve
// because there is no endpoint to describe.
func (a *App) OpenSMB(ctx context.Context, conn core.Connection, share string) (core.Store, error) {
	client, err := a.dial(ctx, conn)
	if err != nil {
		return nil, err
	}
	s, err := client.Mount(ctx, share, "")
	if err != nil {
		client.Close()
		return nil, err
	}
	return &closer{Store: s, also: client.Close}, nil
}
