//go:build !windows && (!linux || android)

package repeater

import "errors"

const Supported = false

func setOptions(uintptr, bool, int) error { return errors.ErrUnsupported }
