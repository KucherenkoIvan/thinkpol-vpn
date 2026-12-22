//go:build !linux

package supervisor

import "errors"

func (sys procSysFS) ReadOnly() (bool, error) { return false, errors.ErrUnsupported }
