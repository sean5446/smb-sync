package core

import "time"

// BaselineEntry is one path as it stood at the last successful sync.
//
// This lives in core, not in the storage package, because it is a domain
// concept rather than a storage detail: it is what makes "added here"
// distinguishable from "deleted there", and the classifier is written against
// it directly.
type BaselineEntry struct {
	MatchKey string `json:"match_key"`

	LocalDisplayPath string `json:"local_display_path,omitempty"`
	LocalKind        Kind   `json:"local_kind,omitempty"`
	LocalSize        int64  `json:"local_size,omitempty"`
	LocalMTimeNS     int64  `json:"local_mtime_ns,omitempty"`

	RemoteDisplayPath string `json:"remote_display_path,omitempty"`
	RemoteKind        Kind   `json:"remote_kind,omitempty"`
	RemoteSize        int64  `json:"remote_size,omitempty"`
	RemoteMTimeNS     int64  `json:"remote_mtime_ns,omitempty"`

	SyncedAt int64 `json:"synced_at"`
}

// ResolutionRecord is a user's choice about a conflicting path, together with
// the state it was decided against.
//
// Recording that state is the whole point: a resolution that outlives the
// situation it was made for is worse than none at all, because "prefer local"
// decided last week would silently discard an edit made remotely yesterday.
type ResolutionRecord struct {
	MatchKey   string     `json:"match_key"`
	Resolution Resolution `json:"resolution"`

	LocalSize     int64 `json:"local_size"`
	LocalMTimeNS  int64 `json:"local_mtime_ns"`
	RemoteSize    int64 `json:"remote_size"`
	RemoteMTimeNS int64 `json:"remote_mtime_ns"`

	DecidedAt int64 `json:"decided_at"`
}

// NewResolutionRecord captures a choice against the state both sides are in now.
func NewResolutionRecord(matchKey string, res Resolution, local, remote *Entry) ResolutionRecord {
	r := ResolutionRecord{MatchKey: matchKey, Resolution: res, DecidedAt: time.Now().UnixNano()}
	if local != nil {
		r.LocalSize, r.LocalMTimeNS = local.Size, local.MTimeNS
	}
	if remote != nil {
		r.RemoteSize, r.RemoteMTimeNS = remote.Size, remote.MTimeNS
	}
	return r
}

// Valid reports whether the resolution still applies to the current state of
// both sides. Any change on either side voids it and the user is asked again.
func (r ResolutionRecord) Valid(local, remote *Entry, tolNS int64) bool {
	return sideMatches(local, r.LocalSize, r.LocalMTimeNS, tolNS) &&
		sideMatches(remote, r.RemoteSize, r.RemoteMTimeNS, tolNS)
}

// sideMatches compares one side against recorded state. An absent side is
// recorded as zero size and zero mtime, so it matches only if still absent.
func sideMatches(e *Entry, size, mtimeNS, tolNS int64) bool {
	if e == nil {
		return size == 0 && mtimeNS == 0
	}
	if size == 0 && mtimeNS == 0 {
		return false
	}
	if e.Size != size {
		return false
	}
	d := e.MTimeNS - mtimeNS
	if d < 0 {
		d = -d
	}
	return d <= tolNS
}
