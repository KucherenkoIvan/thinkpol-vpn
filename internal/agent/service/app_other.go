//go:build !windows

package service

const onceInGroup = " from their next login"

// appDir is Windows': elsewhere the desktop app isn't installed with the service.
var appDir = ""

func registerApp(string) error { return nil }

func unregisterApp() error { return nil }
