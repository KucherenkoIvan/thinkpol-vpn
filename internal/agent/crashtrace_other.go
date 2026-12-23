//go:build !unix && !windows

package agent

import "os"

const noFollow = 0

// No service sends the agent's stderr to a file on this OS.
func fixCrashTraceFile(*os.File, os.FileInfo) (string, error) { return "", nil }

func linkCount(os.FileInfo) uint64 { return 1 }

func detachStderr(*os.File) error { return nil }
