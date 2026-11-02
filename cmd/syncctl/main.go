// Command syncctl compares and syncs local drives with SMB shares.
//
// It is the whole product in Phase 1 and stays a first-class peer of the UI
// afterwards: every user-visible operation has a CLI equivalent.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/sean5446/smb-sync/internal/adapter/cli"
)

func main() {
	// Ctrl-C cancels the context rather than killing the process, so a scan
	// unwinds cleanly and reports what it had. A second signal aborts hard.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(cli.Run(ctx, os.Args[1:]))
}
