// Package smb is the only package that knows about the SMB library.
//
// Everything outside here sees core.Lister and the types in this package's
// public surface. That keeps the library swappable, which matters: the original
// upstream went unmaintained and we are on a fork. It also means the scanner can
// be tested with no network at all.
package smb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/sean5446/smb-sync/internal/core"
)

// Client is one authenticated session with a server.
type Client struct {
	session  *smb2.Session
	conn     core.Connection
	timeouts core.Timeouts

	mu     sync.Mutex
	closed bool
}

// Connect establishes a session.
//
// The connect deadline is a hard one: an unreachable or wedged server must
// produce an error in seconds, not block a scan forever. This is the first of
// the four anti-hang rules and the easiest to get wrong.
func Connect(ctx context.Context, conn core.Connection, password string, t core.Timeouts) (*Client, error) {
	if conn.Host == "" {
		return nil, errors.New("connection has no host")
	}
	dialCtx, cancel := context.WithTimeout(ctx, t.Connect)
	defer cancel()

	init := &smb2.NTLMInitiator{
		User:     conn.Username,
		Password: password,
		Domain:   conn.Domain,
	}
	if conn.Anonymous {
		// A null session: no user, no password. Many consumer NAS boxes allow
		// share enumeration this way even when file access needs credentials.
		init = &smb2.NTLMInitiator{}
	}

	d := &smb2.Dialer{Initiator: init}
	sess, err := d.Dial(dialCtx, conn.Address())
	if err != nil {
		if dialCtx.Err() != nil && ctx.Err() == nil {
			return nil, fmt.Errorf("connecting to %s: %w after %s", conn.Address(), core.ErrStalled, t.Connect)
		}
		return nil, fmt.Errorf("connecting to %s: %w", conn.Address(), redact(err, password))
	}
	return &Client{session: sess, conn: conn, timeouts: t}, nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.session.Logoff()
}

// ShareInfo describes one share on the server.
type ShareInfo struct {
	Name    string `json:"name"`
	Comment string `json:"comment,omitempty"`
	Type    string `json:"type"`
	// Special marks admin and IPC shares (IPC$, ADMIN$, C$, print$). These are
	// filtered by the server-reported type flag rather than by guessing from the
	// name, so a real share that merely looks administrative is never hidden.
	Special bool `json:"special"`
	// Disk is true for ordinary file shares, the only kind worth mapping.
	Disk bool `json:"disk"`
}

// ListShares enumerates the server's shares.
func (c *Client) ListShares(ctx context.Context) ([]ShareInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeouts.ShareEnum)
	defer cancel()

	type result struct {
		infos []smb2.ShareInfo
		err   error
	}
	// ListShares has no context parameter, so it is run in a goroutine and the
	// deadline is enforced here. Without this a hung server would block the
	// caller with no way out, which is the failure this project exists to avoid.
	ch := make(chan result, 1)
	go func() {
		infos, err := c.session.WithContext(ctx).ListShares()
		ch <- result{infos, err}
	}()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("listing shares on %s: %w after %s",
			c.conn.Host, core.ErrStalled, c.timeouts.ShareEnum)
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("listing shares on %s: %w", c.conn.Host, r.err)
		}
		out := make([]ShareInfo, 0, len(r.infos))
		for _, si := range r.infos {
			out = append(out, ShareInfo{
				Name:    si.Name,
				Comment: si.Comment,
				Type:    si.Type().String(),
				Special: si.IsSpecial(),
				Disk:    si.Type() == smb2.ShareTypeDiskTree,
			})
		}
		return out, nil
	}
}

// Mount opens a share and returns a lister rooted at subpath.
func (c *Client) Mount(ctx context.Context, share, subpath string) (*ShareLister, error) {
	mctx, cancel := context.WithTimeout(ctx, c.timeouts.Connect)
	defer cancel()

	s, err := c.session.WithContext(mctx).Mount(share)
	if err != nil {
		return nil, fmt.Errorf("mounting share %q: %w", share, err)
	}
	return &ShareLister{
		share:    s,
		name:     share,
		subpath:  strings.Trim(strings.ReplaceAll(subpath, "\\", "/"), "/"),
		host:     c.conn.Host,
		timeouts: c.timeouts,
	}, nil
}

