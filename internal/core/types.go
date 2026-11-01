// Package core holds the domain types shared by every other package.
//
// It imports only the standard library. Nothing here knows about SMB, SQLite,
// HTTP, or the CLI: those are adapters over these types.
package core

import "time"

// Side names which half of a mapping an entry came from.
//
// "local" and "remote" are role names for the near and far side of one mapping.
// The far side may itself be a local path, such as a second USB disk.
type Side string

const (
	SideLocal  Side = "local"
	SideRemote Side = "remote"
)

// Kind is the type of a filesystem entry.
type Kind string

const (
	KindFile    Kind = "file"
	KindDir     Kind = "dir"
	KindSymlink Kind = "symlink"
	KindOther   Kind = "other"
)

// CasePolicy decides how paths on a mapping are matched across sides.
type CasePolicy string

const (
	// CaseFold matches case-insensitively after Unicode folding and NFC
	// normalization. The default, and correct for anything touching Windows
	// or SMB.
	CaseFold CasePolicy = "fold"
	// CaseSensitive matches exact bytes after NFC normalization only.
	CaseSensitive CasePolicy = "sensitive"
)

// Entry is one file or directory as observed by a scan.
//
// DisplayPath is the exact relative path the source reported and is what gets
// written to disk and shown to the user. MatchKey is the normalized form the
// classifier and baseline join on. The two differ whenever folding or Unicode
// normalization changed something, and conflating them is how sync tools end up
// re-copying the same file forever.
type Entry struct {
	MatchKey     string `json:"match_key"`
	DisplayPath  string `json:"display_path"`
	Kind         Kind   `json:"kind"`
	Size         int64  `json:"size"`
	MTimeNS      int64  `json:"mtime_ns"`
	CreateTimeNS int64  `json:"create_time_ns,omitempty"`
	Attrs        uint32 `json:"attrs,omitempty"`

	// FileID is a stable per-volume file identity when the source supplies one
	// cheaply: inode on POSIX, the server's file reference number over SMB. Zero
	// means unavailable. Rename detection uses it to confirm or veto a pair; it
	// is never required.
	FileID uint64 `json:"file_id,omitempty"`

	// Err records why this entry could not be fully read. A scan reports
	// unreadable entries rather than dropping them, so a permission problem
	// cannot masquerade as a deletion.
	Err string `json:"error,omitempty"`
}

func (e Entry) IsDir() bool { return e.Kind == KindDir }

// ModTime returns the modification time as a time.Time.
func (e Entry) ModTime() time.Time { return time.Unix(0, e.MTimeNS) }

// EndpointKind distinguishes the two sorts of endpoint a mapping side can have.
type EndpointKind string

const (
	EndpointLocal EndpointKind = "local"
	EndpointSMB   EndpointKind = "smb"
)

// Endpoint is one side of a mapping: a local directory or an SMB share subtree.
type Endpoint struct {
	Kind EndpointKind `json:"kind"`

	// Local
	Root     string `json:"root,omitempty"`
	VolumeID string `json:"volume_id,omitempty"`

	// SMB
	Connection string `json:"connection,omitempty"`
	Share      string `json:"share,omitempty"`
	Subpath    string `json:"subpath,omitempty"`
}

// Connection describes an SMB server. The password is never stored here.
type Connection struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"`
	Domain   string `json:"domain,omitempty"`
	// Anonymous requests a guest/null session rather than credentials.
	Anonymous bool `json:"anonymous,omitempty"`
}

func (c Connection) Address() string {
	port := c.Port
	if port == 0 {
		port = 445
	}
	return net_JoinHostPort(c.Host, port)
}

// Mapping is the unit of scanning and syncing: two endpoints plus the rules for
// comparing them.
type Mapping struct {
	ID         int        `json:"id"`
	Name       string     `json:"name"`
	Local      Endpoint   `json:"local"`
	Remote     Endpoint   `json:"remote"`
	CasePolicy CasePolicy `json:"case_policy"`
	Excludes   []string   `json:"excludes,omitempty"`
	Enabled    bool       `json:"enabled"`
	// PropagateDeletes turns a detected deletion into a delete on the other
	// side. Off by default and per mapping: a first-time user pointing this at
	// a library they care about should never have it delete anything because
	// of a default.
	PropagateDeletes bool `json:"propagate_deletes,omitempty"`
	// FollowSymlinks is off by default: a symlink on the far side is otherwise a
	// way out of the mapping root.
	FollowSymlinks bool `json:"follow_symlinks,omitempty"`
}

