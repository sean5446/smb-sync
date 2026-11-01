package match

import "github.com/sean5446/smb-sync/internal/core"

// errUnsafe is wrapped by every rejection so callers can test with
// errors.Is(err, core.ErrUnsafePath).
var errUnsafe = core.ErrUnsafePath
