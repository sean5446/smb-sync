package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/diff"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/platform"
	"github.com/sean5446/smb-sync/internal/state"
)

func cmdConfigPath(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	fmt.Println(e.cfg.Path())
	return ExitOK
}

func cmdConnectionsList(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, e.cfg.Connections))
	}
	if len(e.cfg.Connections) == 0 {
		fmt.Println("No connections. Add one with: syncctl connections add --name nas --host 192.168.1.10 --user youruser")
		return ExitOK
	}
	for _, c := range e.cfg.Connections {
		auth := c.Username
		if c.Anonymous {
			auth = "(anonymous)"
		}
		fmt.Printf("%-12s %s:%d  %s\n", c.Name, c.Host, c.Port, auth)
	}
	return ExitOK
}

func cmdConnectionsAdd(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var c core.Connection
	fs.StringVar(&c.Name, "name", "", "short name for this connection")
	fs.StringVar(&c.Host, "host", "", "server hostname or IP")
	fs.IntVar(&c.Port, "port", 445, "SMB port")
	fs.StringVar(&c.Username, "user", "", "username")
	fs.StringVar(&c.Domain, "domain", "", "domain or workgroup")
	fs.BoolVar(&c.Anonymous, "anonymous", false, "connect without credentials")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if c.Name == "" || c.Host == "" {
		return fail(usageErr{errors.New("--name and --host are required")})
	}
	if err := e.cfg.AddConnection(c); err != nil {
		return fail(err)
	}
	if err := e.cfg.Save(); err != nil {
		return fail(err)
	}
	fmt.Printf("Saved connection %q -> %s:%d\n", c.Name, c.Host, c.Port)
	return ExitOK
}

func cmdConnectionsTest(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	name := fs.String("name", "", "connection name")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *name == "" {
		return fail(usageErr{errors.New("--name is required")})
	}
	shares, err := e.app.TestConnection(ctx, *name)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("OK: connected to %q, %d shares visible\n", *name, len(shares))
	return ExitOK
}

func cmdSharesList(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	name := fs.String("connection", "", "connection name")
	all := fs.Bool("all", false, "include admin and IPC shares")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *name == "" {
		return fail(usageErr{errors.New("--connection is required")})
	}
	conn, err := e.cfg.Connection(*name)
	if err != nil {
		return fail(err)
	}
	shares, err := e.app.ListShares(ctx, conn)
	if err != nil {
		return fail(err)
	}
	// Admin and IPC shares are filtered on the server-reported type flag, not by
	// guessing from the name, so a real share like "!programs" is never hidden.
	visible := shares[:0:0]
	for _, s := range shares {
		if !*all && s.Special {
			continue
		}
		visible = append(visible, s)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, visible))
	}
	for _, s := range visible {
		kind := s.Type
		if s.Special {
			kind += " (special)"
		}
		fmt.Printf("%-16s %-14s %s\n", s.Name, kind, s.Comment)
	}
	return ExitOK
}

func cmdMappingsList(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, e.cfg.Mappings))
	}
	if len(e.cfg.Mappings) == 0 {
		fmt.Println("No mappings. Add one with: syncctl mappings add --local /path --connection nas --share Video")
		return ExitOK
	}
	for _, m := range e.cfg.Mappings {
		fmt.Printf("%d  %-14s %s  <->  %s  [case=%s]\n",
			m.ID, m.Name, describeEndpoint(m.Local), describeEndpoint(m.Remote), m.Policy())
	}
	return ExitOK
}

func describeEndpoint(ep core.Endpoint) string {
	if ep.Kind == core.EndpointLocal {
		return ep.Root
	}
	s := "smb://" + ep.Connection + "/" + ep.Share
	if ep.Subpath != "" {
		s += "/" + ep.Subpath
	}
	return s
}

