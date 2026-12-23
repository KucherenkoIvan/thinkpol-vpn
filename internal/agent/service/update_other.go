//go:build !linux && !darwin && !windows

package service

import (
	"errors"
	"os"
)

func openJournal(string) (*journal, error) { return nil, errors.ErrUnsupported }

func openRegular(string) (*os.File, error) { return nil, errors.ErrUnsupported }

func syncDir(string) error { return errors.ErrUnsupported }
