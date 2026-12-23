//go:build !windows

package service

import (
	"context"
	"os"
)

// RunByManager is for Windows, where a service has to talk to its manager.
func RunByManager(string, func(context.Context, *os.File) int) (bool, error) { return false, nil }
