package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/sean5446/smb-sync/internal/adapter/httpui"
)

func cmdUI(ctx context.Context, e *env, fs *flag.FlagSet, args []string) int {
	var (
		addr = fs.String("addr", "127.0.0.1:0",
			"loopback address to listen on; port 0 picks a free one")
		open = fs.Bool("open", true, "open the URL in the default browser")
	)
	if err := e.setup(fs, args); err != nil {
		return fail(err)
	}

	srv, err := httpui.New(httpui.Options{
		Addr: *addr, DB: e.db, Cfg: e.cfg,
		Workers: e.g.workers, Timeouts: e.app.Timeouts,
	})
	if err != nil {
		return fail(err)
	}
	// Bind before announcing, so a port already in use is an error here rather
	// than a URL that never answers.
	if err := srv.Listen(*addr); err != nil {
		return fail(err)
	}

	fmt.Println(srv.URL())
	fmt.Fprintln(os.Stderr,
		"\nThis link contains a single-use token. Anything on this machine can reach the\n"+
			"port, so the token is what makes the session yours; do not paste the URL anywhere.\n"+
			"Press Ctrl-C to stop.")

	if *open {
		if err := openBrowser(srv.URL()); err != nil {
			fmt.Fprintf(os.Stderr, "could not open a browser (%v); open the URL above yourself\n", err)
		}
	}

	if err := srv.Serve(ctx); err != nil {
		return fail(err)
	}
	return ExitOK
}

// openBrowser asks the desktop to open a URL.
//
// Failure is never fatal: the URL is already printed, and a headless or unusual
// desktop is a normal way to run this.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		// rundll32 takes the URL as a single argument and does not go through a
		// shell, so a URL containing characters cmd.exe would interpret stays
		// intact.
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