func cmdMappingsAdd(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		name        = fs.String("name", "", "name for this mapping")
		local       = fs.String("local", "", "local root directory")
		connection  = fs.String("connection", "", "connection name (for an SMB far side)")
		share       = fs.String("share", "", "share name (for an SMB far side)")
		subpath     = fs.String("subpath", "", "subdirectory within the share")
		remoteLocal = fs.String("remote-local", "", "far side as a second local path, for local-to-local sync")
		casePolicy  = fs.String("case", "fold", "case policy: fold or sensitive")
		propDeletes = fs.Bool("propagate-deletes", false,
			"propagate deletions to the other side (off by default)")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *local == "" {
		return fail(usageErr{errors.New("--local is required")})
	}
	if (*share == "") == (*remoteLocal == "") {
		return fail(usageErr{errors.New("give exactly one far side: --share (with --connection) or --remote-local")})
	}
	policy := core.CasePolicy(*casePolicy)
	if policy != core.CaseFold && policy != core.CaseSensitive {
		return fail(usageErr{fmt.Errorf("--case must be fold or sensitive, got %q", *casePolicy)})
	}

	localEP, err := localEndpoint(*local)
	if err != nil {
		return fail(err)
	}

	var remoteEP core.Endpoint
	if *remoteLocal != "" {
		remoteEP, err = localEndpoint(*remoteLocal)
		if err != nil {
			return fail(err)
		}
	} else {
		if *connection == "" {
			return fail(usageErr{errors.New("--connection is required with --share")})
		}
		if _, err := e.cfg.Connection(*connection); err != nil {
			return fail(err)
		}
		remoteEP = core.Endpoint{
			Kind:       core.EndpointSMB,
			Connection: *connection,
			Share:      *share,
			Subpath:    match.CleanUserPath(*subpath),
		}
	}

	if *name == "" {
		*name = *share
		if *name == "" {
			*name = "local-local"
		}
	}

	m, err := e.cfg.AddMapping(core.Mapping{
		Name: *name, Local: localEP, Remote: remoteEP, CasePolicy: policy,
		PropagateDeletes: *propDeletes,
	})
	if err != nil {
		return fail(err)
	}
	if err := e.cfg.Save(); err != nil {
		return fail(err)
	}
	fmt.Printf("Saved mapping %d: %s <-> %s\n", m.ID, describeEndpoint(m.Local), describeEndpoint(m.Remote))
	if m.PropagateDeletes {
		fmt.Println("Deletion propagation is ON: a file deleted on one side will be deleted on the other.")
	}
	if localEP.VolumeID == "" {
		fmt.Fprintln(os.Stderr, "warning: could not identify the volume for the local root; the mapping is bound to the path only")
	}
	return ExitOK
}

// localEndpoint records the volume identity alongside the path, so the mapping
// survives a drive letter or mount point changing.
func localEndpoint(root string) (core.Endpoint, error) {
	abs, err := absPath(root)
	if err != nil {
		return core.Endpoint{}, err
	}
	if fi, err := os.Stat(abs); err != nil {
		return core.Endpoint{}, err
	} else if !fi.IsDir() {
		return core.Endpoint{}, fmt.Errorf("%s is not a directory", abs)
	}
	// A volume we cannot identify is recorded as empty, which VerifyVolume
	// treats as "unchecked" rather than "matches".
	vol, _ := platform.VolumeID(abs)
	return core.Endpoint{Kind: core.EndpointLocal, Root: abs, VolumeID: vol}, nil
}

func cmdScan(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	mappingID := fs.Int("mapping", 0, "mapping id")
	subpath := fs.String("path", "", "scope the scan to this folder within the mapping")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}
	res, err := e.app.Scan(ctx, *mappingID, *subpath)
	if err != nil {
		return fail(err)
	}
	if e.g.format == FormatJSON {
		return failIf(writeJSON(os.Stdout, res))
	}
	if e.g.format == FormatNDJSON {
		return ExitOK // events were already streamed
	}
	printScanHuman(os.Stdout, res.Local, "local ")
	printScanHuman(os.Stdout, res.Remote, "remote")
	return ExitOK
}

