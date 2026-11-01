package transfer

import (
	"fmt"
	"path"
	"strings"
)

// Staging and backup files are siblings of the target, so the final promotion
// is a rename within one directory and therefore within one filesystem. A
// staging file in a temp directory elsewhere would turn promotion into a second
// full copy, and on a nearly-full disk that is the difference between working
// and not.
//
// The infix is deliberately distinctive. The exclusion patterns that hide these
// from scans must not also hide a user's own file that happens to end in
// ".bak", so matching on a generic suffix is not acceptable.
const (
	stageInfix  = ".smbsync-cp-"
	backupInfix = ".smbsync-bak-"

	// StagePattern and BackupPattern are what the scanner excludes.
	StagePattern  = "*" + stageInfix + "*"
	BackupPattern = "*" + backupInfix + "*"
)

func stageName(rel, jobID string, n int) string {
	return siblingName(rel, stageInfix, jobID, n)
}

func backupName(rel, jobID string, n int) string {
	return siblingName(rel, backupInfix, jobID, n)
}

func siblingName(rel, infix, jobID string, n int) string {
	dir, base := path.Split(rel)
	return dir + fmt.Sprintf("%s%s%s%d", base, infix, jobID, n)
}

// IsAppOwned reports whether a name is one of ours, so recovery and scans can
// tell app debris from user data.
func IsAppOwned(name string) bool {
	return strings.Contains(name, stageInfix) || strings.Contains(name, backupInfix)
}
