// Package cli is the command-line adapter over the application services.
//
// Every user-visible operation must have a CLI equivalent: the CLI is the
// product in Phase 1 and stays a first-class peer of the UI afterwards.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/buildinfo"
	"github.com/sean5446/smb-sync/internal/config"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/smb"
	"github.com/sean5446/smb-sync/internal/state"
)

const usage = `syncctl - compare and sync local drives with SMB shares

Usage:
  syncctl <command> [flags]

Commands:
  connections list                 list configured connections
  connections add                  add or update a connection
  connections test                 dial a connection and list its shares
  shares list                      list shares on a connection
  mappings list                    list configured mappings
  mappings add                     add a mapping
  scan                             scan both sides of a mapping
  diff                             compare both sides of a mapping
  plan                             build and save an ordered sync plan
  sync                             apply a plan (dry run unless --apply)
                                   --only PATH / --only-from FILE narrows it
  recover                          reconcile an interrupted run
  journal                          show what has been done
  undo                             restore a deleted file from the trash
  baseline show                    show baseline status for a mapping
  baseline adopt                   record two aligned sides as in sync
  baseline clear                   discard a mapping's baseline
  conflicts list                   list stored conflict resolutions
  conflicts set                    resolve a conflicting path
  ui                               serve the browser UI on loopback
  doctor                           check config, connectivity, and platform
  config path                      print the config file location
  version                          print which build this is

Scan and compare commands accept --path to scope to one folder. Scanning costs
one round trip per directory, so scoping is the difference between seconds and
minutes on a large share.

Global flags:
  --config <path>    config file (default: per-user config dir)
  --db <path>        state database (default: per-user config dir)
  --output <fmt>     human, json, or ndjson (default: human)
  --workers <n>      concurrent directory workers (default: 16)
  --no-input         never prompt; fail instead
  --password-stdin   read the SMB password from stdin

Passwords are never accepted as command-line arguments. Use --password-stdin
or the SMB_PASS environment variable.
`

type globals struct {
	configPath string
	dbPath     string
	output     string
	workers    int
	noInput    bool
	pwStdin    bool
	format     Format
}

func defaultGlobals() globals {
	// workers 0 means "use the core default". Repeating the number here would
	// make the CLI silently shadow it, which is exactly what happened before:
	// the scanner's measured default of 16 was overridden by a stale 4.
	return globals{output: "human", workers: 0}
}

// register binds the global flags, using the already-parsed values as defaults.
//
// That is what lets a global flag appear on either side of the command word:
// `syncctl --config x diff` and `syncctl diff --config x` both work, which is
// what the usage text promises.
func (g *globals) register(fs *flag.FlagSet) {
	fs.StringVar(&g.configPath, "config", g.configPath, "config file path")
	fs.StringVar(&g.dbPath, "db", g.dbPath, "state database path")
	fs.StringVar(&g.output, "output", g.output, "output format: human, json, ndjson")
	fs.IntVar(&g.workers, "workers", g.workers, "concurrent directory workers (0 = default)")
	fs.BoolVar(&g.noInput, "no-input", g.noInput, "never prompt for input")
	fs.BoolVar(&g.pwStdin, "password-stdin", g.pwStdin, "read password from stdin")
}

