package cli

// Exit codes are part of the CLI contract: automation depends on them, so they
// are defined once here and documented in PLAN.md.
const (
	ExitOK          = 0
	ExitError       = 1 // operation, network, or transfer failure
	ExitUsage       = 2 // usage or configuration error
	ExitDifferences = 3 // `diff --check` found differences
	ExitCancelled   = 4
	ExitAuth        = 5
)