func cmdDiff(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID = fs.Int("mapping", 0, "mapping id")
		subpath   = fs.String("path", "", "scope the comparison to this folder")
		check     = fs.Bool("check", false, "exit 3 if differences are found")
		showSame  = fs.Bool("show-same", false, "include unchanged entries")
		statuses  = fs.String("status", "", "comma-separated statuses to show")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}

	filter := map[core.Status]bool{}
	for _, s := range strings.Split(*statuses, ",") {
		if s = strings.TrimSpace(s); s != "" {
			filter[core.Status(s)] = true
		}
	}

	_, res, err := e.app.Diff(ctx, *mappingID, *subpath, diff.Options{IncludeSame: *showSame})
	if err != nil {
		return fail(err)
	}

	if len(filter) > 0 {
		kept := res.Rows[:0]
		for _, row := range res.Rows {
			if filter[row.Status] {
				kept = append(kept, row)
			}
		}
		res.Rows = kept
	}

	switch e.g.format {
	case FormatJSON:
		if code := failIf(writeJSON(os.Stdout, res)); code != ExitOK {
			return code
		}
	case FormatNDJSON:
		enc := newLineWriter(os.Stdout)
		for _, row := range res.Rows {
			if err := enc.Encode(row); err != nil {
				return fail(err)
			}
		}
	default:
		printDiffHuman(os.Stdout, res)
	}

	if *check && res.Differences {
		return ExitDifferences
	}
	return ExitOK
}

func cmdDoctor(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	ok := true
	fmt.Printf("platform:    %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Printf("filename rules: %s\n", targetName(match.TargetForGOOS(runtime.GOOS)))
	fmt.Printf("config:      %s\n", e.cfg.Path())
	fmt.Printf("database:    %s (%s, schema v%d)\n", e.db.Path(),
		humanBytes(e.db.FileSize()), dbVersion(ctx, e.db))
	fmt.Printf("connections: %d\n", len(e.cfg.Connections))
	fmt.Printf("mappings:    %d\n", len(e.cfg.Mappings))

	for _, m := range e.cfg.Mappings {
		n, err := e.db.BaselineCount(ctx, m.ID)
		if err != nil {
			fmt.Printf("  mapping %d baseline: ERROR (%v)\n", m.ID, err)
			ok = false
			continue
		}
		if n == 0 {
			fmt.Printf("  mapping %d baseline: none (deletions cannot be detected yet)\n", m.ID)
		} else {
			fmt.Printf("  mapping %d baseline: %d paths\n", m.ID, n)
		}
	}

	// A baseline whose mapping no longer exists is dead weight and a sign the
	// config and database have drifted apart.
	if ids, err := e.db.MappingIDs(ctx); err == nil {
		for _, id := range ids {
			if _, err := e.cfg.Mapping(id); err != nil {
				fmt.Printf("  orphaned baseline for mapping %d (no such mapping in config)\n", id)
			}
		}
	}

	for _, m := range e.cfg.Mappings {
		for _, ep := range []core.Endpoint{m.Local, m.Remote} {
			if ep.Kind != core.EndpointLocal {
				continue
			}
			status := "ok"
			if _, err := os.Stat(ep.Root); err != nil {
				status, ok = "MISSING", false
			} else if ep.VolumeID != "" {
				got, _ := platform.VolumeID(ep.Root)
				if got != ep.VolumeID {
					status, ok = "WRONG VOLUME", false
				}
			}
			fmt.Printf("  mapping %d local %s: %s\n", m.ID, ep.Root, status)
		}
	}

	for _, c := range e.cfg.Connections {
		shares, err := e.app.ListShares(ctx, c)
		if err != nil {
			fmt.Printf("  connection %s: FAILED (%v)\n", c.Name, err)
			ok = false
			continue
		}
		fmt.Printf("  connection %s: ok, %d shares\n", c.Name, len(shares))
	}

	// Free space is reported here because the Phase 3 transfer engine refuses to
	// start without it. Proving it works against the real server now means that
	// dependency is verified before anything is built on top of it.
	for _, m := range e.cfg.Mappings {
		if m.Remote.Kind != core.EndpointSMB {
			continue
		}
		total, free, err := e.app.RemoteFreeSpace(ctx, m.ID)
		if err != nil {
			fmt.Printf("  mapping %d free space: UNAVAILABLE (%v)\n", m.ID, err)
			ok = false
			continue
		}
		fmt.Printf("  mapping %d free space: %s free of %s on %s\n",
			m.ID, humanBytes(int64(free)), humanBytes(int64(total)), describeEndpoint(m.Remote))
	}

	if !ok {
		return ExitError
	}
	return ExitOK
}

func dbVersion(ctx context.Context, db *state.DB) int {
	v, err := db.Version(ctx)
	if err != nil {
		return 0
	}
	return v
}

func targetName(t match.Target) string {
	if t == match.TargetWindows {
		return "windows"
	}
	return "posix"
}

func failIf(err error) int {
	if err != nil {
		return fail(err)
	}
	return ExitOK
}

func cmdPlan(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID = fs.Int("mapping", 0, "mapping id")
		subpath   = fs.String("path", "", "scope the plan to this folder")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}

	res, p, err := e.app.Plan(ctx, *mappingID, *subpath, diff.Options{})
	if err != nil {
		return fail(err)
	}

	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, p))
	}
	printPlanHuman(os.Stdout, p, res)
	return ExitOK
}

