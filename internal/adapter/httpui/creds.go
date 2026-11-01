package httpui

import (
	"fmt"
	"os"
	"sync"

	"github.com/sean5446/smb-sync/internal/core"
)

// ErrPasswordRequired tells the UI which connection needs a password, so it can
// ask for one instead of showing a generic failure.
type ErrPasswordRequired struct{ Connection string }

func (e ErrPasswordRequired) Error() string {
	return fmt.Sprintf("no password for connection %q", e.Connection)
}

// CredStore holds passwords for the lifetime of the server process.
//
// Nothing is written to disk, nothing is logged, and nothing is ever sent back
// to the browser: the API reports only whether a password is held. The OS
// keyring belongs behind this same interface later, which is why the UI asks
// the server for a password rather than keeping one itself.
type CredStore struct {
	mu sync.RWMutex
	pw map[string]string
}

func NewCredStore() *CredStore { return &CredStore{pw: map[string]string{}} }

// Password implements app.Credentials.
//
// The environment is consulted as a fallback so that starting the UI from a
// shell that already has SMB_PASS set works without retyping, matching the CLI.
func (c *CredStore) Password(conn core.Connection) (string, error) {
	c.mu.RLock()
	p, ok := c.pw[conn.Name]
	c.mu.RUnlock()
	if ok {
		return p, nil
	}
	for _, key := range []string{"SMB_PASS", "SMB_PASSWORD"} {
		if v := os.Getenv(key); v != "" {
			return v, nil
		}
	}
	return "", ErrPasswordRequired{Connection: conn.Name}
}

func (c *CredStore) Set(name, password string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pw[name] = password
}

func (c *CredStore) Forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pw, name)
}

// Has reports whether a password would be available, including from the
// environment, without revealing it.
func (c *CredStore) Has(name string) bool {
	c.mu.RLock()
	_, ok := c.pw[name]
	c.mu.RUnlock()
	if ok {
		return true
	}
	return os.Getenv("SMB_PASS") != "" || os.Getenv("SMB_PASSWORD") != ""
}
