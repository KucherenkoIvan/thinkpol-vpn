package ports

// CrashTraceGateway is this run's stderr, and the crash trace file if stderr is that: the
// service manager opened it, so it still holds what the runs before wrote. What changes the
// file changes the one that stderr is, whatever has its name meanwhile.
type CrashTraceGateway interface {
	// IsStderr is false where stderr isn't the crash trace file. Then nothing below but
	// StderrIsFile may be called.
	IsStderr() bool
	// StderrIsFile is whether what is written to stderr now stays on the disk.
	StderrIsFile() bool
	// Links are the names the file had as the run began.
	Links() uint64
	// Claim makes the file the administrator's alone, and says what it changed.
	Claim() (fixed string, err error)
	// Head are the file's first bytes, at most limit.
	Head(limit int) ([]byte, error)
	// Cut leaves at most the first limit bytes, after which stderr goes on.
	Cut(limit int64) error
	// Detach has stderr go nowhere. Remove and Renew come after it, and leave alone what
	// has only the file's name.
	Detach() error
	Remove() error
	// Renew puts an empty file in its place, the administrator's alone.
	Renew() error
}
