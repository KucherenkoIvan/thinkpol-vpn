//go:build !unix && !windows

package service

import "errors"

const binaryPerm = 0o755

func makeBinaryDir(string) error { return errors.ErrUnsupported }

func checkTrusted(string) error { return errors.ErrUnsupported }

func ownedSafely(string) bool { return false }

func own(string) error { return errors.ErrUnsupported }

func removeBinaryDir(string) error { return errors.ErrUnsupported }

func removeAtBoot(string) error { return errors.ErrUnsupported }
