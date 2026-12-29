//go:build !windows

package service

import "context"

const onceInGroup = " from their next login"

// appDir is Windows': elsewhere the desktop app isn't installed with the service.
var appDir = ""

func registerApp(string, string) error { return nil }

func unregisterApp() error { return nil }

func endApp() {}

// Say is Windows' too, as RemoveSpaces is.
func Say(string, bool) error { return nil }

func RemoveSpaces(context.Context) error { return nil }