// ShareLister lists directories inside one share. It implements core.Lister.
type ShareLister struct {
	share    *smb2.Share
	name     string
	subpath  string
	host     string
	timeouts core.Timeouts
}

var _ core.Lister = (*ShareLister)(nil)

// Describe returns a label safe to log: host and share only, never credentials.
func (s *ShareLister) Describe() string {
	d := "smb://" + s.host + "/" + s.name
	if s.subpath != "" {
		d += "/" + s.subpath
	}
	return d
}

func (s *ShareLister) Close() error { return s.share.Umount() }

// Statfs reports free space on the share, used by the transfer engine's
// pre-flight check. Present here in Phase 1 so the capability is proven against
// the real server before Phase 3 depends on it.
func (s *ShareLister) Statfs(ctx context.Context) (total, free uint64, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeouts.ListDir)
	defer cancel()
	info, err := s.share.WithContext(ctx).Statfs(s.join(""))
	if err != nil {
		return 0, 0, err
	}
	bs := info.BlockSize()
	return info.TotalBlockCount() * bs, info.AvailableBlockCount() * bs, nil
}

func (s *ShareLister) join(relDir string) string {
	p := s.subpath
	if relDir != "" {
		if p == "" {
			p = relDir
		} else {
			p = path.Join(p, relDir)
		}
	}
	if p == "" {
		return "."
	}
	return p
}

// ListDir lists one directory in the share.
//
// It uses an open handle plus Readdir rather than Share.ReadDir because that is
// what populates the server's file id and the reparse tag. Both arrive with the
// listing, so rename detection and symlink safety cost no extra round trips.
func (s *ShareLister) ListDir(ctx context.Context, relDir string) ([]core.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeouts.ListDir)
	defer cancel()

	sh := s.share.WithContext(ctx)
	f, err := sh.Open(s.join(relDir))
	if err != nil {
		return nil, s.wrap(relDir, err, ctx)
	}
	defer f.Close()

	infos, err := f.Readdir(-1)
	if err != nil {
		return nil, s.wrap(relDir, err, ctx)
	}

	out := make([]core.DirEntry, 0, len(infos))
	for _, fi := range infos {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := fi.Name()
		if name == "." || name == ".." {
			continue
		}
		e := core.DirEntry{Name: name, Kind: core.KindFile}
		if fi.IsDir() {
			e.Kind = core.KindDir
		} else {
			e.Size = fi.Size()
		}
		e.MTimeNS = fi.ModTime().UnixNano()

		if st, ok := fi.Sys().(*smb2.FileStat); ok && st != nil {
			e.Attrs = st.FileAttributes
			e.FileID = st.FileId
			if !st.CreationTime.IsZero() {
				e.CreateTimeNS = st.CreationTime.UnixNano()
			}
			// A reparse point is a symlink, junction, or mount point. Following
			// one is a way out of the mapping root, so it is classified
			// distinctly and left for the caller's symlink policy.
			if st.ReparsePointTag != 0 {
				e.Kind = core.KindSymlink
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (s *ShareLister) wrap(relDir string, err error, ctx context.Context) error {
	if ctx.Err() != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("listing %s/%s: %w after %s",
			s.Describe(), relDir, core.ErrStalled, s.timeouts.ListDir)
	}
	return fmt.Errorf("listing %s/%s: %w", s.Describe(), relDir, err)
}

// redact removes a password from an error string, in case the library ever
// includes credentials in a message.
func redact(err error, password string) error {
	if err == nil || password == "" {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, password) {
		return err
	}
	return errors.New(strings.ReplaceAll(msg, password, "[redacted]"))
}

// IsAuthError recognizes the NT status strings servers return for bad
// credentials.
//
// It lives here because these strings are SMB's, not an adapter's. Both the CLI
// and the UI must classify the same failure identically: one turns it into exit
// code 5 and the other into a re-prompt, and a user who hits it in both should
// not get two different stories.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	for _, s := range []string{
		"LOGON_FAILURE", "ACCESS_DENIED", "ACCOUNT_DISABLED",
		"PASSWORD_EXPIRED", "ACCOUNT_LOCKED_OUT", "NO_SUCH_USER",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}
