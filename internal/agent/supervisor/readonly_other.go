//go:build !linux

package supervisor

import "errors"

// ReadOnly has no answer where there is no supervisor.
func (sys procSysFS) ReadOnly() (bool, error) { return false, errors.ErrUnsupported }