func cmdBaselineShow(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	mappingID := fs.Int("mapping", 0, "mapping id")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}
	n, err := e.db.BaselineCount(ctx, *mappingID)
	if err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, map[string]any{"mapping_id": *mappingID, "paths": n}))
	}
	if n == 0 {
		fmt.Printf("Mapping %d has no baseline.\n", *mappingID)
		fmt.Println("Without one, a file on only one side is treated as an addition and")
		fmt.Println("deletions cannot be detected at all. If both sides are already aligned,")
		fmt.Printf("record that with: syncctl baseline adopt --mapping %d\n", *mappingID)
		return ExitOK
	}
	fmt.Printf("Mapping %d baseline: %d paths\n", *mappingID, n)
	return ExitOK
}

func cmdBaselineAdopt(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID = fs.Int("mapping", 0, "mapping id")
		subpath   = fs.String("path", "", "scope the adoption to this folder")
		yes       = fs.Bool("yes", false, "skip the confirmation prompt")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}

	if !*yes && !e.g.noInput {
		fmt.Fprintln(os.Stderr, "Adopting records the two sides as already in sync.")
		fmt.Fprintln(os.Stderr, "Only paths that are identical on both sides are recorded;")
		fmt.Fprintln(os.Stderr, "anything that differs is left for a normal sync to handle.")
		if readLine("Continue? [y/N]: ") != "y" {
			fmt.Fprintln(os.Stderr, "cancelled")
			return ExitCancelled
		}
	}

	res, err := e.app.AdoptBaseline(ctx, *mappingID, *subpath)
	if err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, res))
	}
	fmt.Printf("Adopted %s as in sync.\n", plural(res.Adopted, "path", "paths"))
	if res.Differing > 0 {
		fmt.Printf("%s on both sides but %s; not adopted, so %s visible as %s.\n",
			plural(res.Differing, "path exists", "paths exist"),
			pick(res.Differing, "differs", "differ"),
			pick(res.Differing, "it stays", "they stay"),
			pick(res.Differing, "a conflict", "conflicts"))
	}
	if res.OneSided > 0 {
		fmt.Printf("%s on only one side; not adopted, so %s %s to copy.\n",
			plural(res.OneSided, "path exists", "paths exist"),
			pick(res.OneSided, "it remains an", "they remain"),
			pick(res.OneSided, "addition", "additions"))
	}
	return ExitOK
}