// Policy returns the mapping's case policy, defaulting to fold.
func (m Mapping) Policy() CasePolicy {
	if m.CasePolicy == CaseSensitive {
		return CaseSensitive
	}
	return CaseFold
}

// Status is the comparison state of one path across both sides.
type Status string

const (
	StatusSame      Status = "same"
	StatusNewLocal  Status = "new_local"
	StatusNewRemote Status = "new_remote"

	// StatusModified is only used before a baseline exists, where "which side
	// changed" is unanswerable. With a baseline it splits into the two
	// directional states below.
	StatusModified       Status = "modified"
	StatusModifiedLocal  Status = "modified_local"
	StatusModifiedRemote Status = "modified_remote"

	// StatusDeletedLocal means the path was deleted on the local side since the
	// baseline, so propagating it deletes the remote copy.
	StatusDeletedLocal  Status = "deleted_local"
	StatusDeletedRemote Status = "deleted_remote"

	// StatusConflictModified is both sides changed since the baseline, in
	// different ways. StatusConflictDeleteModify is one side deleted while the
	// other edited: the most dangerous case, because either automatic choice
	// destroys someone's work.
	StatusConflictModified     Status = "conflict_modified"
	StatusConflictDeleteModify Status = "conflict_delete_modify"

	// StatusRenamed is a deleted path and an added path that pair up as one
	// move. Always presented for confirmation, never applied automatically.
	StatusRenamed Status = "renamed"

	StatusTypeConflict Status = "type_conflict"
	StatusCollision    Status = "collision"
	StatusError        Status = "error"
	StatusMetaOnly     Status = "metadata_only"
)

// NeedsUser reports whether a status has no safe automatic action.
func (s Status) NeedsUser() bool {
	switch s {
	case StatusConflictModified, StatusConflictDeleteModify,
		StatusTypeConflict, StatusCollision, StatusModified:
		return true
	}
	return false
}

// Action is what a plan proposes to do about one path.
type Action string

const (
	ActionNone         Action = "none"
	ActionCopyToRemote Action = "copy_to_remote"
	ActionCopyToLocal  Action = "copy_to_local"
	ActionDeleteLocal  Action = "delete_local"
	ActionDeleteRemote Action = "delete_remote"
	// ActionRenameLocal and ActionRenameRemote move a file on one side instead
	// of re-copying it. Always user-confirmed, never automatic.
	ActionRenameLocal  Action = "rename_local"
	ActionRenameRemote Action = "rename_remote"
	// ActionConflict is recorded so a plan can show what it refused to decide,
	// rather than quietly omitting it.
	ActionConflict Action = "conflict"
)

// Destructive reports whether an action removes data from a side.
func (a Action) Destructive() bool {
	return a == ActionDeleteLocal || a == ActionDeleteRemote
}

// Resolution is a choice the user made about a conflicting path.
type Resolution string

const (
	ResolvePreferLocal  Resolution = "prefer_local"
	ResolvePreferRemote Resolution = "prefer_remote"
	ResolveSkip         Resolution = "skip"
)

// Diff is one row of a comparison.
type Diff struct {
	MatchKey string `json:"match_key"`
	Path     string `json:"path"`
	Status   Status `json:"status"`
	Action   Action `json:"action"`
	Local    *Entry `json:"local,omitempty"`
	Remote   *Entry `json:"remote,omitempty"`
	Note     string `json:"note,omitempty"`
	// Resolved records that Action came from a stored user resolution rather
	// than from the default policy.
	Resolved bool `json:"resolved,omitempty"`
	// RenameFrom is the old path when this row is a detected move.
	RenameFrom string `json:"rename_from,omitempty"`
	// AbsorbedBy marks a deletion that was paired into another row's rename,
	// so it is reported but produces no action of its own.
	AbsorbedBy string `json:"absorbed_by,omitempty"`
}
