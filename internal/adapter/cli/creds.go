package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/sean5446/smb-sync/internal/core"
)

// Credentials resolves passwords without ever accepting one as a command-line
// argument, where it would land in shell history and the process table.
type Credentials struct {
	// FromStdin reads the password from stdin (--password-stdin), for
	// automation and pipelines.
	FromStdin bool
	// NoInput forbids prompting, so a script never blocks on a hidden prompt.
	NoInput bool

	cache map[string]string
}

// Password returns the password for a connection.
//
// Order: --password-stdin, then the environment, then an interactive prompt.
// SMB_PASS is recognized for continuity with the previous smb_sync.py, which
// used SMB_USER/SMB_PASS/SMB_IP.
func (c *Credentials) Password(conn core.Connection) (string, error) {
	if c.cache == nil {
		c.cache = map[string]string{}
	}
	if p, ok := c.cache[conn.Name]; ok {
		return p, nil
	}

	if c.FromStdin {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading password from stdin: %w", err)
		}
		p := strings.TrimRight(string(data), "\r\n")
		c.cache[conn.Name] = p
		return p, nil
	}

	for _, key := range []string{"SMB_PASS", "SMB_PASSWORD"} {
		if p := os.Getenv(key); p != "" {
			c.cache[conn.Name] = p
			return p, nil
		}
	}

	if c.NoInput {
		return "", errors.New("no password available: use --password-stdin or set SMB_PASS")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("no password available and stdin is not a terminal: use --password-stdin or set SMB_PASS")
	}

	fmt.Fprintf(os.Stderr, "Password for %s@%s: ", conn.Username, conn.Host)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	p := string(b)
	c.cache[conn.Name] = p
	return p, nil
}

// readLine is used for non-secret prompts.
func readLine(prompt string) string {
	fmt.Fprint(os.Stderr, prompt)
	s := bufio.NewScanner(os.Stdin)
	if s.Scan() {
		return strings.TrimSpace(s.Text())
	}
	return ""
}