func cmdBaselineClear(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID = fs.Int("mapping", 0, "mapping id")
		yes       = fs.Bool("yes", false, "skip the confirmation prompt")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}
	n, err := e.db.BaselineCount(ctx, *mappingID)
	if err != nil {
		return fail(err)
	}

	// Quietly destructive: afterwards nothing can tell a deletion from an
	// addition, so the next sync may re-copy files the user deleted on purpose.
	if !*yes {
		if e.g.noInput {
			return fail(usageErr{errors.New("clearing a baseline needs --yes when input is disabled")})
		}
		fmt.Fprintf(os.Stderr, "This discards %d baseline paths for mapping %d.\n", n, *mappingID)
		fmt.Fprintln(os.Stderr, "Afterwards deletions can no longer be distinguished from additions.")
		if readLine("Type 'clear' to confirm: ") != "clear" {
			fmt.Fprintln(os.Stderr, "cancelled")
			return ExitCancelled
		}
	}
	if err := e.db.ClearBaseline(ctx, *mappingID); err != nil {
		return fail(err)
	}
	fmt.Printf("Cleared %d baseline paths for mapping %d.\n", n, *mappingID)
	return ExitOK
}

func cmdConflictsList(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	mappingID := fs.Int("mapping", 0, "mapping id")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}
	res, err := e.db.LoadResolutions(ctx, *mappingID, "")
	if err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, res))
	}
	if len(res) == 0 {
		fmt.Println("No stored resolutions.")
		return ExitOK
	}
	keys := make([]string, 0, len(res))
	for k := range res {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%-16s %s\n", res[k].Resolution, k)
	}
	return ExitOK
}

func cmdConflictsSet(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID  = fs.Int("mapping", 0, "mapping id")
		path       = fs.String("path", "", "the path to resolve")
		resolution = fs.String("resolution", "", "prefer_local, prefer_remote, or skip")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 || *path == "" || *resolution == "" {
		return fail(usageErr{errors.New("--mapping, --path, and --resolution are required")})
	}
	res := core.Resolution(*resolution)
	switch res {
	case core.ResolvePreferLocal, core.ResolvePreferRemote, core.ResolveSkip:
	default:
		return fail(usageErr{fmt.Errorf("--resolution must be prefer_local, prefer_remote, or skip, got %q", *resolution)})
	}

	m, err := e.cfg.Mapping(*mappingID)
	if err != nil {
		return fail(err)
	}

	// Scope the scan to the path being resolved: recording the choice requires
	// knowing the current state of both sides, and scanning the whole mapping
	// to resolve one file would be absurd.
	parent := parentOf(*path)
	_, d, err := e.app.Diff(ctx, *mappingID, parent, diff.Options{IncludeSame: true})
	if err != nil {
		return fail(err)
	}

	key := match.New(m.Policy()).Key(*path)
	var row *core.Diff
	for i := range d.Rows {
		if d.Rows[i].MatchKey == key {
			row = &d.Rows[i]
			break
		}
	}
	if row == nil {
		return fail(fmt.Errorf("%w: %q in mapping %d", core.ErrNotFound, *path, *mappingID))
	}

	rec := core.NewResolutionRecord(key, res, row.Local, row.Remote)
	if err := e.db.PutResolution(ctx, *mappingID, rec); err != nil {
		return fail(err)
	}
	fmt.Printf("Recorded %s for %s.\n", res, *path)
	fmt.Println("It applies only while both sides stay as they are now; any change re-opens the conflict.")
	return ExitOK
}

// parentOf returns the containing folder of a relative path, or "" at the root.
func parentOf(p string) string {
	p = match.Clean(p)
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return ""
}