// splitGlobals consumes global flags appearing before the command word.
//
// flag.Parse stops at the first non-flag argument, which is exactly the command.
func splitGlobals(args []string) (globals, []string, error) {
	g := defaultGlobals()
	fs := flag.NewFlagSet("syncctl", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	g.register(fs)
	if err := fs.Parse(args); err != nil {
		return g, nil, err
	}
	return g, fs.Args(), nil
}

// Run executes one command and returns the process exit code.
func Run(ctx context.Context, args []string) int {
	// Answered before anything else is parsed. The reason to ask is usually
	// that the binary is behaving like a different version of itself, and a
	// config file it cannot read must not stand between the user and the
	// answer.
	for _, a := range args {
		if a == "version" || a == "--version" || a == "-version" || a == "-v" {
			fmt.Fprintln(os.Stdout, buildinfo.Read().Long())
			return ExitOK
		}
	}

	pre, args, err := splitGlobals(args)
	if err != nil {
		return ExitUsage
	}
	if len(args) < 1 {
		fmt.Fprint(os.Stderr, usage)
		return ExitUsage
	}

	cmd := args[0]
	rest := args[1:]
	sub := ""
	// Two-word commands: "connections list", "mappings add", "config path".
	switch cmd {
	case "connections", "shares", "mappings", "config", "baseline", "conflicts":
		if len(rest) == 0 {
			fmt.Fprintf(os.Stderr, "%s needs a subcommand\n\n%s", cmd, usage)
			return ExitUsage
		}
		sub, rest = rest[0], rest[1:]
	}

	switch cmd + " " + sub {
	case "connections list":
		return run(ctx, pre, rest, cmdConnectionsList)
	case "connections add":
		return run(ctx, pre, rest, cmdConnectionsAdd)
	case "connections test":
		return run(ctx, pre, rest, cmdConnectionsTest)
	case "shares list":
		return run(ctx, pre, rest, cmdSharesList)
	case "mappings list":
		return run(ctx, pre, rest, cmdMappingsList)
	case "mappings add":
		return run(ctx, pre, rest, cmdMappingsAdd)
	case "config path":
		return run(ctx, pre, rest, cmdConfigPath)
	case "baseline show":
		return run(ctx, pre, rest, cmdBaselineShow)
	case "baseline adopt":
		return run(ctx, pre, rest, cmdBaselineAdopt)
	case "baseline clear":
		return run(ctx, pre, rest, cmdBaselineClear)
	case "conflicts list":
		return run(ctx, pre, rest, cmdConflictsList)
	case "conflicts set":
		return run(ctx, pre, rest, cmdConflictsSet)
	}

	switch cmd {
	case "scan":
		return run(ctx, pre, rest, cmdScan)
	case "diff":
		return run(ctx, pre, rest, cmdDiff)
	case "plan":
		return run(ctx, pre, rest, cmdPlan)
	case "sync":
		return run(ctx, pre, rest, cmdSync)
	case "recover":
		return run(ctx, pre, rest, cmdRecover)
	case "journal":
		return run(ctx, pre, rest, cmdJournal)
	case "undo":
		return run(ctx, pre, rest, cmdUndo)
	case "doctor":
		return run(ctx, pre, rest, cmdDoctor)
	case "ui":
		return run(ctx, pre, rest, cmdUI)
	case "help", "-h", "--help":
		fmt.Fprint(os.Stdout, usage)
		return ExitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", strings.TrimSpace(cmd+" "+sub), usage)
		return ExitUsage
	}
}

type handler func(ctx context.Context, env *env, fs *flag.FlagSet, args []string) int

// env carries everything a command needs, assembled once.
type env struct {
	g     globals
	cfg   *config.File
	db    *state.DB
	app   *app.App
	creds *Credentials
}

// close releases the database. Commands run through run(), which calls it.
func (e *env) close() {
	if e.db != nil {
		e.db.Close()
	}
}

func run(ctx context.Context, pre globals, args []string, h handler) int {
	fs := flag.NewFlagSet("syncctl", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	e := &env{g: pre}
	e.g.register(fs)
	defer e.close()
	return h(ctx, e, fs, args)
}

// setup parses flags and builds the app. Commands call it after registering
// their own flags on fs.
func (e *env) setup(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return usageErr{err}
	}
	format, err := parseFormat(e.g.output)
	if err != nil {
		return usageErr{err}
	}
	e.g.format = format

	cfg, err := config.Load(e.g.configPath)
	if err != nil {
		return err
	}
	e.cfg = cfg

	db, err := state.Open(e.g.dbPath)
	if err != nil {
		return fmt.Errorf("opening state database: %w", err)
	}
	e.db = db

	e.creds = &Credentials{FromStdin: e.g.pwStdin, NoInput: e.g.noInput}
	a := app.New(cfg, db, e.creds)
	a.Workers = e.g.workers
	if e.g.format == FormatNDJSON {
		a.Sink = newNDJSONSink(os.Stdout)
	} else if e.g.format == FormatHuman {
		a.Sink = newProgressSink()
	}
	e.app = a
	return nil
}

// usageErr marks an error as a usage problem so it maps to exit code 2.
type usageErr struct{ err error }

func (u usageErr) Error() string { return u.err.Error() }
func (u usageErr) Unwrap() error { return u.err }

// fail prints an error and returns the right exit code for it.
//
// The mapping is part of the CLI contract: automation branches on these.
func fail(err error) int {
	if err == nil {
		return ExitOK
	}
	var ue usageErr
	if errors.As(err, &ue) {
		if errors.Is(err, flag.ErrHelp) {
			return ExitUsage
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return ExitUsage
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, core.ErrCancelled) {
		fmt.Fprintln(os.Stderr, "cancelled")
		return ExitCancelled
	}
	if errors.Is(err, core.ErrNotFound) {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return ExitUsage
	}
	if isAuthError(err) {
		fmt.Fprintf(os.Stderr, "authentication failed: %v\n", err)
		return ExitAuth
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	return ExitError
}

// isAuthError defers to the SMB package, which owns these status strings.
func isAuthError(err error) bool { return smb.IsAuthError(err) }
