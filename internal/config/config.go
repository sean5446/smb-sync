// Package config persists connections and mappings.
//
// Phase 1 uses a JSON file. Phase 2 moves this into the SQLite database
// alongside snapshots and the baseline; the shapes here are deliberately the
// ones the schema in PLAN.md expects, so that migration is a copy rather than a
// redesign. Credentials are never written here.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sean5446/smb-sync/internal/core"
)

type File struct {
	Version     int               `json:"version"`
	Connections []core.Connection `json:"connections"`
	Mappings    []core.Mapping    `json:"mappings"`

	path string
}

// DefaultPath is the per-user config location, overridable with --config for
// tests and portable use.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "smb-sync", "config.json"), nil
}

// Load reads the config, returning an empty one if the file does not exist.
func Load(path string) (*File, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	f := &File{Version: 1, path: path}

	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	f.path = path
	return f, nil
}

func (f *File) Path() string { return f.path }

// Save writes the config atomically: a crash mid-write must not leave a
// truncated config that loses every mapping.
func (f *File) Save() error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

func (f *File) Connection(name string) (core.Connection, error) {
	for _, c := range f.Connections {
		if c.Name == name {
			return c, nil
		}
	}
	return core.Connection{}, fmt.Errorf("%w: connection %q", core.ErrNotFound, name)
}

func (f *File) AddConnection(c core.Connection) error {
	if c.Name == "" {
		return errors.New("connection needs a name")
	}
	if c.Port == 0 {
		c.Port = 445
	}
	for i, existing := range f.Connections {
		if existing.Name == c.Name {
			f.Connections[i] = c
			return nil
		}
	}
	f.Connections = append(f.Connections, c)
	return nil
}

func (f *File) Mapping(id int) (core.Mapping, error) {
	for _, m := range f.Mappings {
		if m.ID == id {
			return m, nil
		}
	}
	return core.Mapping{}, fmt.Errorf("%w: mapping %d", core.ErrNotFound, id)
}

func (f *File) AddMapping(m core.Mapping) (core.Mapping, error) {
	if m.ID == 0 {
		next := 1
		for _, existing := range f.Mappings {
			if existing.ID >= next {
				next = existing.ID + 1
			}
		}
		m.ID = next
	}
	if m.CasePolicy == "" {
		m.CasePolicy = core.CaseFold
	}
	m.Enabled = true
	f.Mappings = append(f.Mappings, m)
	return m, nil
}

// RemoveConnection deletes a connection by name.
//
// Mappings that still refer to it are left alone deliberately: silently
// deleting a user's mappings as a side effect of removing a server would be
// worse than leaving them broken and visible. The caller is expected to warn.
func (f *File) RemoveConnection(name string) error {
	for i, c := range f.Connections {
		if c.Name == name {
			f.Connections = append(f.Connections[:i], f.Connections[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("%w: connection %q", core.ErrNotFound, name)
}

// MappingsUsing returns the mappings whose far side is this connection.
func (f *File) MappingsUsing(connection string) []core.Mapping {
	var out []core.Mapping
	for _, m := range f.Mappings {
		if m.Remote.Kind == core.EndpointSMB && m.Remote.Connection == connection {
			out = append(out, m)
		}
	}
	return out
}

// UpdateMapping replaces a mapping in place, keeping its id.
func (f *File) UpdateMapping(m core.Mapping) error {
	for i, existing := range f.Mappings {
		if existing.ID == m.ID {
			if m.CasePolicy == "" {
				m.CasePolicy = existing.CasePolicy
			}
			f.Mappings[i] = m
			return nil
		}
	}
	return fmt.Errorf("%w: mapping %d", core.ErrNotFound, m.ID)
}

// RemoveMapping deletes a mapping by id.
//
// The mapping's baseline and journal stay in the database. They are keyed by
// mapping id, so re-creating a mapping with the same id would inherit them,
// but removing them here would make this operation destroy sync history that
// the user may only have wanted to stop using.
func (f *File) RemoveMapping(id int) error {
	for i, m := range f.Mappings {
		if m.ID == id {
			f.Mappings = append(f.Mappings[:i], f.Mappings[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("%w: mapping %d", core.ErrNotFound, id)
}

// Clone returns a deep copy.
//
// The UI edits configuration while scans are running, and a scan reads the
// mapping it was started with. Mutating the shared file in place would be a
// data race against those reads, so every edit clones, mutates the clone, and
// swaps the pointer. Work already in flight keeps the file it started with,
// which is also the behaviour a user expects: renaming a mapping mid-scan does
// not retarget the scan.
func (f *File) Clone() *File {
	c := &File{Version: f.Version, path: f.path}
	c.Connections = append([]core.Connection(nil), f.Connections...)
	c.Mappings = make([]core.Mapping, len(f.Mappings))
	for i, m := range f.Mappings {
		m.Excludes = append([]string(nil), m.Excludes...)
		c.Mappings[i] = m
	}
	return c
}