func cmdSync(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID = fs.Int("mapping", 0, "mapping id")
		subpath   = fs.String("path", "", "scope the sync to this folder")
		apply     = fs.Bool("apply", false, "actually perform the operations")
		dryRun    = fs.Bool("dry-run", false, "show what would happen and change nothing")
		yes       = fs.Bool("yes", false, "skip the confirmation prompt")
		verify    = fs.Bool("verify", false, "re-read and hash each file after copying")
		renames   = fs.Bool("renames", false, "detect moves instead of re-copying them")
		onlyFrom  = fs.String("only-from", "",
			"apply only the paths listed in this file, one per line; - reads stdin")
	)
	var only multiFlag
	fs.Var(&only, "only", "apply only this path (repeatable)")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}
	if *onlyFrom != "" {
		paths, err := readPathList(*onlyFrom)
		if err != nil {
			return fail(err)
		}
		only = append(only, paths...)
	}
	// Dry run is the default. Changing data requires saying so.
	if !*apply {
		*dryRun = true
	}

	opts := app.SyncOptions{
		Subpath: *subpath, DryRun: *dryRun, Verify: *verify, Renames: *renames,
	}
	if len(only) > 0 {
		m, err := e.cfg.Mapping(*mappingID)
		if err != nil {
			return fail(err)
		}
		// Paths are given the way the user sees them; the plan is keyed on the
		// normalized form, so fold them here with the mapping's own policy.
		n := match.New(m.Policy())
		for _, path := range only {
			opts.Only = append(opts.Only, core.SelectedAction{
				MatchKey: n.Key(path), Display: path,
			})
		}
	}

	if !*dryRun && !*yes {
		if e.g.noInput {
			return fail(usageErr{errors.New("--apply needs --yes when input is disabled")})
		}
		opts.Confirm = func(p *core.Plan, sel *diff.SelectionReport) bool {
			printPlanHuman(os.Stderr, p, nil)
			printSelectionHuman(os.Stderr, sel)
			if p.Summary.Operations() == 0 {
				return false
			}
			// Name the destructive part separately. Copies are recoverable;
			// deletions are the thing worth pausing over, even though they go
			// to the trash.
			if n := p.Summary.DeleteLocal + p.Summary.DeleteRemote; n > 0 {
				fmt.Fprintf(os.Stderr, "\n%s will be moved to the trash.\n",
					plural(n, "file", "files"))
			}
			return readLine("\nApply this plan? [y/N]: ") == "y"
		}
	}

	res, err := e.app.Sync(ctx, *mappingID, opts)
	if err != nil {
		if res != nil && res.Recovery != nil {
			printRecoveryHuman(os.Stderr, res.Recovery)
		}
		return fail(err)
	}

	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, res))
	}

	if res.Recovery != nil {
		printRecoveryHuman(os.Stdout, res.Recovery)
	}
	if res.Selection != nil {
		printSelectionHuman(os.Stdout, res.Selection)
	}
	if res.Aborted {
		fmt.Println("Aborted. Nothing was changed.")
		return ExitCancelled
	}
	printApplyHuman(os.Stdout, res)
	if res.Report != nil && res.Report.Failed > 0 {
		return ExitError
	}
	return ExitOK
}

func cmdRecover(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	mappingID := fs.Int("mapping", 0, "mapping id")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *mappingID == 0 {
		return fail(usageErr{errors.New("--mapping is required")})
	}
	rep, err := e.app.Recover(ctx, *mappingID)
	if err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, rep))
	}
	if rep.Empty() {
		fmt.Println("Nothing to recover.")
		return ExitOK
	}
	printRecoveryHuman(os.Stdout, rep)
	if len(rep.Quarantined) > 0 {
		return ExitError
	}
	return ExitOK
}

func cmdJournal(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		mappingID = fs.Int("mapping", 0, "mapping id (0 for all)")
		limit     = fs.Int("limit", 50, "how many entries to show")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	rows, err := e.db.ListJournal(ctx, *mappingID, *limit)
	if err != nil {
		return fail(err)
	}
	if e.g.format != FormatHuman {
		return failIf(writeJSON(os.Stdout, rows))
	}
	if len(rows) == 0 {
		fmt.Println("No operations recorded yet.")
		return ExitOK
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tWHEN\tACTION\tSTATUS\tPATH")
	for _, r := range rows {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", r.ID,
			time.Unix(0, r.StartedAt).Format("2006-01-02 15:04"),
			r.Action, r.Status, r.DisplayPath)
	}
	tw.Flush()
	fmt.Println("\nUndo a deletion with: syncctl undo --id N")
	return ExitOK
}

func cmdUndo(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	id := fs.Int64("id", 0, "journal entry id")
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}
	if *id == 0 {
		return fail(usageErr{errors.New("--id is required")})
	}
	entry, err := e.app.Undo(ctx, *id)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("Restored %s from the trash.\n", entry.DisplayPath)
	return ExitOK
}
