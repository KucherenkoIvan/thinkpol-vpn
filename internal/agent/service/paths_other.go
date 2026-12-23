//go:build !windows

package service

const (
	// BinaryPath's directory must be root's, writable by no one else.
	BinaryPath = "/usr/local/bin/thinkpol"
	// PreviousPath is the binary the last update or rollback replaced.
	PreviousPath = BinaryPath + ".previous"
	exe          = ""
)

// besideBinary is what the agent itself writes there.
var besideBinary []string
