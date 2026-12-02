//go:build !linux

package main

import "errors"

func offload(string, string) error { return errors.New("only on Linux") }
